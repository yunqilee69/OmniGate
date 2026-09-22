//go:build !linux && !darwin && !windows

package autostart

import "errors"

var errUnsupported = errors.New("当前平台不支持自动开机自启")

func Install(Command) error { return errUnsupported }

func Uninstall(string) error { return errUnsupported }

func State(string) Info { return Info{} }

func Installed(string) (bool, string) { return false, "不支持" }
