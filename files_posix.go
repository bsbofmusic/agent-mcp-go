//go:build linux || darwin

package main

import (
	"errors"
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

func readPrivateTokenFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("bearer token file must be owner-only (0600)")
	}
	return os.ReadFile(path)
}
