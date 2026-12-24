//go:build !windows

package app

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

const lockName = "pintu.lock"

// tryLock takes an exclusive lock on the data folder, so that only one
// Pintu uses it at a time. The lock is released when the process exits.
func tryLock(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrRunning
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
