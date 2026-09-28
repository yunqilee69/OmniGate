//go:build linux

package autostart

import (
	"strings"
	"testing"
)

func TestSystemdEscape(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"/usr/bin/omnigate", "/usr/bin/omnigate"},
		{"/tmp/my dir/omnigate", `"/tmp/my dir/omnigate"`},
		{`say "hi"`, `"say \"hi\""`},
		{`C:\path`, `"C:\\path"`},
		{"a\tb", `"a	b"`},
		// systemd 自身语法：% 是说明符前缀、$ 触发变量展开，引号挡不住，只能翻倍
		{"/opt/100%/omnigate", "/opt/100%%/omnigate"},
		{"/home/$USER/omnigate", "/home/$$USER/omnigate"},
		{"/tmp/a b%$c", `"/tmp/a b%%$$c"`},
	}
	for _, tt := range tests {
		if got := systemdEscape(tt.in); got != tt.want {
			t.Errorf("systemdEscape(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSystemdUnitContent(t *testing.T) {
	c := Command{
		Name: "omnigate",
		Argv: []string{"/usr/local/bin/omnigate", "start", "--foreground", "--db", "/tmp/my dir/x.db"},
	}
	got := systemdUnitContent(c)
	for _, want := range []string{
		"Restart=on-failure",
		"WantedBy=default.target",
		"Type=simple",
		`ExecStart=/usr/local/bin/omnigate start --foreground --db "/tmp/my dir/x.db"`,
		// 托管标记：更新后非零退出才能让 Restart 拉起新二进制，撞 PID 时按 0 退出免于重启风暴。
		"Environment=OMNIGATE_SUPERVISED=systemd",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("unit missing %q\n%s", want, got)
		}
	}
}
