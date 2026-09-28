package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 发布源常量。归档名/校验和名与 .goreleaser.yaml 的 name_template 一一对应；
// npm 包版本号按约定与 GitHub tag 一致（见 npm/scripts/postinstall.js）。
const (
	repoOwner = "yunqilee69"
	repoName  = "OmniGate"

	defaultGitHubBase = "https://github.com"
	defaultAPIBase    = "https://api.github.com"
	// defaultCDNBase 是 npm postinstall 用的 R2 镜像：中国大陆直连 GitHub 常失败，
	// 版本查询仍以 GitHub API 为准，归档下载可按 OMNIGATE_USE_CDN=1 优先走这里。
	defaultCDNBase = "https://cdn.yunke.icu/omnigate"

	npmPackage = "@cloudomni/omnigate"

	defaultCacheTTL = time.Hour        // 成功结果的缓存时长
	errorCacheTTL   = 5 * time.Minute  // 失败结果的缓存时长：别让每次翻页都去敲 GitHub
	requestTimeout  = 8 * time.Second  // 元数据查询（API / 302）超时
	downloadTimeout = 10 * time.Minute // 归档下载超时：几十 MB，绝不能用查询的 8s
	maxNotesBytes   = 16 << 10         // Release 说明截断上限，避免响应体过大
)

// Info 是「当前版本 + 最新版本」的完整视图，直接作为 GET /api/version 的响应。
type Info struct {
	Current         string `json:"current"`
	Commit          string `json:"commit"`
	BuildDate       string `json:"build_date"`
	Latest          string `json:"latest"`
	PublishedAt     string `json:"published_at"`
	Notes           string `json:"notes"`
	ReleaseURL      string `json:"release_url"`
	UpdateAvailable bool   `json:"update_available"`
	CheckedAt       int64  `json:"checked_at"`
	FromCache       bool   `json:"from_cache"`
	Error           string `json:"error,omitempty"`

	// InstallKind 为 binary（独立二进制，含 npm 包装层拉下来的 vendor 二进制之外的场景）
	// 或 npm（node_modules 下由 npm 安装）。决定一键更新走哪条路径。
	InstallKind string `json:"install_kind"`
	CanApply    bool   `json:"can_apply"`
	ApplyHint   string `json:"apply_hint,omitempty"`
	// AutoRestart 表示更新完成后服务会自动重启（仅后台守护进程模式可做到）。
	AutoRestart bool `json:"auto_restart"`
}

// Options 由 main 注入的运行环境。
type Options struct {
	Version   string
	Commit    string
	BuildDate string
	// ExecPath 是当前运行的可执行文件路径（os.Executable()）。
	ExecPath string

	// Background 为 true 表示以后台守护进程运行：更新后可以自动重启——
	// 拉起一个等待本进程退出的助手进程，由它重新执行 start。
	Background bool
	// StartArgs 是自动重启时复用的 start 参数（不含可执行文件路径）。
	StartArgs []string
	// Shutdown 触发本进程优雅退出（通常是 signal.NotifyContext 的 stop）。
	Shutdown func()

	// Supervised 表示本进程由开机自启管理器（systemd user / launchd）托管，
	// 但不是自派生守护进程（即 --foreground）。此时更新后由 Restart 以非零退出码
	// 结束自己，交给管理器的 Restart 策略拉起新二进制——原地替换已生效，无需重启助手。
	Supervised bool
	// Restart 由 main 提供：Supervised 模式下更新完成后调用，清理 PID 文件并非零退出。
	Restart func()

	// CacheTTL 版本查询结果缓存时长，<=0 用 defaultCacheTTL（测试可调小）。
	CacheTTL time.Duration
	// HTTPClient 为 nil 时使用默认客户端（走环境代理，8s 超时）。
	HTTPClient *http.Client
	// GitHubBase / APIBase / CDNBase 为空时用默认值（测试与自建镜像可覆盖）。
	GitHubBase string
	APIBase    string
	CDNBase    string
	// Now 为 nil 时用 time.Now。
	Now func() time.Time
}

// cachedRelease 是一次版本查询的结果（成功或失败都缓存，失败用更短的 TTL）。
type cachedRelease struct {
	version     string
	publishedAt string
	notes       string
	url         string
	err         string
	at          time.Time
}

// Checker 负责查询最新版本并执行更新。零值不可用，请用 New 构造。
// 结果带缓存：自动检查在页面加载时触发，没有缓存会每次翻页都打 GitHub（未认证 60 次/小时）。
type Checker struct {
	opts           Options
	client         *http.Client // 元数据查询：8s 超时
	downloadClient *http.Client // 归档下载：长超时（见 downloadTimeout）
	noRedir        *http.Client // 不跟随重定向：用 /releases/latest 的 Location 兜底拿 tag
	now            func() time.Time

	mu     sync.Mutex
	cached *cachedRelease

	// applyMu 串行化更新：两次同时点"一键更新"会写同一个临时文件（按 pid 命名），
	// 交织写出的文件虽然能通过归档校验，却已是损坏的可执行文件。
	applyMu sync.Mutex

	// afterApply 记录 Apply 选定的重启方式，供 AfterResponse 在响应写出后执行。
	// 仅在持有 applyMu 时写入，且在 Apply 返回后由同一请求线程读取，无需额外同步。
	afterApply restartKind
}

// restartKind 更新后如何让新版本生效。
type restartKind int

const (
	restartNone       restartKind = iota // 不自动重启（非托管前台进程）
	restartDaemon                        // 后台守护进程：拉起 --wait-pid 助手进程
	restartSupervised                    // 自启管理器托管：以非零码退出，由 systemd/launchd 拉起
)

// New 构造 Checker。
func New(opts Options) *Checker {
	if opts.CacheTTL <= 0 {
		opts.CacheTTL = defaultCacheTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.GitHubBase = firstNonEmpty(opts.GitHubBase, os.Getenv("OMNIGATE_UPDATE_GITHUB_BASE"), defaultGitHubBase)
	opts.APIBase = firstNonEmpty(opts.APIBase, os.Getenv("OMNIGATE_UPDATE_API_BASE"), defaultAPIBase)
	opts.CDNBase = firstNonEmpty(opts.CDNBase, os.Getenv("OMNIGATE_UPDATE_CDN_BASE"), defaultCDNBase)

	c := &Checker{opts: opts, now: opts.Now}
	if opts.HTTPClient != nil {
		// 测试注入的客户端同时用于查询与下载，便于用 httptest 覆盖两条路径。
		c.client = opts.HTTPClient
		c.downloadClient = opts.HTTPClient
	} else {
		tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
		c.client = &http.Client{Timeout: requestTimeout, Transport: tr}
		c.downloadClient = &http.Client{Timeout: downloadTimeout, Transport: tr}
	}
	c.noRedir = &http.Client{
		Timeout:       requestTimeout,
		Transport:     c.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Local 返回不触网的本机信息：当前版本、安装方式、能否一键更新。
// 用于「自动检查」被关掉时仍能展示当前版本，也用于网络失败时的兜底响应。
//
// CanApply 恒为 false：一键更新的前提是「拿得到目标版本」，而本函数刻意不触网，
// 无从得知目标版本。把平台可替换能力放进 ApplyHint，等 Info 拿到 Latest 后再决定
// CanApply——否则关掉自动检查时管理台会凭空出现一个点了必然失败的「一键更新」按钮。
func (c *Checker) Local() Info {
	kind := c.InstallKind()
	_, hint := c.applySupport(kind)
	return Info{
		Current:     c.opts.Version,
		Commit:      c.opts.Commit,
		BuildDate:   c.opts.BuildDate,
		InstallKind: kind,
		CanApply:    false,
		ApplyHint:   hint,
		AutoRestart: c.autoRestart(),
	}
}

// autoRestart 报告更新后能否自动重启服务。
func (c *Checker) autoRestart() bool {
	if c.opts.Background && c.opts.Shutdown != nil {
		return true
	}
	return c.opts.Supervised && c.opts.Restart != nil
}

// InstallKind 判定当前是怎样装上的：可执行文件位于 node_modules 下即视为 npm 安装。
func (c *Checker) InstallKind() string {
	p := strings.ToLower(strings.ReplaceAll(c.opts.ExecPath, `\`, "/"))
	if strings.Contains(p, "/node_modules/") {
		return "npm"
	}
	return "binary"
}

// Info 返回「当前 + 最新」的完整视图。force 为 true 时跳过缓存（管理台「重新检查」）。
// 查询失败不返回 error：错误以 Info.Error 形式带回，前端仍能展示当前版本。
func (c *Checker) Info(ctx context.Context, force bool) Info {
	info := c.Local()
	rel, fromCache, err := c.latest(ctx, force)
	info.FromCache = fromCache
	if err != nil {
		info.Error = err.Error()
		if info.ReleaseURL == "" {
			info.ReleaseURL = c.releasesURL()
		}
		return info
	}

	info.Latest = rel.version
	info.PublishedAt = rel.publishedAt
	info.Notes = rel.notes
	info.ReleaseURL = firstNonEmpty(rel.url, c.releaseURL(rel.version))
	info.CheckedAt = rel.at.Unix()
	info.UpdateAvailable = IsNewer(c.opts.Version, rel.version)

	// 可一键更新的前提：安装方式支持 + 拿得到目标版本 + 目标版本与当前不同。
	// 当前版本不可解析（dev 开发构建）时 UpdateAvailable 恒为 false，但仍允许手动装最新版。
	if info.Latest == "" || normVersion(info.Latest) == normVersion(c.opts.Version) {
		info.CanApply = false
	} else if _, ok := parseSemver(c.opts.Version); ok && !info.UpdateAvailable {
		// 本地版本比最新发布还新（例如自建 tag），不提供"降级更新"
		info.CanApply = false
	} else if supported, _ := c.applySupport(info.InstallKind); supported {
		info.CanApply = true
	}
	return info
}

// AfterResponse 在「一键更新」的 HTTP 响应写出后调用：稍等片刻再触发重启，
// 让浏览器先收到结果。后台守护进程走优雅退出（等它拉起助手进程），
// 管理器托管的前台进程则非零退出，由 systemd/launchd 拉起新二进制。
func (c *Checker) AfterResponse() {
	var fn func()
	switch c.afterApply {
	case restartDaemon:
		fn = c.opts.Shutdown
	case restartSupervised:
		fn = c.opts.Restart
	}
	if fn == nil {
		return
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		fn()
	}()
}

// latest 读取（或刷新）最新版本。返回的 fromCache 表示本次是否命中缓存。
func (c *Checker) latest(ctx context.Context, force bool) (cachedRelease, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cached != nil && !force {
		ttl := c.opts.CacheTTL
		if c.cached.err != "" {
			ttl = errorCacheTTL
		}
		if c.now().Sub(c.cached.at) < ttl {
			rel := *c.cached
			if rel.err != "" {
				return rel, true, fmt.Errorf("%s", rel.err)
			}
			return rel, true, nil
		}
	}

	rel, err := c.fetch(ctx)
	rel.at = c.now()
	if err != nil {
		rel.err = err.Error()
	}
	c.cached = &rel
	if err != nil {
		return rel, false, err
	}
	return rel, false, nil
}

// fetch 依次尝试 GitHub API 与「/releases/latest 重定向」两条路径。
// API 会因未认证限流（60 次/小时）返回 403，重定向路径只给得到 tag，但足以驱动红点。
func (c *Checker) fetch(ctx context.Context) (cachedRelease, error) {
	rel, apiErr := c.fetchAPI(ctx)
	if apiErr == nil {
		return rel, nil
	}
	tag, redirErr := c.fetchLatestTag(ctx)
	if redirErr != nil {
		// 两条通道的错误都带上：常见原因是仓库私有(404)或 API 限流(403)，
		// 分开看才知道该修网络还是该换镜像。
		return cachedRelease{}, fmt.Errorf("获取最新版本失败（API：%v；直连：%v）", apiErr, redirErr)
	}
	return cachedRelease{version: tag, url: c.releaseURL(tag)}, nil
}

type ghRelease struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

func (c *Checker) fetchAPI(ctx context.Context) (cachedRelease, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", strings.TrimRight(c.opts.APIBase, "/"), repoOwner, repoName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return cachedRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "omnigate-updater/"+normVersion(c.opts.Version))

	resp, err := c.client.Do(req)
	if err != nil {
		return cachedRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cachedRelease{}, fmt.Errorf("GitHub API 返回 %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return cachedRelease{}, err
	}
	var gr ghRelease
	if err := json.Unmarshal(body, &gr); err != nil {
		return cachedRelease{}, fmt.Errorf("解析 GitHub 响应失败: %w", err)
	}
	if gr.TagName == "" {
		return cachedRelease{}, fmt.Errorf("GitHub 响应缺少 tag_name")
	}
	return cachedRelease{
		version:     gr.TagName,
		publishedAt: gr.PublishedAt,
		notes:       truncate(gr.Body, maxNotesBytes),
		url:         gr.HTMLURL,
	}, nil
}

// fetchLatestTag 走 https://github.com/<owner>/<repo>/releases/latest 的 302：
// Location 形如 .../releases/tag/v0.7.2，取末段即最新 tag。不消耗 API 配额。
func (c *Checker) fetchLatestTag(ctx context.Context) (string, error) {
	url := fmt.Sprintf("%s/%s/%s/releases/latest", strings.TrimRight(c.opts.GitHubBase, "/"), repoOwner, repoName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "omnigate-updater/"+normVersion(c.opts.Version))

	resp, err := c.noRedir.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("重定向响应缺少 Location (%s)", resp.Status)
	}
	seg := loc[strings.LastIndex(loc, "/")+1:]
	if !strings.HasPrefix(seg, "v") && !strings.HasPrefix(seg, "V") {
		return "", fmt.Errorf("无法从 %q 解析版本号", loc)
	}
	if _, ok := parseSemver(seg); !ok {
		return "", fmt.Errorf("无法从 %q 解析版本号", loc)
	}
	return seg, nil
}

func (c *Checker) releasesURL() string {
	return fmt.Sprintf("%s/%s/%s/releases", strings.TrimRight(c.opts.GitHubBase, "/"), repoOwner, repoName)
}

func (c *Checker) releaseURL(tag string) string {
	if tag == "" {
		return c.releasesURL()
	}
	return c.releasesURL() + "/tag/" + tagSegment(tag)
}

// archiveURLs 返回归档下载地址，顺序即尝试顺序：默认 GitHub 优先，OMNIGATE_USE_CDN=1 翻转为
// CDN 优先（与 npm postinstall 的双源策略一致）。OMNIGATE_GH_PROXY 只作用于 GitHub 地址。
func (c *Checker) archiveURLs(tag string) (primary, fallback string) {
	name := assetName(tag, runtime.GOOS, runtime.GOARCH)
	gh := c.githubDownloadURL(tag, name)
	cdn := fmt.Sprintf("%s/%s/%s", strings.TrimRight(c.opts.CDNBase, "/"), tagSegment(tag), name)
	if os.Getenv("OMNIGATE_USE_CDN") == "1" {
		return cdn, gh
	}
	return gh, cdn
}

// checksumURL 返回校验和文件地址，只给官方源。
//
// 刻意不回退 CDN：若归档与校验和都取自同一镜像，sha256 只能证明"没传坏"，挡不住镜像
// 同时投毒归档与哈希。校验和的真实性必须由官方源背书，所以官方不可达时宁可失败，
// 也不接受一份无法验证来源的哈希。中国大陆可配 OMNIGATE_GH_PROXY 让官方地址走加速。
func (c *Checker) checksumURL(tag string) string {
	return c.githubDownloadURL(tag, checksumName(tag))
}

// githubDownloadURL 拼官方 GitHub 发布资源地址。
//
// 路径段必须用带 v 前缀的 tag 原文（tagSegment）：GitHub 的 /releases/download/<tag>/
// 要求与 tag 完全一致，而本仓库的 tag 形如 v0.7.2；archivename 里的版本号才去掉 v。
func (c *Checker) githubDownloadURL(tag, asset string) string {
	gh := fmt.Sprintf("%s/%s/%s/releases/download/%s/%s",
		strings.TrimRight(c.opts.GitHubBase, "/"), repoOwner, repoName, tagSegment(tag), asset)
	if p := strings.TrimRight(os.Getenv("OMNIGATE_GH_PROXY"), "/"); p != "" {
		gh = p + "/" + gh
	}
	return gh
}

// truncate 按字节截断并标注，避免超长 Release 说明灌满管理台。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// 不切坏 UTF-8：回退到最近的字符边界
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n\n…（说明过长已截断，完整内容见 GitHub Release）"
}
