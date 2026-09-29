package notify

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
)

// 默认时间参数。字段可覆盖（测试用）。
const (
	defaultPollInterval = 30 * time.Second // 内部轮询步长
	defaultInitialDelay = 20 * time.Second // 启动后首次扫描的延迟，避开与启动建表/回填抢数据库
)

// Checker 周期扫描两件事：虚拟密钥用量跨档、模型健康跃迁；命中时记一条站内通知
// （配额类事件再尽力外发到启用渠道）。
//
// 档位与健康态都是派生值（store.AlertLevelOf / store.ModelHealth），不落库；落库的
// virtual_key.notified_level 与 model.notified_status 只记「已通知到什么程度」，用于
// 抑制重复通知。因此配置改动（提额、改阈值）不需要后台补偿——管理台读到的派生值立刻
// 就是对的，而重新武装由 UpdateVirtualKey/ResetVirtualKeyBudget 在写路径上完成。
// 档位取日窗口与月窗口里更高的那一档；过期窗口的已用金额在比较前清掉，
// 否则昨天用满的额度会让今天一直报超限。
//
// 去重态刻意存在被监控实体上而不是通知表里：通知行可由用户删除，靠通知表判断「是否已
// 通知过」会让删掉的通知下一轮复活。
type Checker struct {
	st  *store.Store
	rt  *config.RuntimeManager
	now func() time.Time

	// pollInterval 内部轮询步长；真实扫描间隔由 quota.check_interval_s 决定，每 tick
	// 用「是否到点」判断。不按配置重建 ticker，配置改动因此立即生效。
	pollInterval time.Duration
	initialDelay time.Duration
}

// New 构造扫描器。
func New(st *store.Store, rt *config.RuntimeManager) *Checker {
	return &Checker{
		st:           st,
		rt:           rt,
		now:          time.Now,
		pollInterval: defaultPollInterval,
		initialDelay: defaultInitialDelay,
	}
}

// Run 阻塞运行扫描循环，直到 ctx 取消。
//
// 两个扫描的节奏不同：模型健康每步（pollInterval）都扫，判定只是几张表的全量读，
// 把检测延迟压到 30s 以内；配额扫描按 quota.check_interval_s 到点才跑。
func (c *Checker) Run(ctx context.Context) {
	boot := time.NewTimer(c.initialDelay)
	defer boot.Stop()
	tick := time.NewTicker(c.pollInterval)
	defer tick.Stop()

	var lastRun time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-boot.C:
		case <-tick.C:
		}
		if err := c.CheckModelHealth(); err != nil {
			slog.Warn("model health scan failed", "err", err)
		}

		interval := time.Duration(c.rt.Snapshot().QuotaCheckIntervalS) * time.Second
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		if !lastRun.IsZero() && c.now().Sub(lastRun) < interval {
			continue
		}
		lastRun = c.now()
		if err := c.CheckOnce(ctx); err != nil {
			slog.Warn("quota alert scan failed", "err", err)
		}
	}
}

// CheckOnce 执行一轮配额扫描。
//
// 每个有额度的密钥：派生档位高于已通知档位则记一条站内通知、推进档位，并向启用渠道外发；
// 同档位且配置了重复间隔时按间隔重复提醒；派生档位更低则什么都不做（它本就实时正确）。
//
// 「宣告」的凭据是站内通知写入成功：通知写失败就不推进档位，下轮重试，因此关掉所有
// 外发渠道也不会漏掉事件。反过来，外发只是尽力而为——投递失败另记一条 delivery_failed，
// 不再阻止档位推进（否则同一档位会反复写站内通知，形成刷屏）。
func (c *Checker) CheckOnce(ctx context.Context) error {
	cfg := c.rt.Snapshot()
	if !cfg.QuotaAlertEnabled {
		return nil
	}

	vks, err := c.st.ListVirtualKeysWithBudget()
	if err != nil {
		return fmt.Errorf("list virtual keys with budget: %w", err)
	}
	if len(vks) == 0 {
		return nil
	}
	channels, err := c.st.ListEnabledNotifyChannels()
	if err != nil {
		return fmt.Errorf("list notify channels: %w", err)
	}

	now := c.now()
	nowUnix := now.Unix()
	repeat := time.Duration(cfg.QuotaRepeatIntervalH) * time.Hour

	for i := range vks {
		vk := &vks[i]
		// 扫描读到的是落库值，过期窗口还没被下一次请求清掉。先按当前日/月归零再派生，
		// 与入口预检同一口径；这里只改内存副本，落库清零留给 CheckVKBudget / 结算。
		vk.DailyUsedUSD = currentWindowUsed(vk.DailyUsedUSD, vk.DailyWindow, store.DayKey(now.Unix()))
		vk.MonthlyUsedUSD = currentWindowUsed(vk.MonthlyUsedUSD, vk.MonthlyWindow, store.MonthKey(now))
		warnPct := store.EffectiveWarnPct(vk, cfg.QuotaWarnPct)
		level := store.AlertLevelOf(vk, warnPct)
		if level == store.AlertLevelOK {
			continue
		}

		if level <= vk.NotifiedLevel {
			// 未升级：只有「同档位 + 配了重复间隔 + 距上次通知已超时」才重复提醒。
			if level != vk.NotifiedLevel || repeat <= 0 || vk.NotifiedAt <= 0 ||
				now.Sub(time.Unix(vk.NotifiedAt, 0)) < repeat {
				continue
			}
		}

		n := feedQuota(*vk, level, warnPct, now)
		if err := c.st.CreateNotification(&n); err != nil {
			slog.Warn("record quota notification failed, will retry next scan",
				"err", err, "vk_id", vk.ID, "vk_name", vk.Name, "level", level)
			continue
		}
		if ok, err := c.st.SetVKNotifiedLevelIf(
			vk.ID, vk.NotifiedLevel, vk.NotifiedAt, level, nowUnix); err != nil {
			slog.Warn("record vk notified level failed", "err", err, "vk_id", vk.ID)
		} else if !ok {
			// 读到的去重态在扫描期间被改过（多半是管理员提额/重置触发的重新武装）：
			// 不推进档位，以免用一份陈旧读数把刚归零的密钥重新压住。
			slog.Info("vk alerted level changed during scan, skip advancing dedup state",
				"vk_id", vk.ID, "vk_name", vk.Name, "level", level)
		}

		if len(channels) > 0 {
			window, used, budget := store.AlertWindow(vk, warnPct)
			msg := NewQuotaMessage(level, vk.Name, vk.ID, window, used, budget, warnPct, now)
			c.deliver(ctx, channels, msg, now)
		}
	}
	return nil
}

// currentWindowUsed 窗口键不是当前日/月时，已用金额按 0 计（尚未落库清零的过期窗口）。
func currentWindowUsed(used float64, window, current int64) float64 {
	if window != 0 && window != current {
		return 0
	}
	return used
}

// CheckModelHealth 派生每个模型的健康态，只在「全部密钥被禁用」及其真正恢复（active）
// 这两个跃迁上记站内通知。
//
// cooldown（30s→1m→3m 自愈阶梯）与 no_key（未绑定、或全部冷却中）刻意不发：前者会自愈，
// 后者与「全禁用」混在一起会刷屏。跃迁判定用 model.notified_status，与通知表无关——
// 用户删掉通知不会让它复活。
//
// 恢复只在 status=="active" 时宣告：从 disabled 走到 no_key/cooldown 只是换了一种不可用，
// 若一并算作恢复，会发出「模型已恢复……0 个密钥可用」这种自相矛盾的通知。
func (c *Checker) CheckModelHealth() error {
	if !c.rt.Snapshot().NotifyModelHealthEnabled {
		return nil
	}
	snap, err := c.st.LoadModelHealthAt(c.now().Unix())
	if err != nil {
		return fmt.Errorf("load model health: %w", err)
	}

	now := c.now()
	for i := range snap.Models {
		m := snap.Models[i]
		status, _, stats, _, _, lastError := snap.StatusOf(m.ID)
		switch {
		case status == "disabled" && m.NotifiedStatus != "disabled":
			c.announceModel(snap, m, status, stats, lastError, "disabled", now)
		case status == "active" && m.NotifiedStatus == "disabled":
			c.announceModel(snap, m, status, stats, lastError, "", now)
		}
	}
	return nil
}

// announceModel 记一条模型健康通知，成功后才写入去重态（写失败下轮重试，不漏报）。
func (c *Checker) announceModel(snap *store.ModelHealthSnapshot, m store.Model, status string, stats store.ModelKeyStats, lastError, nextStatus string, now time.Time) {
	n := feedModelHealth(snap, m, status, stats, lastError, now)
	if err := c.st.CreateNotification(&n); err != nil {
		slog.Warn("record model notification failed, will retry next scan", "err", err, "model_id", m.ID)
		return
	}
	if err := c.st.SetModelNotifiedStatus(m.ID, nextStatus); err != nil {
		slog.Warn("record model notified status failed", "err", err, "model_id", m.ID)
	}
}

// deliver 向全部启用渠道外发；结果写回渠道行，失败的另记一条站内通知。
//
// 因停机/取消而中断的投递不算失败：ctx 已结束说明是进程在收摊，此时把在途请求记成
// error 会给每次正常重启都留下一批假的 quota.delivery_failed 通知，渠道的最近一次
// 投递结果也被无端涂成失败。
func (c *Checker) deliver(ctx context.Context, channels []store.NotifyChannel, msg Message, now time.Time) {
	nowUnix := now.Unix()
	for _, ch := range channels {
		res := Send(ctx, ChannelFromStore(ch), msg)
		if ctx.Err() != nil {
			slog.Info("quota alert delivery interrupted by shutdown, not recorded as failure",
				"channel_id", ch.ID, "channel", ch.Name, "err", ctx.Err())
			return
		}
		status, errMsg := "ok", ""
		if !res.OK {
			status, errMsg = "error", res.Error
			slog.Warn("quota alert delivery failed",
				"channel_id", ch.ID, "channel", ch.Name, "err", res.Error)
		}
		if err := c.st.TouchNotifyChannelResult(ch.ID, status, errMsg, nowUnix); err != nil {
			slog.Warn("record channel result failed", "err", err, "channel_id", ch.ID)
		}
		if !res.OK {
			n := feedDeliveryFailure(ch, res.Error, now)
			if err := c.st.CreateNotification(&n); err != nil {
				slog.Warn("record delivery failure notification failed", "err", err, "channel_id", ch.ID)
			}
		}
	}
}
