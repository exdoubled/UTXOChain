package tests

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"utxochain/internal/node"
	"utxochain/internal/storage"
)

// TestNodeDirectoryLock covers two path spellings of one directory and a stale owner
// closing its handle after a new owner has acquired the lock.
//
// TestNodeDirectoryLock 检查同一目录的两种路径写法，并验证新持有者取得锁后，
// 旧持有者重复关闭句柄不会影响新锁。
func TestNodeDirectoryLock(t *testing.T) {
	dir := t.TempDir()
	first, err := node.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	for _, p := range []string{dir, dir + string(os.PathSeparator) + "."} {
		other, e := node.Open(p)
		if e == nil {
			other.Close()
			t.Fatal("same data directory allowed")
		}
		if !strings.Contains(e.Error(), "--data") {
			t.Fatal(e)
		}
	}
	other, err := node.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := node.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err = first.Close(); err != nil {
		t.Fatal("double close", err)
	}
	if extra, _, err := storage.Open(dir); err == nil {
		extra.Close()
		t.Fatal("lost second owner's lock")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := next.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

// TestUnlockOnFailedOpen verifies that a broken database cannot leave the directory
// locked after initialization fails.
//
// TestUnlockOnFailedOpen 验证数据库损坏导致初始化失败后，目录锁仍会释放。
func TestUnlockOnFailedOpen(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "chain.db")
	if err := os.WriteFile(db, []byte("invalid database"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, _, err := storage.Open(dir); err == nil {
		s.Close()
		t.Fatal("accepted bad database")
	}
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	s, _, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
}
