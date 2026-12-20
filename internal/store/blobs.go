package store

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agent-cli/internal/protocol"
)

type BlobStore struct {
	home string
	dir  string
}

func NewBlobStore(home string) (*BlobStore, error) {
	if home == "" {
		return nil, errors.New("agent-cli home is empty")
	}
	dir := filepath.Join(home, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create blob directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("protect blob directory: %w", err)
	}
	return &BlobStore{home: home, dir: dir}, nil
}

func (b *BlobStore) Path(digest string) (string, error) {
	encoded, err := digestHex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(b.dir, encoded[:2], encoded), nil
}

func (b *BlobStore) Put(data []byte) (string, error) {
	digest := protocol.DigestBytes(data)
	path, err := b.Path(digest)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create blob shard: %w", err)
	}
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate blob temp name: %w", err)
	}
	tempPath := filepath.Join(dir, ".tmp-"+hex.EncodeToString(random))
	file, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("create blob temp file: %w", err)
	}
	writeErr := writeAll(file, data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("write blob: %w", writeErr)
	}
	if closeErr != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("close blob: %w", closeErr)
	}
	// 先写同目录临时文件并持久化，再原子改名，事件不会引用半写 blob。
	if err := os.Rename(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("commit blob: %w", err)
	}
	if err := syncDirectory(dir); err != nil {
		return "", fmt.Errorf("sync blob directory: %w", err)
	}
	return digest, nil
}

func (b *BlobStore) Get(digest string) ([]byte, error) {
	path, err := b.Path(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read blob: %w", err)
	}
	if protocol.DigestBytes(data) != digest {
		return nil, errors.New("blob digest mismatch")
	}
	return data, nil
}

func StoreOutput(
	home string,
	data []byte,
	mediaType string,
	truncated bool,
	totalBytes int64,
	redacted bool,
	inlineLimit int,
	previewLimit int,
) (protocol.OutputRef, error) {
	if totalBytes < int64(len(data)) || (truncated && totalBytes == int64(len(data))) {
		totalBytes = int64(len(data))
	}
	digest := protocol.DigestBytes(data)
	if len(data) <= inlineLimit {
		encoding, encoded := encodeBytes(data)
		return protocol.OutputRef{
			Inline:     true,
			Encoding:   encoding,
			Data:       encoded,
			SHA256:     digest,
			Bytes:      len(data),
			MediaType:  mediaType,
			Truncated:  truncated,
			TotalBytes: totalBytes,
			Redacted:   redacted,
		}, nil
	}

	blobs, err := NewBlobStore(home)
	if err != nil {
		return protocol.OutputRef{}, err
	}
	storedDigest, err := blobs.Put(data)
	if err != nil {
		return protocol.OutputRef{}, err
	}
	if storedDigest != digest {
		return protocol.OutputRef{}, errors.New("content digest changed while storing blob")
	}
	previewBytes := data
	if previewLimit > 0 && len(previewBytes) > previewLimit {
		previewBytes = previewBytes[:previewLimit]
	}
	previewEncoding, preview := encodePreview(previewBytes)
	return protocol.OutputRef{
		Inline:           false,
		Encoding:         "blob",
		Data:             "",
		SHA256:           digest,
		Bytes:            len(data),
		MediaType:        mediaType,
		Truncated:        truncated,
		TotalBytes:       totalBytes,
		Redacted:         redacted,
		Preview:          preview,
		PreviewEncoding:  previewEncoding,
		PreviewBytes:     len(previewBytes),
		PreviewTruncated: len(data) > len(previewBytes),
	}, nil
}

func encodeBytes(data []byte) (string, string) {
	if isText(data) {
		return "utf-8", string(data)
	}
	return "base64", base64.StdEncoding.EncodeToString(data)
}

func encodePreview(data []byte) (string, string) {
	if isText(data) {
		text := string(data)
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
		return "utf-8", text
	}
	return "base64", base64.StdEncoding.EncodeToString(data)
}

func isText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, value := range data {
		if value == 0 {
			return false
		}
	}
	return true
}

func digestHex(digest string) (string, error) {
	if !strings.HasPrefix(digest, "sha256:") {
		return "", errors.New("unsupported digest format")
	}
	encoded := strings.TrimPrefix(digest, "sha256:")
	if len(encoded) != 64 {
		return "", errors.New("invalid sha256 digest length")
	}
	if _, err := hex.DecodeString(encoded); err != nil {
		return "", errors.New("invalid sha256 digest")
	}
	return strings.ToLower(encoded), nil
}

func writeAll(file *os.File, data []byte) error {
	for len(data) > 0 {
		written, err := file.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return errors.New("short write")
		}
		data = data[written:]
	}
	return nil
}
