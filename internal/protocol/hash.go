package protocol

import (
	"crypto/sha256"
	"encoding/hex"
)

func DigestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func DigestString(value string) string {
	return DigestBytes([]byte(value))
}
