package main

import (
	"os/exec"
)

// Match a POSIX Bash execution environment when the platform has one;
// retain /bin/sh as the portable fallback.
func defaultExecShell() string {
	if bash, err := exec.LookPath("bash"); err == nil {
		return bash
	}
	return "/bin/sh"
}
