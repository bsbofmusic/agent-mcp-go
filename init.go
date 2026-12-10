package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func defaultConfigPath() (string, error) {
	home, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "agent-mcp-go", "config.json"), nil
}

func existingWorkspace(path string) (string, error) {
	if path == "" {
		return "", errors.New("--work-root is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	f, err := os.OpenRoot(root)
	if err != nil {
		return "", fmt.Errorf("open work root: %w", err)
	}
	return root, f.Close()
}

// Create missing ancestors with the same private permissions as the config
// directory. Existing user directories retain their permissions.
func ensureInitParent(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("configuration parent is not a directory: %s", dir)
		}
		return nil
	}
	parent := filepath.Dir(dir)
	if !os.IsNotExist(err) || parent == dir {
		return err
	}
	if err := ensureInitParent(parent); err != nil {
		return err
	}
	if err := createInitDir(dir); !os.IsExist(err) {
		return err
	}
	return nil
}

func runInit(args []string) error {
	flags := flag.NewFlagSet("agent-mcp-go init", flag.ExitOnError)
	workRoot := flags.String("work-root", "", "Existing workspace directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("init takes only --work-root <directory>")
	}
	root, err := existingWorkspace(*workRoot)
	if err != nil {
		return err
	}
	path, err := defaultConfigPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	parent := filepath.Dir(dir)
	if !filepath.IsAbs(parent) {
		return errors.New("the user configuration directory must be absolute")
	}
	if _, err := resolveWorkPath(root, dir); err == nil {
		return errors.New("choose a work root that does not contain the private configuration directory")
	}
	if err := ensureInitParent(parent); err != nil {
		return err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}
	dir = filepath.Join(parent, filepath.Base(dir))
	path = filepath.Join(dir, filepath.Base(path))
	if _, err := resolveWorkPath(root, dir); err == nil {
		return errors.New("choose a work root that does not contain the private configuration directory")
	}
	c := Config{
		Listen: "127.0.0.1:3100", WorkRoot: root,
		StateDir: filepath.Join(dir, "state"), TokenFile: filepath.Join(dir, "mcp-token"),
		PublicURL: "http://127.0.0.1:3100",
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// Reserve the directory before either file is created. A second init
	// cannot claim half of the pair, even when both processes start together.
	if err := createInitDir(dir); err != nil {
		return fmt.Errorf("create private configuration directory %s: %w", dir, err)
	}
	var key [24]byte
	if _, err := rand.Read(key[:]); err != nil {
		_ = os.Remove(dir)
		return err
	}
	if err := writeInitFile(c.TokenFile, []byte(hex.EncodeToString(key[:])+"\n")); err != nil {
		_ = os.Remove(dir)
		return err
	}
	// Publish the config last so a successful read always has its token.
	if err := writeInitFile(path, append(raw, '\n')); err != nil {
		_ = os.Remove(c.TokenFile)
		_ = os.Remove(dir)
		return err
	}
	fmt.Printf("Configuration: %s\nToken file: %s\nMCP URL: %s/mcp\n", path, c.TokenFile, c.PublicURL)
	return nil
}

func writeInitFile(path string, data []byte) error {
	f, err := openInitFile(path)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}
