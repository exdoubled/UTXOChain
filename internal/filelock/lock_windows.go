package filelock

import (
	"golang.org/x/sys/windows"
	"os"
)

// Every process locks the same first byte. Windows permits this range even when the
// lock file is empty.
//
// 所有进程都锁定第一个字节。即使锁文件为空，Windows 也允许锁定这段范围。
func tryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
