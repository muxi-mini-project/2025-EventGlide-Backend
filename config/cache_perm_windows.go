//go:build windows

package config

import "os"

// Windows 下不做 Unix uid 属主校验，仍保留目录/文件类型与权限检查。
func checkCacheOwner(_ os.FileInfo, _ string) error {
	return nil
}
