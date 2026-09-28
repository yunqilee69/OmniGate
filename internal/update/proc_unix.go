//go:build unix

package update

import "syscall"

// detachedProcAttr 让重启助手脱离当前进程组独立存活（本进程退出后它继续跑）。
func detachedProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
