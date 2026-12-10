//go:build linux || darwin

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Include ctime, so a same-size edit still invalidates the cached metadata
// when the caller restores mtime. The fast path does not open any files.
func readSkillStatFingerprint(root string, entries []os.DirEntry) (string, bool) {
	h := sha256.New()
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		info, err := os.Stat(filepath.Join(root, name, "SKILL.md"))
		if err != nil {
			fmt.Fprintf(h, "%q\x00missing\n", name)
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() {
			return "", false
		}
		mtime, ctime := skillStatTimes(st)
		fmt.Fprintf(h, "%q\x00%d\x00%d\x00%d\x00%d\n", name, st.Ino, st.Size, mtime, ctime)
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
