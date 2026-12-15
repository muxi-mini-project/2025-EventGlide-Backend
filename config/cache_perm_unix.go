//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
)

// checkCacheOwner 拒绝非当前进程属主的缓存路径，避免 root 运行时对他人预创建的目录 chmod。
func checkCacheOwner(info os.FileInfo, path string) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("缓存路径属主与当前用户不一致: %s", path)
	}
	return nil
}
