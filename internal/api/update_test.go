package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/update"
)

// fakeGitHub 是最小的 GitHub 替身：releases/latest（元数据）+ downloads（归档与校验和）。
// archive 为空时只提供元数据端点。
type fakeGitHub struct {
	tag     string
	notes   string
	hits    int
	archive []byte
}

func newFakeGitHub(t *testing.T, f *fakeGitHub) *httptest.Server {
	t.Helper()
	ver := strings.TrimPrefix(f.tag, "v")
	asset := "omnigate-" + ver + "-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/yunqilee69/OmniGate/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		f.hits++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     f.tag,
			"html_url":     "https://github.com/yunqilee69/OmniGate/releases/tag/" + f.tag,
			"published_at": "2026-09-20T10:00:00Z",
			"body":         f.notes,
		})
	})
	if f.archive != nil {
		sum := sha256.Sum256(f.archive)
		// 发布路径段用带 v 的 tag 原文（与真实 GitHub 一致）；归档文件名才是去 v 的版本号。
		mux.HandleFunc("/yunqilee69/OmniGate/releases/download/"+f.tag+"/"+asset, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(f.archive)
		})
		mux.HandleFunc("/yunqilee69/OmniGate/releases/download/"+f.tag+"/omnigate_"+ver+"_checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n"))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// versionServer 组装挂了更新检查器的 Server（直接调处理器，不经 Router）。
func versionServer(t *testing.T, gh *fakeGitHub, opts update.Options) (*Server, *config.RuntimeManager) {
	t.Helper()
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)

	srv := newFakeGitHub(t, gh)
	opts.APIBase, opts.GitHubBase, opts.CDNBase = srv.URL, srv.URL, srv.URL+"/cdn"
	if opts.ExecPath == "" {
		opts.ExecPath = seededBinary(t, "OLD-BINARY")
	}
	return New(db, rt, AdminAuth{}, nil, nil, WithUpdater(update.New(opts))), rt
}

// seededBinary 造一个假的「已安装二进制」，供替换类断言使用。
func seededBinary(t *testing.T, content string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "omnigate")
	if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
		t.Fatalf("seed binary: %v", err)
	}
	return exe
}

func decodeVersion(t *testing.T, rec *httptest.ResponseRecorder) update.Info {
	t.Helper()
	var info update.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode version response %s: %v", rec.Body.String(), err)
	}
	return info
}

// skipOnWindows：Windows 下不提供一键更新（运行中的 exe 不可替换），
// 涉及真实替换的用例在 Windows 上没有意义。
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("一键更新在 Windows 上不提供")
	}
}

func TestGetVersionAutoCheck(t *testing.T) {
	skipOnWindows(t)
	gh := &fakeGitHub{tag: "v0.7.3", notes: "## 变更"}
	s, _ := versionServer(t, gh, update.Options{Version: "0.7.2", Commit: "abc1234"})

	rec := httptest.NewRecorder()
	s.getVersion(rec, httptest.NewRequest("GET", "/api/version", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body.String())
	}

	info := decodeVersion(t, rec)
	if info.Current != "0.7.2" || info.Latest != "v0.7.3" {
		t.Errorf("versions wrong: %+v", info)
	}
	if !info.UpdateAvailable || !info.CanApply {
		t.Errorf("expected an applicable update: %+v", info)
	}
	if info.Notes != "## 变更" {
		t.Errorf("Notes = %q", info.Notes)
	}
	if gh.hits != 1 {
		t.Errorf("github hits = %d, want 1", gh.hits)
	}
}

// 关掉自动检查后，页面加载不得产生任何外部请求，但仍要能看到当前版本。
func TestGetVersionAutoCheckDisabled(t *testing.T) {
	gh := &fakeGitHub{tag: "v0.7.3"}
	s, rt := versionServer(t, gh, update.Options{Version: "0.7.2"})

	if err := rt.Update(map[string]json.RawMessage{"update.auto_check": json.RawMessage(`false`)}); err != nil {
		t.Fatalf("disable auto check: %v", err)
	}

	rec := httptest.NewRecorder()
	s.getVersion(rec, httptest.NewRequest("GET", "/api/version", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	info := decodeVersion(t, rec)
	if info.Current != "0.7.2" {
		t.Errorf("current version must still be reported: %+v", info)
	}
	if info.Latest != "" {
		t.Errorf("Latest = %q, want empty when auto check is off", info.Latest)
	}
	if info.CanApply {
		// 目标版本未知时不能声称可一键更新，否则管理台会显示一个点了必然失败的按钮。
		t.Errorf("CanApply = true without a known target version: %+v", info)
	}
	if gh.hits != 0 {
		t.Errorf("github hits = %d, want 0 — auto check must stay silent", gh.hits)
	}

	// 用户显式点「检查更新」（force=1）时开关不拦，仍然查询
	rec = httptest.NewRecorder()
	s.getVersion(rec, httptest.NewRequest("GET", "/api/version?force=1", nil))
	if info := decodeVersion(t, rec); info.Latest != "v0.7.3" {
		t.Errorf("forced check must bypass the auto_check switch: %+v", info)
	}
	if gh.hits != 1 {
		t.Errorf("github hits = %d, want 1 after a forced check", gh.hits)
	}
}

// 未注入检查器（测试或嵌入场景）：返回当前版本占位，不 panic。
func TestGetVersionWithoutUpdater(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	s := New(db, rt, AdminAuth{}, nil, nil)

	rec := httptest.NewRecorder()
	s.getVersion(rec, httptest.NewRequest("GET", "/api/version", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if info := decodeVersion(t, rec); info.Current != "dev" {
		t.Errorf("Current = %q, want dev", info.Current)
	}
}

func TestPostUpdateApplyWithoutUpdater(t *testing.T) {
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	s := New(db, rt, AdminAuth{}, nil, nil)

	rec := httptest.NewRecorder()
	s.postUpdateApply(rec, httptest.NewRequest("POST", "/api/update/apply", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", rec.Code)
	}
}

// 已是最新版本返回 409：这不是服务端故障。
func TestPostUpdateApplyNoUpdate(t *testing.T) {
	gh := &fakeGitHub{tag: "v0.7.2"}
	s, _ := versionServer(t, gh, update.Options{Version: "0.7.2"})

	rec := httptest.NewRecorder()
	s.postUpdateApply(rec, httptest.NewRequest("POST", "/api/update/apply", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("code = %d body = %s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "update_failed") {
		t.Errorf("error code missing: %s", rec.Body.String())
	}
}

// 不支持一键更新的环境（这里用"定位不到可执行文件"模拟）返回 500 + 可读的替代方案。
func TestPostUpdateApplyUnsupported(t *testing.T) {
	gh := &fakeGitHub{tag: "v0.7.3"}
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	srv := newFakeGitHub(t, gh)
	s := New(db, rt, AdminAuth{}, nil, nil, WithUpdater(update.New(update.Options{
		Version: "0.7.2", APIBase: srv.URL, GitHubBase: srv.URL, CDNBase: srv.URL,
	})))

	rec := httptest.NewRecorder()
	s.postUpdateApply(rec, httptest.NewRequest("POST", "/api/update/apply", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d body = %s, want 500", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "可执行文件") {
		t.Errorf("hint missing: %s", rec.Body.String())
	}
}

// 一键更新成功：文件被替换、返回 200；后台模式下响应写出后触发优雅退出。
func TestPostUpdateApplySuccess(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("OMNIGATE_GH_PROXY", "")
	t.Setenv("OMNIGATE_USE_CDN", "")

	exe := seededBinary(t, "OLD-BINARY")
	// 归档里放一个真能执行的脚本：更新后重启助手会真的把它拉起来
	newBin := []byte("#!/bin/sh\nexit 0\n")
	gh := &fakeGitHub{tag: "v0.7.3", archive: tarGz(t, binaryNameForTest(), newBin)}

	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	srv := newFakeGitHub(t, gh)

	shutdown := make(chan struct{}, 1)
	s := New(db, rt, AdminAuth{}, nil, nil, WithUpdater(update.New(update.Options{
		Version:    "0.7.2",
		ExecPath:   exe,
		APIBase:    srv.URL,
		GitHubBase: srv.URL,
		CDNBase:    srv.URL + "/cdn",
		Background: true,
		StartArgs:  []string{"start", "--db", filepath.Join(filepath.Dir(exe), "x.db")},
		// 重启助手指向假二进制（内容非可执行脚本），这里只关心钩子被调用
		Shutdown: func() { shutdown <- struct{}{} },
	})))

	rec := httptest.NewRecorder()
	s.postUpdateApply(rec, httptest.NewRequest("POST", "/api/update/apply", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body.String())
	}
	var res update.ApplyResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !res.Updated || res.Version != "v0.7.3" {
		t.Errorf("result = %+v", res)
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != string(newBin) {
		t.Errorf("binary = %q, want the new one", got)
	}

	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("a restarting result must trigger the shutdown hook after the response")
	}
}

// 路由可达性：新增的静态段不能与既有 /api/* 冲突，且都受管理面鉴权保护。
func TestVersionRoutesThroughRouter(t *testing.T) {
	skipOnWindows(t)
	exe := seededBinary(t, "OLD-BINARY")
	gh := &fakeGitHub{tag: "v0.7.3", archive: tarGz(t, binaryNameForTest(), []byte("NEW-BINARY"))}
	db := setupTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	rt := newTestRuntime(t, db)
	srv := newFakeGitHub(t, gh)
	h := New(db, rt, AdminAuth{Username: "admin", Password: "test-token"}, nil, nil,
		WithUpdater(update.New(update.Options{
			Version: "0.7.2", ExecPath: exe,
			APIBase: srv.URL, GitHubBase: srv.URL, CDNBase: srv.URL,
		}))).Router()

	if rec := do(t, h, "GET", "/api/version", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated /api/version code = %d, want 401", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/update/apply", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated /api/update/apply code = %d, want 401", rec.Code)
	}

	rec := do(t, h, "GET", "/api/version", nil, "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/version code = %d body = %s", rec.Code, rec.Body.String())
	}
	if info := decodeVersion(t, rec); !info.UpdateAvailable {
		t.Errorf("expected an update to be offered: %+v", info)
	}

	rec = do(t, h, "POST", "/api/update/apply", nil, "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/update/apply code = %d body = %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "NEW-BINARY" {
		t.Errorf("binary after routed apply = %q", got)
	}
}

func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func binaryNameForTest() string {
	if runtime.GOOS == "windows" {
		return "omnigate.exe"
	}
	return "omnigate"
}
