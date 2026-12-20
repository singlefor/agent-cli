package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"agent-cli/internal/protocol"
)

const (
	DefaultListEntries = 200
	MaxListEntries     = 1000
	MaxReadBytes       = 64 * 1024
	DiffSampleBytes    = 32 * 1024
)

var (
	ErrInvalidArguments         = errors.New("invalid tool arguments")
	ErrApprovalExpired          = errors.New("approval expired")
	errAtomicReplaceUnsupported = errors.New("atomic conditional replace is not supported on this platform")

	// 仅用于本包故障注入测试；生产路径始终指向真实实现。
	syncRootDirectoryFn = syncRootDirectory
	hashRegularFileFn   = hashRegularFile
)

type DecodedCall struct {
	Tool  string
	List  *protocol.ListFilesArgs
	Read  *protocol.ReadFileArgs
	Write *protocol.WriteFileArgs
}

type Output struct {
	Data       []byte
	MediaType  string
	Truncated  bool
	TotalBytes int64
}

type ListOperation struct {
	workspace  *Workspace
	relative   string
	maxEntries int
}

type ReadOperation struct {
	workspace *Workspace
	relative  string
}

type WriteOperation struct {
	WorkspaceRoot           string
	CanonicalPath           string
	RelativePath            string
	Existed                 bool
	OriginalSHA256          *string
	OriginalBytes           int64
	OriginalMode            os.FileMode
	OriginalSample          []byte
	OriginalSampleTruncated bool
	TargetSHA256            string
	TargetBytes             int64
	content                 []byte
	contentString           string
}

type WriteOutcome struct {
	Applied        bool
	TargetSHA256   string
	VerifiedSHA256 string
}

func (w *Workspace) InspectTarget(ctx context.Context, relative string) (bool, *string, error) {
	native := relativeNative(relative)
	if native == "." || filepath.IsAbs(native) || native == ".." ||
		strings.HasPrefix(native, ".."+string(filepath.Separator)) || filepath.Clean(native) != native {
		return false, nil, ErrInvalidPath
	}
	info, err := w.rootFS.Lstat(native)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if !info.Mode().IsRegular() {
		return true, nil, ErrNotRegularFile
	}
	_, digest, _, err := hashRegularFile(ctx, w.rootFS, native, 0)
	if err != nil {
		return false, nil, err
	}
	return true, &digest, nil
}

func DecodeCall(name string, raw json.RawMessage) (DecodedCall, error) {
	switch name {
	case protocol.ToolListFiles:
		var input struct {
			Path       *string `json:"path"`
			MaxEntries *int    `json:"max_entries"`
		}
		if err := decodeStrictObject(raw, &input); err != nil {
			return DecodedCall{}, err
		}
		args := protocol.ListFilesArgs{Path: ".", MaxEntries: DefaultListEntries}
		if input.Path != nil {
			if strings.TrimSpace(*input.Path) == "" {
				return DecodedCall{}, fmt.Errorf("%w: list path is empty", ErrInvalidArguments)
			}
			args.Path = *input.Path
		}
		if input.MaxEntries != nil {
			if *input.MaxEntries < 1 || *input.MaxEntries > MaxListEntries {
				return DecodedCall{}, fmt.Errorf("%w: max_entries must be between 1 and %d", ErrInvalidArguments, MaxListEntries)
			}
			args.MaxEntries = *input.MaxEntries
		}
		return DecodedCall{Tool: name, List: &args}, nil
	case protocol.ToolReadFile:
		var args protocol.ReadFileArgs
		if err := decodeStrictObject(raw, &args); err != nil {
			return DecodedCall{}, err
		}
		if strings.TrimSpace(args.Path) == "" {
			return DecodedCall{}, fmt.Errorf("%w: read path is required", ErrInvalidArguments)
		}
		return DecodedCall{Tool: name, Read: &args}, nil
	case protocol.ToolWriteFile:
		var args protocol.WriteFileArgs
		if err := decodeStrictObject(raw, &args); err != nil {
			return DecodedCall{}, err
		}
		if strings.TrimSpace(args.Path) == "" {
			return DecodedCall{}, fmt.Errorf("%w: write path is required", ErrInvalidArguments)
		}
		return DecodedCall{Tool: name, Write: &args}, nil
	default:
		return DecodedCall{}, fmt.Errorf("%w: unknown tool %q", ErrInvalidArguments, name)
	}
}

func decodeStrictObject(raw json.RawMessage, destination any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: arguments must be a JSON object", ErrInvalidArguments)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArguments, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing JSON value", ErrInvalidArguments)
	}
	return nil
}

func Spec(name string) (protocol.ToolSpec, bool) {
	switch name {
	case protocol.ToolListFiles:
		return protocol.ToolSpec{
			Name:        name,
			Description: "List immediate workspace entries. Paths resolving outside the workspace are omitted.",
			InputSchema: protocol.ListFilesSchema,
		}, true
	case protocol.ToolReadFile:
		return protocol.ToolSpec{
			Name:        name,
			Description: "Read a regular file inside the workspace, with a hard output cap.",
			InputSchema: protocol.ReadFileSchema,
		}, true
	case protocol.ToolWriteFile:
		return protocol.ToolSpec{
			Name:        name,
			Description: "Atomically replace one workspace file after explicit one-time user approval.",
			InputSchema: protocol.WriteFileSchema,
		}, true
	default:
		return protocol.ToolSpec{}, false
	}
}

func (w *Workspace) PrepareList(args protocol.ListFilesArgs) (*ListOperation, error) {
	resolved, err := w.ResolveExisting(args.Path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved.Canonical)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot inspect directory", ErrInvalidPath)
	}
	if !info.IsDir() {
		return nil, ErrNotDirectory
	}
	maxEntries := args.MaxEntries
	if maxEntries == 0 {
		maxEntries = DefaultListEntries
	}
	return &ListOperation{
		workspace:  w,
		relative:   resolved.Relative,
		maxEntries: maxEntries,
	}, nil
}

func (op *ListOperation) Execute(ctx context.Context) (Output, error) {
	if err := ctx.Err(); err != nil {
		return Output{}, err
	}
	native := "."
	if op.relative != "" && op.relative != "." {
		native = relativeNative(op.relative)
	}
	directory, err := op.workspace.rootFS.Open(native)
	if err != nil {
		return Output{}, fmt.Errorf("open directory: %w", err)
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return Output{}, fmt.Errorf("read directory: %w", err)
	}

	type visibleEntry struct {
		name    string
		display string
	}
	visible := make([]visibleEntry, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Output{}, err
		}
		name := entry.Name()
		entryPath := filepath.Join(native, name)
		entryType := entry.Type()
		if entryType&os.ModeSymlink != 0 {
			// os.Root.Stat 会拒绝越界符号链接；越界项直接省略，不暴露外部目标名称。
			info, statErr := op.workspace.rootFS.Stat(entryPath)
			if statErr != nil {
				continue
			}
			if info.IsDir() {
				visible = append(visible, visibleEntry{name: name, display: name + "/"})
			} else if info.Mode().IsRegular() {
				visible = append(visible, visibleEntry{name: name, display: name})
			}
			continue
		}
		if entry.IsDir() {
			visible = append(visible, visibleEntry{name: name, display: name + "/"})
		} else if entryType == 0 || entryType.IsRegular() {
			visible = append(visible, visibleEntry{name: name, display: name})
		}
	}
	sort.Slice(visible, func(i, j int) bool { return visible[i].name < visible[j].name })
	truncated := len(visible) > op.maxEntries
	if truncated {
		visible = visible[:op.maxEntries]
	}
	names := make([]string, len(visible))
	for index, entry := range visible {
		names[index] = entry.display
	}
	payload := struct {
		Path      string   `json:"path"`
		Entries   []string `json:"entries"`
		Truncated bool     `json:"truncated"`
	}{
		Path:      op.relative,
		Entries:   names,
		Truncated: truncated,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Output{}, err
	}
	return Output{
		Data:       encoded,
		MediaType:  "application/json",
		Truncated:  truncated,
		TotalBytes: int64(len(encoded)),
	}, nil
}

func (w *Workspace) PrepareRead(args protocol.ReadFileArgs) (*ReadOperation, error) {
	resolved, err := w.ResolveExisting(args.Path)
	if err != nil {
		return nil, err
	}
	relative := relativeNative(resolved.Relative)
	if relative == "." {
		return nil, ErrNotRegularFile
	}
	file, err := w.rootFS.Open(relative)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open file", ErrInvalidPath)
	}
	info, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil {
		return nil, fmt.Errorf("%w: cannot inspect file", ErrInvalidPath)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close file: %w", closeErr)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	return &ReadOperation{workspace: w, relative: resolved.Relative}, nil
}

func (op *ReadOperation) Execute(ctx context.Context) (Output, error) {
	return op.ExecuteWithOverread(ctx, 0)
}

func (op *ReadOperation) ExecuteWithOverread(ctx context.Context, extra int) (Output, error) {
	if err := ctx.Err(); err != nil {
		return Output{}, err
	}
	file, err := op.workspace.rootFS.Open(relativeNative(op.relative))
	if err != nil {
		return Output{}, fmt.Errorf("open file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Output{}, fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Output{}, ErrNotRegularFile
	}

	if extra < 0 {
		extra = 0
	}
	readLimit := MaxReadBytes + extra
	if readLimit < MaxReadBytes {
		readLimit = MaxReadBytes
	}
	data := make([]byte, 0, minInt64(int64(readLimit), info.Size()))
	buffer := make([]byte, 32*1024)
	for len(data) < readLimit {
		if err := ctx.Err(); err != nil {
			return Output{}, err
		}
		want := readLimit - len(data)
		if want > len(buffer) {
			want = len(buffer)
		}
		read, readErr := file.Read(buffer[:want])
		if read > 0 {
			data = append(data, buffer[:read]...)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return Output{}, fmt.Errorf("read file: %w", readErr)
		}
	}
	totalBytes := info.Size()
	if totalBytes < int64(len(data)) {
		totalBytes = int64(len(data))
	}
	truncated := totalBytes > int64(MaxReadBytes)
	mediaType := "application/octet-stream"
	if utf8.Valid(data) && !bytes.ContainsRune(data, '\x00') {
		mediaType = "text/plain; charset=utf-8"
	}
	return Output{
		Data:       data,
		MediaType:  mediaType,
		Truncated:  truncated,
		TotalBytes: totalBytes,
	}, nil
}

func (w *Workspace) PrepareWrite(ctx context.Context, args protocol.WriteFileArgs) (*WriteOperation, error) {
	resolved, err := w.ResolveTarget(args.Path)
	if err != nil {
		return nil, err
	}
	relative := relativeNative(resolved.Relative)
	if relative == "." {
		return nil, ErrNotRegularFile
	}
	content := []byte(args.Content)
	operation := &WriteOperation{
		WorkspaceRoot: w.root,
		CanonicalPath: resolved.Canonical,
		RelativePath:  resolved.Relative,
		Existed:       resolved.Exists,
		TargetSHA256:  protocol.DigestBytes(content),
		TargetBytes:   int64(len(content)),
		content:       append([]byte(nil), content...),
		contentString: args.Content,
	}
	if !resolved.Exists {
		parent := filepath.Dir(relative)
		info, statErr := w.rootFS.Stat(parent)
		if statErr != nil || !info.IsDir() {
			return nil, fmt.Errorf("%w: parent directory is unavailable", ErrInvalidPath)
		}
		return operation, nil
	}

	info, hash, sample, err := hashRegularFile(ctx, w.rootFS, relative, DiffSampleBytes)
	if err != nil {
		return nil, err
	}
	digest := hash
	operation.OriginalSHA256 = &digest
	operation.OriginalBytes = info.Size()
	operation.OriginalMode = info.Mode().Perm()
	operation.OriginalSample = sample
	operation.OriginalSampleTruncated = info.Size() > int64(len(sample))
	return operation, nil
}

func (op *WriteOperation) TargetSample(limit int) ([]byte, bool) {
	sample := op.content
	if limit > 0 && len(sample) > limit {
		sample = sample[:limit]
	}
	return append([]byte(nil), sample...), len(op.content) > len(sample)
}

func (op *WriteOperation) Refresh(ctx context.Context) (*WriteOperation, error) {
	workspace, err := OpenWorkspace(op.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	defer workspace.Close()
	return workspace.PrepareWrite(ctx, protocol.WriteFileArgs{
		Path:    op.RelativePath,
		Content: op.contentString,
	})
}

type ApplyOptions struct {
	Deadline      time.Time
	Now           func() time.Time
	BeforeReplace func() error
	AfterReplace  func() error
	AfterSync     func() error
	AfterRename   func() error
}

func (op *WriteOperation) Apply(ctx context.Context, options ApplyOptions) (WriteOutcome, error) {
	// 恢复逻辑依赖这条路径；不允许调用方通过构造操作绕过工作区相对路径约束。
	if _, err := (&Workspace{root: op.WorkspaceRoot}).relative(op.CanonicalPath); err != nil {
		return WriteOutcome{}, err
	}
	if options.Deadline.IsZero() {
		return WriteOutcome{}, ErrApprovalExpired
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	writeCtx, cancel := context.WithDeadline(ctx, options.Deadline)
	defer cancel()
	checkDeadline := func() error {
		if err := writeCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return ErrApprovalExpired
			}
			return err
		}
		if !now().Before(options.Deadline) {
			return ErrApprovalExpired
		}
		return nil
	}
	if err := checkDeadline(); err != nil {
		return WriteOutcome{}, err
	}
	target := relativeNative(op.RelativePath)
	if target == "." || filepath.IsAbs(target) || strings.HasPrefix(target, ".."+string(filepath.Separator)) {
		return WriteOutcome{}, ErrInvalidPath
	}
	directory := filepath.Dir(target)
	workspace, err := OpenWorkspace(op.WorkspaceRoot)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer workspace.Close()
	unlockWorkspace, err := lockTargetDirectory(writeCtx, workspace, directory)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return WriteOutcome{}, ErrApprovalExpired
		}
		return WriteOutcome{}, fmt.Errorf("lock target directory for write: %w", err)
	}
	defer unlockWorkspace()
	if err := op.verifyUnchanged(writeCtx, target, workspace); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return WriteOutcome{}, ErrApprovalExpired
		}
		return WriteOutcome{}, err
	}

	if err := checkDeadline(); err != nil {
		return WriteOutcome{}, err
	}
	// 同目录临时文件写完并同步后再做条件替换；替换前仍会核验原摘要，降低冲突窗口。
	tempName, tempFile, err := createTempFile(workspace, directory, op.OriginalMode, op.Existed)
	if err != nil {
		return WriteOutcome{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = workspace.rootFS.Remove(tempName)
		}
	}()
	writeErr := writeWithContext(writeCtx, tempFile, op.content)
	if writeErr == nil {
		writeErr = tempFile.Sync()
	}
	closeErr := tempFile.Close()
	if writeErr != nil {
		if errors.Is(writeCtx.Err(), context.DeadlineExceeded) || errors.Is(writeErr, context.DeadlineExceeded) {
			return WriteOutcome{}, ErrApprovalExpired
		}
		return WriteOutcome{}, writeErr
	}
	if closeErr != nil {
		return WriteOutcome{}, closeErr
	}
	if op.Existed {
		if err := workspace.rootFS.Chmod(tempName, op.OriginalMode); err != nil {
			return WriteOutcome{}, fmt.Errorf("preserve target mode: %w", err)
		}
	}
	if err := op.verifyUnchanged(writeCtx, target, workspace); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return WriteOutcome{}, ErrApprovalExpired
		}
		return WriteOutcome{}, err
	}
	if err := checkDeadline(); err != nil {
		return WriteOutcome{}, err
	}
	if options.BeforeReplace != nil {
		if err := options.BeforeReplace(); err != nil {
			return WriteOutcome{}, err
		}
	}
	if err := checkDeadline(); err != nil {
		return WriteOutcome{}, err
	}
	applied, replaceErr := replaceTargetConditional(
		writeCtx,
		workspace,
		directory,
		tempName,
		target,
		op.Existed,
		op.OriginalSHA256,
		op.TargetSHA256,
	)
	if replaceErr != nil {
		if applied {
			cleanup = false
			return WriteOutcome{Applied: true, TargetSHA256: op.TargetSHA256}, replaceErr
		}
		return WriteOutcome{}, replaceErr
	}
	cleanup = false
	outcome := WriteOutcome{Applied: true, TargetSHA256: op.TargetSHA256}

	if options.AfterReplace != nil {
		if err := options.AfterReplace(); err != nil {
			return outcome, err
		}
	}
	syncErr := syncRootDirectoryFn(workspace, directory)
	if syncErr != nil {
		return outcome, fmt.Errorf("sync target directory: %w", syncErr)
	}
	if options.AfterSync != nil {
		if err := options.AfterSync(); err != nil {
			return outcome, err
		}
	}
	_, verified, _, verifyErr := hashRegularFileFn(writeCtx, workspace.rootFS, target, 0)
	if verifyErr == nil {
		outcome.VerifiedSHA256 = verified
	}
	if verifyErr != nil {
		return outcome, fmt.Errorf("verify written target: %w", verifyErr)
	}
	if verified != op.TargetSHA256 {
		return outcome, errors.New("written target digest mismatch")
	}
	if options.AfterRename != nil {
		if err := options.AfterRename(); err != nil {
			return outcome, err
		}
	}
	return outcome, nil
}

func (op *WriteOperation) verifyUnchanged(ctx context.Context, target string, workspace *Workspace) error {
	info, err := workspace.rootFS.Lstat(target)
	if !op.Existed {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect new target: %w", err)
		}
		_ = info
		return ErrTargetChanged
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrTargetChanged
		}
		return fmt.Errorf("inspect existing target: %w", err)
	}
	if !info.Mode().IsRegular() {
		// 已验证的目标路径若被替换为符号链接，不再跟随，避免审批后重定向。
		return ErrTargetChanged
	}
	_, digest, _, err := hashRegularFile(ctx, workspace.rootFS, target, 0)
	if err != nil {
		if errors.Is(err, ErrNotRegularFile) {
			return ErrTargetChanged
		}
		return err
	}
	if op.OriginalSHA256 == nil || digest != *op.OriginalSHA256 {
		return ErrTargetChanged
	}
	return nil
}

func createTempFile(workspace *Workspace, directory string, mode os.FileMode, preserveExactMode bool) (string, *os.File, error) {
	for attempt := 0; attempt < 10; attempt++ {
		random := make([]byte, 8)
		if _, err := rand.Read(random); err != nil {
			return "", nil, fmt.Errorf("generate temp name: %w", err)
		}
		name := filepath.Join(directory, ".agent-cli-"+hex.EncodeToString(random)+".tmp")
		createMode := os.FileMode(0o644)
		if preserveExactMode {
			createMode = mode
		}
		file, err := workspace.rootFS.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, createMode)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("create temporary target: %w", err)
		}
		return name, file, nil
	}
	return "", nil, errors.New("could not allocate temporary target")
}

func syncRootDirectory(workspace *Workspace, directory string) error {
	if directory == "" {
		directory = "."
	}
	dir, err := workspace.rootFS.Open(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil && goruntime.GOOS != "windows" {
		return err
	}
	return nil
}

func hashRegularFile(ctx context.Context, rootFS *os.Root, relative string, sampleLimit int) (os.FileInfo, string, []byte, error) {
	file, err := rootFS.Open(relative)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil, os.ErrNotExist
		}
		return nil, "", nil, fmt.Errorf("%w: cannot open file", ErrInvalidPath)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, "", nil, fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", nil, ErrNotRegularFile
	}
	hasher := sha256.New()
	buffer := make([]byte, 32*1024)
	sample := make([]byte, 0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", nil, err
		}
		read, readErr := file.Read(buffer)
		if read > 0 {
			_, _ = hasher.Write(buffer[:read])
			if sampleLimit > 0 && len(sample) < sampleLimit {
				remaining := sampleLimit - len(sample)
				take := read
				if take > remaining {
					take = remaining
				}
				sample = append(sample, buffer[:take]...)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, "", nil, fmt.Errorf("read file: %w", readErr)
		}
	}
	return info, "sha256:" + hex.EncodeToString(hasher.Sum(nil)), sample, nil
}

func writeWithContext(ctx context.Context, file *os.File, data []byte) error {
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		written, err := file.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func minInt64(left, right int64) int64 {
	if left < right {
		return left
	}
	return right
}
