//go:build windows

package update

import "syscall"

// detachedProcAttr Windows 下不使用：applySupport 已在 Windows 上关闭一键更新
// （运行中的 exe 不可替换），保留实现只为让本包跨平台可编译。
func detachedProcAttr() *syscall.SysProcAttr { return nil }
