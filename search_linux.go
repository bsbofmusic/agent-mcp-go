package main

import (
	"context"
	"os"
	"strconv"
)

const rgAnonymousFilter = true
const rgSingleFileArg = "/proc/self/fd/3"

func ripgrepCommand(ctx context.Context, bin string, t *rgTarget, args []string, filter *os.File) (*execution, error) {
	var extra []*os.File
	if t.file != nil {
		extra = append(extra, t.file)
	}
	if filter != nil {
		args = rgIgnoreFileArgs(args, "/proc/self/fd/"+strconv.Itoa(3+len(extra)))
		extra = append(extra, filter)
	}
	cmd := executionCommand(ctx, bin, args...)
	cmd.Dir = "/proc/self/fd/" + strconv.FormatUint(uint64(t.dir.Fd()), 10)
	cmd.ExtraFiles = extra
	return cmd, nil
}
