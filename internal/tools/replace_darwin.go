//go:build darwin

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
	renameatxNPSyscall = 488
	renameExclFlag     = 0x00000004
	renameSwapFlag     = 0x00000002
)

func renameNoReplace(workspace *Workspace, directory, from, to string) error {
	return renameatxNP(workspace, directory, from, to, renameExclFlag)
}

func renameExchange(workspace *Workspace, directory, from, to string) error {
	return renameatxNP(workspace, directory, from, to, renameSwapFlag)
}

func renameatxNP(workspace *Workspace, directory, from, to string, flags uint) error {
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
		renameatxNPSyscall,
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
