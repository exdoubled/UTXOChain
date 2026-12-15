// Package filelock provides nonblocking exclusive locks for local files.
//
// filelock 包提供非阻塞的本地文件独占锁。
package filelock

import (
	"fmt"
	"os"
)

// Acquire holds the lock until the handle is closed. Leave the lock file in place so
// another process cannot create a different file at the same path while the original
// is locked.
//
// Acquire 持锁至文件句柄关闭。保留锁文件可以防止其他进程在原文件仍被锁定时，
// 在同一路径创建另一个文件并单独加锁。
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
