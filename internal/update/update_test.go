package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serveRelease 起一个假的 GitHub：API 端点 + releases/download 归档端点。
// apiFail 为 true 时 API 返回 403（模拟未认证限流），驱动 /releases/latest 重定向兜底。
type fakeGitHub struct {
	apiHits     atomic.Int32
	dlHits      atomic.Int32
	redirectHit atomic.Int32

	tag      string
	notes    string
	apiFail  bool
	redirect bool // 重定向端点是否可用
}

func newFakeGitHub(t *testing.T, f *fakeGitHub) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/yunqilee69/OmniGate/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		f.apiHits.Add(1)
		if f.apiFail {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     f.tag,
			"html_url":     "https://github.com/yunqilee69/OmniGate/releases/tag/" + f.tag,
			"published_at": "2026-09-20T10:00:00Z",
			"body":         f.notes,
		})
	})
	mux.HandleFunc("/yunqilee69/OmniGate/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		f.redirectHit.Add(1)
		if !f.redirect {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Location", "https://github.com/yunqilee69/OmniGate/releases/tag/"+f.tag)
		w.WriteHeader(http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestInfoFromAPI(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows 恒 CanApply=false（一键更新不提供），这两个用例断言的是 binary 安装形态。
		t.Skip("CanApply 断言不适用于 windows")
	}

	f := &fakeGitHub{tag: "v0.7.3", notes: "## 变更\n- 新增检查更新"}
	srv := newFakeGitHub(t, f)

	c := New(Options{Version: "0.7.2", Commit: "abc1234", BuildDate: "2026-09-01", ExecPath: "/usr/local/bin/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase, c.opts.CDNBase = srv.URL, srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.Current != "0.7.2" || info.Commit != "abc1234" {
		t.Fatalf("current fields wrong: %+v", info)
	}
	if info.Latest != "v0.7.3" {
		t.Errorf("Latest = %q, want v0.7.3", info.Latest)
	}
	if !info.UpdateAvailable {
		t.Error("UpdateAvailable = false, want true")
	}
	if !info.CanApply {
		t.Errorf("CanApply = false, want true (hint %q)", info.ApplyHint)
	}
	if info.Notes != f.notes {
		t.Errorf("Notes = %q, want %q", info.Notes, f.notes)
	}
	if info.ReleaseURL != "https://github.com/yunqilee69/OmniGate/releases/tag/v0.7.3" {
		t.Errorf("ReleaseURL = %q", info.ReleaseURL)
	}
	if info.CheckedAt == 0 {
		t.Error("CheckedAt = 0, want set")
	}
	if info.FromCache {
		t.Error("FromCache = true on first call")
	}
	if info.Error != "" {
		t.Errorf("Error = %q, want empty", info.Error)
	}
	if info.InstallKind != "binary" {
		t.Errorf("InstallKind = %q, want binary", info.InstallKind)
	}
	if info.AutoRestart {
		t.Error("AutoRestart = true, want false without Background")
	}
}

func TestInfoCacheAndForce(t *testing.T) {
	f := &fakeGitHub{tag: "v0.7.3"}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate", CacheTTL: time.Hour})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	first := c.Info(context.Background(), false)
	second := c.Info(context.Background(), false)
	if second.FromCache != true {
		t.Error("second call should hit cache")
	}
	if n := f.apiHits.Load(); n != 1 {
		t.Errorf("API hits = %d, want 1 (cache must suppress repeat calls)", n)
	}
	if first.Latest != second.Latest {
		t.Errorf("cached result differs: %q vs %q", first.Latest, second.Latest)
	}

	if info := c.Info(context.Background(), true); info.FromCache {
		t.Error("force=true must bypass cache")
	}
	if n := f.apiHits.Load(); n != 2 {
		t.Errorf("API hits = %d after force, want 2", n)
	}
}

func TestInfoCacheExpiry(t *testing.T) {
	f := &fakeGitHub{tag: "v0.7.3"}
	srv := newFakeGitHub(t, f)
	now := time.Now()
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate", CacheTTL: time.Minute})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL
	c.now = func() time.Time { return now }

	c.Info(context.Background(), false)
	now = now.Add(30 * time.Second)
	if info := c.Info(context.Background(), false); !info.FromCache {
		t.Error("within TTL should be cached")
	}
	now = now.Add(2 * time.Minute)
	if info := c.Info(context.Background(), false); info.FromCache {
		t.Error("past TTL should refetch")
	}
	if n := f.apiHits.Load(); n != 2 {
		t.Errorf("API hits = %d, want 2", n)
	}
}

// API 限流（403）时必须靠 /releases/latest 的 302 兜底拿到 tag。
func TestInfoFallsBackToRedirect(t *testing.T) {
	f := &fakeGitHub{tag: "v0.8.0", apiFail: true, redirect: true}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.Error != "" {
		t.Fatalf("unexpected error: %s", info.Error)
	}
	if info.Latest != "v0.8.0" || !info.UpdateAvailable {
		t.Errorf("fallback tag not used: %+v", info)
	}
	if info.Notes != "" {
		t.Error("redirect fallback carries no notes")
	}
	if !strings.HasSuffix(info.ReleaseURL, "/tag/v0.8.0") {
		t.Errorf("ReleaseURL = %q", info.ReleaseURL)
	}
}

// 两条路径都失败：仍要返回本机信息，错误放在 Error 里，不能是空响应。
func TestInfoNetworkFailure(t *testing.T) {
	f := &fakeGitHub{tag: "v0.8.0", apiFail: true, redirect: false}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "0.7.2", Commit: "deadbee", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.Error == "" {
		t.Fatal("Error should be set when both sources fail")
	}
	if info.Current != "0.7.2" || info.Commit != "deadbee" {
		t.Errorf("local info must survive network failure: %+v", info)
	}
	if info.Latest != "" || info.UpdateAvailable {
		t.Errorf("no latest version expected: %+v", info)
	}
	if info.ReleaseURL == "" {
		t.Error("ReleaseURL should fall back to the releases page")
	}
	// 失败也要缓存（更短 TTL），否则每次翻页都重试
	c.Info(context.Background(), false)
	if n := f.apiHits.Load(); n != 1 {
		t.Errorf("API hits = %d, want 1 (errors are cached too)", n)
	}
}

func TestInfoSameVersionNotUpdatable(t *testing.T) {
	f := &fakeGitHub{tag: "v0.7.2"}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.UpdateAvailable {
		t.Error("UpdateAvailable = true for identical version (v-prefix must not matter)")
	}
	if info.CanApply {
		t.Error("CanApply = true with nothing to install")
	}
}

// 本地自建 tag 比最新发布新时不提供"降级更新"。
func TestInfoLocalNewerNoDowngrade(t *testing.T) {
	f := &fakeGitHub{tag: "v0.7.2"}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "1.0.0", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.UpdateAvailable || info.CanApply {
		t.Errorf("downgrade must not be offered: %+v", info)
	}
}

// dev 开发构建：红点不亮，但允许手动装最新版（CanApply 仍为 true）。
func TestInfoDevBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows 恒 CanApply=false（一键更新不提供），这两个用例断言的是 binary 安装形态。
		t.Skip("CanApply 断言不适用于 windows")
	}

	f := &fakeGitHub{tag: "v0.7.3"}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "dev", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Info(context.Background(), false)
	if info.UpdateAvailable {
		t.Error("dev build must not show an update badge")
	}
	if !info.CanApply {
		t.Errorf("dev build should still be able to install the latest release: %+v", info)
	}
	if info.Latest != "v0.7.3" {
		t.Errorf("Latest = %q", info.Latest)
	}
}

func TestLocalInstallKind(t *testing.T) {
	tests := []struct {
		name     string
		execPath string
		want     string
	}{
		{"standalone", "/usr/local/bin/omnigate", "binary"},
		{"npm vendor", "/usr/lib/node_modules/@cloudomni/omnigate/vendor/omnigate", "npm"},
		{"windows npm", `C:\Users\u\AppData\Roaming\npm\node_modules\@cloudomni\omnigate\vendor\omnigate.exe`, "npm"},
		{"node_modules substring without segment", "/opt/node_modules_backup/omnigate", "binary"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(Options{Version: "0.7.2", ExecPath: tt.execPath})
			if got := c.InstallKind(); got != tt.want {
				t.Errorf("InstallKind(%q) = %q, want %q", tt.execPath, got, tt.want)
			}
		})
	}
}

// Local 不触网：自动检查关掉或网络不可用时仍要能展示当前版本。
func TestLocalNeverHitsNetwork(t *testing.T) {
	f := &fakeGitHub{tag: "v0.7.3"}
	srv := newFakeGitHub(t, f)
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate"})
	c.opts.APIBase, c.opts.GitHubBase = srv.URL, srv.URL

	info := c.Local()
	if info.Current != "0.7.2" || info.Latest != "" || info.CheckedAt != 0 {
		t.Errorf("Local() should only carry local fields: %+v", info)
	}
	if n := f.apiHits.Load(); n != 0 {
		t.Errorf("Local() made %d API calls, want 0", n)
	}
}

// Local 不触网，也就无从得知目标版本，不能声称可一键更新——否则关掉自动检查时
// 管理台会凭空多出一个点了必然失败的按钮。平台可替换能力仍由 Info/ApplyHint 透出。
func TestLocalDoesNotClaimCanApply(t *testing.T) {
	c := New(Options{Version: "0.7.2", ExecPath: filepath.Join("tmp", "omnigate")})
	if info := c.Local(); info.CanApply {
		t.Errorf("Local() 不应声称可更新: %+v", info)
	}
	if supported, _ := c.applySupport("binary"); runtime.GOOS != "windows" && !supported {
		t.Error("独立二进制在非 Windows 平台应可一键更新（经 Info 判断）")
	}
}

func TestArchiveURLs(t *testing.T) {
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate", GitHubBase: "https://gh.test", CDNBase: "https://cdn.test"})
	primary, fallback := c.archiveURLs("v0.7.3")
	// GitHub 路径段必须用带 v 的 tag 原文：本仓库 tag 是 v0.7.3，写成 0.7.3 会 404。
	if !strings.HasPrefix(primary, "https://gh.test/yunqilee69/OmniGate/releases/download/v0.7.3/") {
		t.Errorf("primary = %q", primary)
	}
	if !strings.HasPrefix(fallback, "https://cdn.test/v0.7.3/") {
		t.Errorf("fallback = %q", fallback)
	}

	t.Setenv("OMNIGATE_USE_CDN", "1")
	if primary, fallback = c.archiveURLs("v0.7.3"); !strings.HasPrefix(primary, "https://cdn.test/") {
		t.Errorf("OMNIGATE_USE_CDN primary = %q", primary)
	}
	if !strings.HasPrefix(fallback, "https://gh.test/") {
		t.Errorf("OMNIGATE_USE_CDN fallback = %q", fallback)
	}

	t.Setenv("OMNIGATE_GH_PROXY", "https://proxy.test/")
	if primary, _ = c.archiveURLs("v0.7.3"); !strings.HasPrefix(primary, "https://cdn.test/") {
		t.Errorf("proxy must not touch the CDN url: %q", primary)
	}
	t.Setenv("OMNIGATE_USE_CDN", "0")
	if primary, _ = c.archiveURLs("v0.7.3"); !strings.HasPrefix(primary, "https://proxy.test/https://gh.test/") {
		t.Errorf("OMNIGATE_GH_PROXY not applied: %q", primary)
	}
}

// 校验和只认官方源：镜像投毒挡不住，宁可失败也不接受无法自证的哈希。
func TestChecksumURLIsOfficialOnly(t *testing.T) {
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate", GitHubBase: "https://gh.test", CDNBase: "https://cdn.test"})
	t.Setenv("OMNIGATE_USE_CDN", "1") // 即便归档走 CDN，校验和仍必须来自官方
	got := c.checksumURL("v0.7.3")
	if !strings.HasPrefix(got, "https://gh.test/yunqilee69/OmniGate/releases/download/v0.7.3/omnigate_0.7.3_checksums.txt") {
		t.Errorf("checksumURL = %q", got)
	}
	if strings.Contains(got, "cdn.test") {
		t.Errorf("checksum must not come from the CDN: %q", got)
	}
}

// releaseURL 同样要用带 v 的 tag 原文。
func TestReleaseURLKeepsVPrefix(t *testing.T) {
	c := New(Options{Version: "0.7.2", ExecPath: "/tmp/omnigate", GitHubBase: "https://gh.test"})
	if got := c.releaseURL("v0.7.3"); got != "https://gh.test/yunqilee69/OmniGate/releases/tag/v0.7.3" {
		t.Errorf("releaseURL = %q", got)
	}
}

func TestExpectedChecksum(t *testing.T) {
	text := "abc123  omnigate-0.7.2-linux-amd64.tar.gz\n" +
		"def456  omnigate-0.7.2-darwin-arm64.tar.gz\n" +
		"ghi789  omnigate_0.7.2_checksums.txt\n"
	tests := []struct {
		name string
		file string
		want string
	}{
		{"first", "omnigate-0.7.2-linux-amd64.tar.gz", "abc123"},
		{"second", "omnigate-0.7.2-darwin-arm64.tar.gz", "def456"},
		{"missing", "omnigate-0.7.2-windows-amd64.tar.gz", ""},
		{"empty text", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := expectedChecksum(text, tt.file); got != tt.want {
				t.Errorf("expectedChecksum(%q) = %q, want %q", tt.file, got, tt.want)
			}
		})
	}
}

func TestSameInstall(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		exec   string
		want   bool
	}{
		{"match", "/usr/local", "/usr/local/lib/node_modules/@cloudomni/omnigate/vendor/omnigate", true},
		{"nvm mismatch", "/usr/local", "/home/u/.nvm/versions/node/v22/lib/node_modules/@cloudomni/omnigate/vendor/omnigate", false},
		{"unknown prefix", "", "/usr/local/lib/node_modules/@cloudomni/omnigate/vendor/omnigate", true},
		{"not in node_modules", "/usr/local", "/usr/local/bin/omnigate", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sameInstall(tt.prefix, tt.exec); got != tt.want {
				t.Errorf("sameInstall(%q, %q) = %v, want %v", tt.prefix, tt.exec, got, tt.want)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	long := strings.Repeat("好", 100)
	got := truncate(long, 10)
	if !strings.Contains(got, "已截断") {
		t.Errorf("truncate should annotate, got %q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("truncate split a rune: %q", got)
	}
	if short := truncate("short", 100); short != "short" {
		t.Errorf("truncate shortened a short string: %q", short)
	}
}

func TestInfoAutoRestartFlag(t *testing.T) {
	c := New(Options{Version: "1.0.0", ExecPath: "/tmp/omnigate", Background: true})
	if c.Local().AutoRestart {
		t.Error("AutoRestart requires a Shutdown hook")
	}
	c = New(Options{Version: "1.0.0", ExecPath: "/tmp/omnigate", Background: true, Shutdown: func() {}})
	if !c.Local().AutoRestart {
		t.Error("AutoRestart should be true in background mode with a shutdown hook")
	}
}

func TestApplySupport(t *testing.T) {
	// 非 Windows 环境下独立二进制可自更新；npm 安装同样允许（走 npm 全局升级）。
	// Windows 上 applySupport 恒 false（运行中的 exe 不可替换），前两条断言只对类 Unix 成立。
	c := New(Options{Version: "0.7.2", ExecPath: filepath.Join("tmp", "omnigate")})
	ok, hint := c.applySupport("binary")
	if runtime.GOOS != "windows" {
		if !ok || hint != "" {
			t.Errorf("applySupport(binary) = %v, %q", ok, hint)
		}
		ok, hint = c.applySupport("npm")
		if !ok || hint != "" {
			t.Errorf("applySupport(npm) = %v, %q", ok, hint)
		}
	} else if ok || hint == "" {
		t.Errorf("windows applySupport should be false with a hint, got %v, %q", ok, hint)
	}

	// 定位不到可执行文件时不允许一键更新，并给出可读的替代方案
	empty := New(Options{Version: "0.7.2"})
	if ok, hint := empty.applySupport("binary"); ok || hint == "" {
		t.Errorf("applySupport without exec path = %v, %q", ok, hint)
	}
}
