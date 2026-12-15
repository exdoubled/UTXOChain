// Package filelock provides non-blocking, process-scoped ownership of a local file.
package filelock

import (
	"fmt"
	"os"
)

// Acquire holds the lock until the returned handle is closed. Keep the file in
// place so every process locks the same inode, including after a restart.
func Acquire(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryLock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock %q: %w", path, err)
	}
	return f, nil
}
