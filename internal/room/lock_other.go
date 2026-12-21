//go:build !unix

package room

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type fileLock struct {
	path string
}

func acquireLock(roomDir string) (*fileLock, error) {
	if err := os.MkdirAll(roomDir, 0700); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(roomDir, ".lock.held")
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = f.Close()
			return &fileLock{path: lockPath}, nil
		}
		if fi, statErr := os.Stat(lockPath); statErr == nil && time.Since(fi.ModTime()) > 2*time.Minute {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout acquiring lock %s", lockPath)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (l *fileLock) Release() {
	if l == nil || l.path == "" {
		return
	}
	_ = os.Remove(l.path)
	l.path = ""
}
