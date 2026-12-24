//go:build linux || darwin

package main

import (
	"errors"
	"io"
	"os"
	"syscall"
)

const nonblockReadFlag = syscall.O_NONBLOCK

func tryLockLedgerFile(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return errLedgerLocked
	}
	return err
}

func unlockLedgerFile(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}

func checkReplacementACL(*os.Root, string, *os.File) error { return nil }

func replaceRootFile(parent *os.Root, staged, destination string) error {
	return parent.Rename(staged, destination)
}

func createInitDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	if err := os.Chmod(path, 0700); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func openInitFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return f, nil
}

func readPrivateTokenFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("bearer token file must be a regular file")
	}
	if fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("bearer token file must be owner-only (0600)")
	}
	const maxBytes = 16 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if len(data) > maxBytes {
		return nil, errors.New("bearer token file exceeds 16 KiB")
	}
	return data, err
}
