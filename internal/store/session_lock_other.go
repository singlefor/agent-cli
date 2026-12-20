//go:build !linux && !darwin

package store

import "os"

func lockSession(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func unlockSession(file *os.File) error {
	return file.Close()
}
