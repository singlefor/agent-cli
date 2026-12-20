//go:build linux || darwin

package tools

import (
	"context"
	"errors"
	"syscall"
	"time"
)

func lockTargetDirectory(ctx context.Context, workspace *Workspace, directory string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := workspace.rootFS.Open(directory)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = dir.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = dir.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
	return func() {
		_ = syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
		_ = dir.Close()
	}, nil
}
