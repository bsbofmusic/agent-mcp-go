package main

import (
	"errors"
	"fmt"
	"strings"
)

// IgnoreConfig is the public "ignore" config block. Since v2.2.0 it is only
// translated into ripgrep arguments (see ripgrepIgnoreArgs); there is no Go
// ignore engine any more.
type IgnoreConfig struct {
	UseGitignore       *bool    `json:"use_gitignore,omitempty"`
	UseDefaultPatterns *bool    `json:"use_default_patterns,omitempty"`
	CustomPatterns     []string `json:"custom_patterns,omitempty"`
}

// defaultIgnoredDirNames are pruned unless use_default_patterns is false.
// .git and node_modules are pruned in every configuration.
var defaultIgnoredDirNames = []string{
	"node_modules", ".git", "dist", "build", "out", ".next", ".nuxt",
	".svelte-kit", ".turbo", "coverage", "__pycache__", ".venv", "venv", ".cache",
}

const (
	maxCustomIgnorePatterns = 4096
	maxCustomIgnoreBytes    = 1 << 20
)

// validate keeps the count/size bounds of custom_patterns and rejects the
// gitignore re-include form, which ripgrep's override globs cannot express:
// "-g '!x'" excludes, and a positive "-g x" would turn every search into a
// whitelist instead of re-including a path.
func (i *IgnoreConfig) validate() error {
	if i == nil {
		return nil
	}
	if len(i.CustomPatterns) > maxCustomIgnorePatterns {
		return errors.New("too many custom ignore patterns")
	}
	bytes := 0
	for _, pattern := range i.CustomPatterns {
		bytes += len(pattern)
		if strings.ContainsRune(pattern, '\x00') {
			return errors.New("custom ignore patterns must not contain NUL")
		}
		if strings.ContainsAny(pattern, "\r\n") {
			return errors.New("custom ignore patterns must be one line without control characters")
		}
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "!") {
			return errors.New("custom ignore patterns do not support the negated (!pattern) re-include form; ripgrep override globs can only exclude")
		}
		if err := validateIgnoreGlobSyntax(trimmed); err != nil {
			return fmt.Errorf("invalid custom ignore pattern %q: %w", trimmed, err)
		}
	}
	if bytes > maxCustomIgnoreBytes {
		return errors.New("custom ignore patterns exceed 1 MiB")
	}
	return nil
}

// validateIgnoreGlobSyntax catches malformed glob syntax in custom ignore
// patterns early during config validation so bad patterns cannot silently
// poison or fail searches later.
func validateIgnoreGlobSyntax(pattern string) error {
	inClass := false
	classAtStart := false      // true right after '[' so leading '!' or '^' can negate
	classLiteralClose := false // true right after '[', '[!', or '[^' so ']' is literal
	braceDepth := 0

	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '\\' {
			if i+1 >= len(pattern) {
				return errors.New("trailing backslash")
			}
			i++
			classAtStart = false
			classLiteralClose = false
			continue
		}
		if inClass {
			if classAtStart && (ch == '!' || ch == '^') {
				classAtStart = false
				continue
			}
			classAtStart = false
			if ch == ']' {
				if classLiteralClose {
					classLiteralClose = false
					continue
				}
				inClass = false
				continue
			}
			classLiteralClose = false
			continue
		}
		switch ch {
		case '[':
			inClass = true
			classAtStart = true
			classLiteralClose = true
		case '{':
			braceDepth++
		case '}':
			if braceDepth == 0 {
				return errors.New("unmatched '}'")
			}
			braceDepth--
		}
	}
	if inClass {
		return errors.New("unclosed '['")
	}
	if braceDepth > 0 {
		return errors.New("unclosed '{'")
	}
	return nil
}

// ripgrepIgnoreArgs maps the ignore config to ripgrep flags. The "--glob=!x"
// exclusions it returns must come after any include glob on the command line:
// ripgrep gives later globs precedence, so excludes then win over an include.
// Defaults come first and custom patterns last, so custom patterns have the
// highest precedence. Global git excludes are never read (hermetic result).
func (c Config) ripgrepIgnoreArgs() []string {
	ig := c.Ignore
	args := []string{"--no-ignore-global"}
	if ig != nil && ig.UseGitignore != nil && !*ig.UseGitignore {
		args = append(args, "--no-ignore-vcs")
	}
	args = append(args, "--glob=!.git", "--glob=!node_modules/")
	if ig == nil || ig.UseDefaultPatterns == nil || *ig.UseDefaultPatterns {
		for _, name := range defaultIgnoredDirNames {
			if name == ".git" || name == "node_modules" {
				continue
			}
			args = append(args, "--glob=!"+name+"/")
		}
	}
	if ig != nil {
		for _, pattern := range ig.CustomPatterns {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" || strings.HasPrefix(pattern, "#") {
				continue
			}
			args = append(args, "--glob=!"+pattern)
		}
	}
	return args
}
