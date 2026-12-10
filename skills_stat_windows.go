package main

import "os"

// FileInfo.Sys does not expose the POSIX tuple on Windows. Reuse the bounded
// frontmatter fingerprint rather than caching against just size and mtime.
func readSkillStatFingerprint(string, []os.DirEntry) (string, bool) {
	return "", false
}
