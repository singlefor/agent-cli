//go:build linux

package tools

import (
	"errors"
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"syscall"
	"unsafe"
)

const (
	renameNoReplaceFlag = 1
	renameExchangeFlag  = 2
)

func renameNoReplace(workspace *Workspace, directory, from, to string) error {
	return renameat2(workspace, directory, from, to, renameNoReplaceFlag)
}

func renameExchange(workspace *Workspace, directory, from, to string) error {
	return renameat2(workspace, directory, from, to, renameExchangeFlag)
}

func renameat2(workspace *Workspace, directory, from, to string, flags uint) error {
	if renameat2Number == 0 {
		return errAtomicReplaceUnsupported
	}
	if filepath.Dir(from) != directory || filepath.Dir(to) != directory {
		return errors.New("conditional replace requires same-directory paths")
	}
	fromPtr, err := syscall.BytePtrFromString(filepath.Base(from))
	if err != nil {
		return err
	}
	toPtr, err := syscall.BytePtrFromString(filepath.Base(to))
	if err != nil {
		return err
	}
	dir, err := workspace.rootFS.Open(directory)
	if err != nil {
		return fmt.Errorf("open replace directory: %w", err)
	}
	defer dir.Close()
	_, _, errno := syscall.Syscall6(
		uintptr(renameat2Number),
		dir.Fd(),
		uintptr(unsafe.Pointer(fromPtr)),
		dir.Fd(),
		uintptr(unsafe.Pointer(toPtr)),
		uintptr(flags),
		0,
	)
	goruntime.KeepAlive(fromPtr)
	goruntime.KeepAlive(toPtr)
	if errno != 0 {
		if errors.Is(errno, syscall.ENOSYS) || errors.Is(errno, syscall.EINVAL) {
			return errAtomicReplaceUnsupported
		}
		return errno
	}
	return nil
}
