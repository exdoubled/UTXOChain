//go:build unix

package filelock

import (
	"golang.org/x/sys/unix"
	"os"
)

// Fail immediately on contention so a second node reports the busy directory instead
// of hanging at startup.
//
// 锁冲突时立即返回，让第二个节点在启动时报告目录被占用，避免一直等待。
func tryLock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
