// Package recovery 定时探测被自动禁用的「模型 × 密钥」组合，成功后解除该组合的禁用。
//
// 边界（与 design 文档一致）：
//   - 只处理 origin=auto；手动禁用永不自动恢复；
//   - 探测失败只更新探测状态，不改 status / fail_count；
//   - 默认排除 401/403 与昂贵模型类型；video 固定不探；
//   - 多实例按组合租约去重。
package recovery

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/cloudomni/omnigate/internal/breaker"
	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/proxy"
	"github.com/cloudomni/omnigate/internal/store"
)

const (
	defaultPollInterval = 30 * time.Second // 内部轮询步长，真实探测间隔由 next_probe_at 决定
	defaultInitialDelay = 20 * time.Second // 启动后首次扫描延迟，避开建表/回填
	maxProbeErrorLen    = 500
)

// ProbeFunc 单次探测入口。测试注入假实现，避免真的发 HTTP。
type ProbeFunc func(ctx context.Context, modelID, keyID int64, timeout time.Duration) proxy.ProbeResult

// Runner 周期扫描自动禁用组合并尝试恢复。
type Runner struct {
	st  *store.Store
	rt  *config.RuntimeManager
	rec *breaker.Recorder

	now   func() time.Time
	probe ProbeFunc
	// jitter 对退避时长加抖动；测试里可替换为恒等函数。
	jitter func(time.Duration) time.Duration

	pollInterval time.Duration
	initialDelay time.Duration
}

// New 构造探测恢复循环。
func New(st *store.Store, rt *config.RuntimeManager) *Runner {
	return &Runner{
		st:  st,
		rt:  rt,
		rec: breaker.New(st),
		now: time.Now,
		probe: func(ctx context.Context, modelID, keyID int64, timeout time.Duration) proxy.ProbeResult {
			return proxy.ProbeModelKey(ctx, st, rt, modelID, keyID, proxy.ProbeOptions{
				Timeout: timeout,
				Strict:  true,
			})
		},
		jitter:       jitterDuration,
		pollInterval: defaultPollInterval,
		initialDelay: defaultInitialDelay,
	}
}

// Run 阻塞运行，直到 ctx 取消。
func (r *Runner) Run(ctx context.Context) {
	boot := time.NewTimer(r.initialDelay)
	defer boot.Stop()
	tick := time.NewTicker(r.pollInterval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-boot.C:
		case <-tick.C:
		}
		if err := r.RunOnce(ctx); err != nil {
			slog.Warn("probe recovery scan failed", "err", err)
		}
	}
}

type probeJob struct {
	candidate store.ProbeCandidate
	interval  time.Duration
}

// RunOnce 执行一轮候选筛选与探测。导出便于测试与手工触发。
func (r *Runner) RunOnce(ctx context.Context) error {
	cfg := r.rt.Snapshot()
	if !cfg.ProbeRecoverEnabled {
		return nil
	}
	now := r.now()
	candidates, err := r.st.ListProbeCandidates(now.Unix(), cfg.ProbeTypes, cfg.ProbeRecoverAuth)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		return nil
	}
	health, err := r.st.LoadModelHealthAt(now.Unix())
	if err != nil {
		return err
	}
	statusByModel := make(map[int64]string, len(health.Models))
	for _, m := range health.Models {
		status, _, _, _, _, _ := health.StatusOf(m.ID)
		statusByModel[m.ID] = status
	}

	due := make([]probeJob, 0, len(candidates))
	for _, c := range candidates {
		status := statusByModel[c.ModelID]
		if cfg.ProbeMode == store.ProbeModeDisabledOnly && status != "disabled" {
			continue
		}
		interval, ok := effectiveInterval(cfg, status)
		if !ok {
			continue
		}
		// 到期时间取 next_probe_at 与「上次探测 + 有效间隔」的较大值：
		// 模型从 disabled 变成 active 后，剩余组合自动降频，无需批量改写。
		dueAt := c.NextProbeAt
		if alt := c.LastProbeAt + int64(interval/time.Second); alt > dueAt {
			dueAt = alt
		}
		if dueAt > now.Unix() {
			continue
		}
		due = append(due, probeJob{candidate: c, interval: interval})
	}
	if len(due) == 0 {
		return nil
	}

	// 打散候选，避免所有模型同一秒一起探测；超出单轮上限时也能轮转。
	rand.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	if len(due) > cfg.ProbeMaxPerCycle {
		due = due[:cfg.ProbeMaxPerCycle]
	}

	sem := make(chan struct{}, cfg.ProbeMaxConcurrency)
	var modelLocks sync.Map // modelID -> *sync.Mutex
	var wg sync.WaitGroup
	for _, job := range due {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil
		}
		wg.Add(1)
		go func(job probeJob) {
			defer wg.Done()
			defer func() { <-sem }()

			muAny, _ := modelLocks.LoadOrStore(job.candidate.ModelID, &sync.Mutex{})
			mu := muAny.(*sync.Mutex)
			mu.Lock()
			defer mu.Unlock()

			r.probeOne(ctx, cfg, job)
		}(job)
	}
	wg.Wait()
	return nil
}

// effectiveInterval 按模型当前健康态决定探测间隔。
// cooldown 返回 false：临时冷却会自愈，探测只增加成本。
func effectiveInterval(cfg *config.Runtime, status string) (time.Duration, bool) {
	base := time.Duration(cfg.ProbeIntervalS) * time.Second
	switch status {
	case "active":
		return base * time.Duration(cfg.ProbeDegradedMultiplier), true
	case "cooldown":
		return 0, false
	default: // disabled / no_key / 未知：按基础间隔
		return base, true
	}
}

func (r *Runner) probeOne(ctx context.Context, cfg *config.Runtime, job probeJob) {
	c := job.candidate
	timeout := time.Duration(cfg.ProbeTimeoutS) * time.Second
	start := r.now()
	leaseUntil := start.Add(timeout + 30*time.Second).Unix()

	claimed, err := r.st.ClaimProbeLease(c.BanID, start.Unix(), leaseUntil)
	if err != nil {
		slog.Warn("claim probe lease failed", "err", err, "model_id", c.ModelID, "key_id", c.KeyID)
		return
	}
	if !claimed {
		return // 其他实例正在探，或行状态已变化
	}

	res := r.probe(ctx, c.ModelID, c.KeyID, timeout)
	if ctx.Err() != nil {
		_ = r.st.ReleaseProbeLease(c.BanID)
		return
	}

	if res.Ok {
		deleted, err := r.rec.UnbanModelKeyIfAuto(c.ModelID, c.KeyID)
		if err != nil {
			slog.Warn("auto unban failed", "err", err, "model_id", c.ModelID, "key_id", c.KeyID)
			_ = r.st.ReleaseProbeLease(c.BanID)
			return
		}
		if deleted {
			slog.Info("model-key auto recovered",
				"model", c.ModelName, "model_id", c.ModelID, "key_id", c.KeyID,
				"latency_ms", res.LatencyMs, "probe_fail_count", c.ProbeFailCount)
		} else {
			// 探测期间行被删除或被改成手动禁用：不重试，只清掉租约。
			_ = r.st.ReleaseProbeLease(c.BanID)
			slog.Info("probe succeeded but ban changed before unban, skipped",
				"model_id", c.ModelID, "key_id", c.KeyID)
		}
		return
	}

	delay := backoffDelay(cfg, job.interval, c.ProbeFailCount, r.jitter)
	finished := r.now()
	nextAt := finished.Add(delay).Unix()
	errMsg := formatProbeError(res)
	if err := r.st.UpdateProbeFailure(c.BanID, finished.Unix(), errMsg, nextAt); err != nil {
		slog.Warn("record probe failure failed", "err", err, "model_id", c.ModelID, "key_id", c.KeyID)
		return
	}

	// 400/404 通常是探测载荷与上游不匹配、或模型已下线；连续出现时升级为 Warn，
	// 否则单次失败用 Debug，避免 30 秒一轮的日志噪声。
	if (res.ErrCode == "400" || res.ErrCode == "404") && c.ProbeFailCount >= 2 {
		slog.Warn("probe repeatedly rejected; check model body_override or upstream model",
			"model", c.ModelName, "model_id", c.ModelID, "key_id", c.KeyID,
			"error_code", res.ErrCode, "probe_fail_count", c.ProbeFailCount+1,
			"next_probe_at", nextAt)
		return
	}
	slog.Debug("probe failed",
		"model", c.ModelName, "model_id", c.ModelID, "key_id", c.KeyID,
		"error_code", res.ErrCode, "probe_fail_count", c.ProbeFailCount+1,
		"next_probe_at", nextAt)
}

// backoffDelay = min(interval × 2^failCount, maxInterval) ± 10%。
func backoffDelay(cfg *config.Runtime, interval time.Duration, failCount int, jitter func(time.Duration) time.Duration) time.Duration {
	shift := failCount
	if shift > 6 {
		shift = 6
	}
	d := interval * time.Duration(1<<shift)
	maxD := time.Duration(cfg.ProbeMaxIntervalS) * time.Second
	if maxD > 0 && d > maxD {
		d = maxD
	}
	if jitter != nil {
		d = jitter(d)
	}
	if d < time.Second {
		d = time.Second
	}
	return d
}

func jitterDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	delta := int64(d) / 10
	if delta <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(2*delta+1)-delta)
}

func formatProbeError(res proxy.ProbeResult) string {
	code := strings.TrimSpace(res.ErrCode)
	if code == "" {
		code = "probe_failed"
	}
	msg := strings.TrimSpace(res.Message)
	if msg == "" {
		return truncate(code, maxProbeErrorLen)
	}
	return truncate(code+": "+msg, maxProbeErrorLen)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
