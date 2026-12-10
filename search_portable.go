//go:build darwin || windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const rgAnonymousFilter = false
const rgSingleFileArg = "-"

func ripgrepCommand(ctx context.Context, bin string, t *rgTarget, args []string, filter *os.File) (*execution, error) {
	if filter != nil {
		if err := filter.Close(); err != nil {
			return nil, fmt.Errorf("cannot close the temporary include filter: %w", err)
		}
		path, err := filepath.Abs(filter.Name())
		if err != nil {
			return nil, err
		}
		args = rgIgnoreFileArgs(args, path)
	}
	opened, err := t.dir.Stat()
	if err != nil {
		return nil, err
	}
	// exec resolves the working directory by name here. Reject a changed
	// directory before launch, but a local writer can still race the chdir.
	current, err := os.Stat(t.absDir)
	if err != nil || !current.IsDir() || !os.SameFile(opened, current) {
		return nil, errors.New("search directory changed before ripgrep launch")
	}
	cmd := executionCommand(ctx, bin, args...)
	cmd.Dir = t.absDir
	if t.file != nil {
		// Give rg the verified file, not a name it would have to reopen.
		cmd.Stdin = t.file
	}
	return cmd, nil
}
