//go:build !unix

package room

import (
	"fmt"
	"os"
	"path/filepath"
)

// DefaultBaseDir returns the default convene base directory on non-Unix platforms.
func DefaultBaseDir() string {
	if env := os.Getenv("CONVENE_DIR"); env != "" {
		return env
	}
	return filepath.Join(os.TempDir(), "convene")
}

func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create convene dir %s: %w", dir, err)
	}
	return nil
}
