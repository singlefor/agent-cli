package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"agent-cli/internal/protocol"
)

func openToolsTestWorkspace(t *testing.T) (*Workspace, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("before\n"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatalf("open workspace: %v", err)
	}
	t.Cleanup(func() { _ = workspace.Close() })
	return workspace, root
}

func prepareTestWrite(t *testing.T, workspace *Workspace, path, content string) *WriteOperation {
	t.Helper()
	operation, err := workspace.PrepareWrite(context.Background(), protocol.WriteFileArgs{
		Path:    path,
		Content: content,
	})
	if err != nil {
		t.Fatalf("prepare write: %v", err)
	}
	return operation
}

func TestApplyReportsPostReplaceSyncFailure(t *testing.T) {
	workspace, root := openToolsTestWorkspace(t)
	operation := prepareTestWrite(t, workspace, "note.txt", "after\n")
	original := syncRootDirectoryFn
	syncRootDirectoryFn = func(*Workspace, string) error {
		return errors.New("injected directory sync failure")
	}
	t.Cleanup(func() { syncRootDirectoryFn = original })

	outcome, err := operation.Apply(context.Background(), ApplyOptions{
		Deadline: time.Now().Add(time.Minute),
	})
	if err == nil || !strings.Contains(err.Error(), "injected directory sync failure") {
		t.Fatalf("apply error = %v", err)
	}
	if !outcome.Applied || outcome.TargetSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "note.txt")); string(got) != "after\n" {
		t.Fatalf("target content = %q", string(got))
	}
}

func TestApplyReportsPostReplaceVerifyFailure(t *testing.T) {
	workspace, root := openToolsTestWorkspace(t)
	operation := prepareTestWrite(t, workspace, "note.txt", "after\n")
	original := hashRegularFileFn
	hashRegularFileFn = func(context.Context, *os.Root, string, int) (os.FileInfo, string, []byte, error) {
		return nil, "", nil, errors.New("injected target verification failure")
	}
	t.Cleanup(func() { hashRegularFileFn = original })

	outcome, err := operation.Apply(context.Background(), ApplyOptions{
		Deadline: time.Now().Add(time.Minute),
	})
	if err == nil || !strings.Contains(err.Error(), "injected target verification failure") {
		t.Fatalf("apply error = %v", err)
	}
	if !outcome.Applied || outcome.TargetSHA256 != protocol.DigestString("after\n") {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "note.txt")); string(got) != "after\n" {
		t.Fatalf("target content = %q", string(got))
	}
}

func TestConcurrentConditionalReplaceKeepsOneWinner(t *testing.T) {
	workspace, root := openToolsTestWorkspace(t)
	const writers = 12
	operations := make([]*WriteOperation, writers)
	candidates := make([]string, writers)
	for index := range operations {
		candidates[index] = fmt.Sprintf("candidate-%02d\n", index)
		operations[index] = prepareTestWrite(t, workspace, "note.txt", candidates[index])
	}
	start := make(chan struct{})
	results := make(chan error, writers)
	var wait sync.WaitGroup
	for _, operation := range operations {
		wait.Add(1)
		go func(op *WriteOperation) {
			defer wait.Done()
			<-start
			_, err := op.Apply(context.Background(), ApplyOptions{
				Deadline: time.Now().Add(time.Minute),
			})
			results <- err
		}(operation)
	}
	close(start)
	wait.Wait()
	close(results)

	successes := 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrTargetChanged):
		default:
			t.Fatalf("unexpected concurrent apply error: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful replacements = %d, want exactly 1", successes)
	}
	final, err := os.ReadFile(filepath.Join(root, "note.txt"))
	if err != nil {
		t.Fatalf("read final target: %v", err)
	}
	matched := false
	for _, candidate := range candidates {
		if string(final) == candidate {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("final content %q is not one of the candidates", string(final))
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read workspace: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "note.txt" {
		t.Fatalf("unexpected workspace entries after concurrent writes: %+v", entries)
	}
}

func TestConflictRestoreDoesNotOverwriteLaterWriter(t *testing.T) {
	workspace, root := openToolsTestWorkspace(t)
	operation := prepareTestWrite(t, workspace, "note.txt", "agent\n")
	notePath := filepath.Join(root, "note.txt")
	originalHash := hashRegularFileFn
	calls := 0
	hashRegularFileFn = func(ctx context.Context, rootFS *os.Root, name string, limit int) (os.FileInfo, string, []byte, error) {
		info, digest, sample, err := originalHash(ctx, rootFS, name, limit)
		calls++
		// 第 1 次核验刚换出的并发版本；此时再写入第二个并发版本，
		// 使恢复交换必须多收敛一轮，不能覆盖更新的内容。
		if calls == 1 {
			if writeErr := os.WriteFile(notePath, []byte("second-writer\n"), 0o600); writeErr != nil {
				return nil, "", nil, writeErr
			}
		}
		return info, digest, sample, err
	}
	t.Cleanup(func() { hashRegularFileFn = originalHash })

	outcome, err := operation.Apply(context.Background(), ApplyOptions{
		Deadline: time.Now().Add(time.Minute),
		BeforeReplace: func() error {
			return os.WriteFile(notePath, []byte("first-writer\n"), 0o600)
		},
	})
	if !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("apply error = %v, want ErrTargetChanged", err)
	}
	if outcome.Applied {
		t.Fatalf("skipped conflict restore still reported applied: %+v", outcome)
	}
	if got, _ := os.ReadFile(notePath); string(got) != "second-writer\n" {
		t.Fatalf("later writer content was overwritten: %q", string(got))
	}
	if calls != 3 {
		t.Fatalf("hash calls = %d, want 3", calls)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read workspace: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "note.txt" {
		t.Fatalf("unexpected workspace entries after conflict restore: %+v", entries)
	}
}

func TestConflictReconcileCapPreservesBothVersions(t *testing.T) {
	workspace, root := openToolsTestWorkspace(t)
	operation := prepareTestWrite(t, workspace, "note.txt", "agent\n")
	notePath := filepath.Join(root, "note.txt")
	originalHash := hashRegularFileFn
	calls := 0
	writes := 0
	lastWritten := ""
	hashRegularFileFn = func(ctx context.Context, rootFS *os.Root, name string, limit int) (os.FileInfo, string, []byte, error) {
		info, digest, sample, err := originalHash(ctx, rootFS, name, limit)
		calls++
		if calls >= 1 {
			writes++
			lastWritten = fmt.Sprintf("later-writer-%02d\n", writes)
			if writeErr := os.WriteFile(notePath, []byte(lastWritten), 0o600); writeErr != nil {
				return nil, "", nil, writeErr
			}
		}
		return info, digest, sample, err
	}
	t.Cleanup(func() { hashRegularFileFn = originalHash })

	outcome, err := operation.Apply(context.Background(), ApplyOptions{
		Deadline: time.Now().Add(time.Minute),
		BeforeReplace: func() error {
			return os.WriteFile(notePath, []byte("first-writer\n"), 0o600)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "changed repeatedly") {
		t.Fatalf("apply error = %v, want repeated conflict error", err)
	}
	if !outcome.Applied {
		t.Fatalf("cap exhaustion must retain applied receipt, outcome = %+v", outcome)
	}
	if calls != 17 {
		t.Fatalf("hash calls = %d, want 17 for the bounded 16-exchange reconciliation", calls)
	}
	if got, _ := os.ReadFile(notePath); string(got) != lastWritten {
		t.Fatalf("target content = %q, want latest writer %q", string(got), lastWritten)
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		t.Fatalf("read workspace: %v", readErr)
	}
	var backup []byte
	backupName := ""
	for _, entry := range entries {
		if entry.Name() == "note.txt" {
			continue
		}
		backupName = entry.Name()
		backup, readErr = os.ReadFile(filepath.Join(root, entry.Name()))
		if readErr != nil {
			t.Fatalf("read backup %s: %v", entry.Name(), readErr)
		}
	}
	if backupName == "" {
		t.Fatal("cap exhaustion removed the displaced concurrent version")
	}
	if strings.Contains(string(backup), "agent") {
		t.Fatalf("backup %s unexpectedly contains agent payload: %q", backupName, string(backup))
	}
	if string(backup) != "later-writer-16\n" {
		t.Fatalf("backup %s content = %q, want complete previous concurrent version", backupName, string(backup))
	}
	if !strings.Contains(err.Error(), backupName) {
		t.Fatalf("error %q does not identify the preserved backup %s", err.Error(), backupName)
	}
	if len(entries) != 2 {
		t.Fatalf("workspace entries = %d, want target plus one retained version", len(entries))
	}
}

func TestTargetDirectoryLockSharedAcrossWorkspaceRoots(t *testing.T) {
	if goruntime.GOOS != "linux" && goruntime.GOOS != "darwin" {
		t.Skip("directory locks are implemented on Linux and macOS")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatalf("create subdirectory: %v", err)
	}
	outer, err := OpenWorkspace(root)
	if err != nil {
		t.Fatalf("open outer workspace: %v", err)
	}
	t.Cleanup(func() { _ = outer.Close() })
	inner, err := OpenWorkspace(sub)
	if err != nil {
		t.Fatalf("open inner workspace: %v", err)
	}
	t.Cleanup(func() { _ = inner.Close() })

	unlock, err := lockTargetDirectory(context.Background(), outer, "sub")
	if err != nil {
		t.Fatalf("lock outer view: %v", err)
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := lockTargetDirectory(ctx, inner, "."); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inner view lock error = %v, want deadline exceeded while outer lock is held", err)
	}
}
