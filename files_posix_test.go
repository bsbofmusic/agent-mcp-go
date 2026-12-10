//go:build linux || darwin

package main

import (
	"syscall"
	"testing"
)

func makeTestFIFO(t *testing.T, path string) error {
	t.Helper()
	return syscall.Mkfifo(path, 0600)
}

func setPrivateTestTokenACL(*testing.T, string) {}
