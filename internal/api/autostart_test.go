package api

import (
	"testing"

	"github.com/cloudomni/omnigate/internal/autostart"
)

// 管理台的自启开关必须用 main 注入的构造器：它带着本实例真实生效的 --db/--config/--log，
// 否则面板注册出来的单元会去启动默认实例（丢实例身份），或在不同工作目录下解析相对路径。
func TestAutostartCommandUsesInjectedBuilder(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)

	want := autostart.Command{
		Name: "omnigate-abc12345",
		Argv: []string{"/opt/omnigate", "start", "--foreground", "--db", "/tmp/x.db", "--config", "/tmp/config.yaml"},
	}
	s := New(db, rt, AdminAuth{}, nil, nil,
		WithAutostartCommand(func() (autostart.Command, error) { return want, nil }))

	got, err := s.autostartCommand()
	if err != nil {
		t.Fatalf("autostartCommand: %v", err)
	}
	if got.Name != want.Name || len(got.Argv) != len(want.Argv) {
		t.Fatalf("injected command not used: %+v", got)
	}
	for i := range want.Argv {
		if got.Argv[i] != want.Argv[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, got.Argv[i], want.Argv[i])
		}
	}
}
