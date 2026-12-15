//go:build !windows

package config

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestRestrictCachePermsRejectsSpecialFile(t *testing.T) {
	root := t.TempDir()
	fifo := filepath.Join(root, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restrictCachePerms(root); err == nil {
		t.Fatal("非常规文件（FIFO）应拒绝")
	}
}
