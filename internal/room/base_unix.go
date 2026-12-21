//go:build unix

package room

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// DefaultBaseDir returns the hardcoded /tmp/convene-<uid> base directory on Unix.
// Never uses os.TempDir() because TMPDIR varies per session on macOS and in sandboxes.
func DefaultBaseDir() string {
	if env := os.Getenv("CONVENE_DIR"); env != "" {
		return env
	}
	return filepath.Join("/tmp", fmt.Sprintf("convene-%d", os.Getuid()))
}

// ensureSecureDir creates dir with 0700 and verifies ownership and non-symlink status.
func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create convene dir %s: %w", dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat convene dir %s: %w", dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to use symlinked convene dir %s", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("convene path %s is not a directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("convene dir %s is owned by uid %d, expected %d", dir, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm()&0077 != 0 {
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("tighten permissions on %s: %w", dir, err)
		}
	}
	return nil
}
