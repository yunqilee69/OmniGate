package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// nowUnix 与 harness 注入的时间一致（model_key_ban 的冷却判断围绕它）。
const harnessNowUnix = 1700000000

// TestCheckModelHealthAnnouncesDisabledThenRecovers 模型「全部密钥被禁用」是一件需要
// 人介入的事（路由再也选不中它），恢复也要说一声，否则通知中心只有坏消息。
func TestCheckModelHealthAnnouncesDisabledThenRecovers(t *testing.T) {
	h := newHarness(t)
	m, keys := h.seedModel("glm-4.6", "k1", "k2")

	// 只禁一个：模型整体仍可用（另一个密钥顶得住），不该打扰用户
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 0 {
		t.Fatalf("部分密钥禁用不应报「模型不可用」，实际 %d 条", len(rows))
	}
	if got := h.modelNotifiedStatus(m.ID); got != "" {
		t.Fatalf("未通知时不得写去重态，got %q", got)
	}

	// 两个都禁：模型不可用
	h.banKey(m.ID, keys[1].ID, "perm_banned", 0, 5, "403")
	h.checkHealth()
	rows := h.ofType(store.NotifyTypeModelDisabled)
	if len(rows) != 1 {
		t.Fatalf("全禁用应报 1 条，实际 %d", len(rows))
	}
	n := rows[0]
	if n.Level != store.NotifyLevelError {
		t.Errorf("级别 = %q, want error", n.Level)
	}
	if !strings.Contains(n.Title, "glm-4.6") || n.Subject != "model:1" {
		t.Errorf("标题/主体不对: %+v", n)
	}
	if !strings.Contains(n.Body, "prov-glm-4.6") || !strings.Contains(n.Body, "403") {
		t.Errorf("正文应含提供商与最近错误: %s", n.Body)
	}
	if got := h.modelNotifiedStatus(m.ID); got != "disabled" {
		t.Fatalf("notified_status = %q, want disabled", got)
	}

	// 状态未变：反复扫描不得重复记
	h.checkHealth()
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 1 {
		t.Fatalf("状态未变不应重复记，累计 %d", len(rows))
	}

	// 解禁一个 → 恢复可用
	h.unbanKey(m.ID, keys[0].ID)
	h.checkHealth()
	rec := h.ofType(store.NotifyTypeModelRecovered)
	if len(rec) != 1 {
		t.Fatalf("恢复应报 1 条，实际 %d", len(rec))
	}
	if rec[0].Level != store.NotifyLevelInfo {
		t.Errorf("恢复级别 = %q, want info", rec[0].Level)
	}
	if got := h.modelNotifiedStatus(m.ID); got != "" {
		t.Fatalf("恢复后应清空去重态，got %q", got)
	}

	// 再全禁用 → 应重新报（去重态已清空）
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 2 {
		t.Fatalf("再次全禁用应重新报，累计 %d", len(rows))
	}
}

// TestCheckModelHealthIgnoresTransientStates 只对「全禁用」及其恢复发通知：
// cooldown（30s→1m→3m 自愈阶梯）与 no_key（未绑定 / 全部冷却中）都会自愈或本就无需
// 处理，报了只会刷屏。
func TestCheckModelHealthIgnoresTransientStates(t *testing.T) {
	tests := []struct {
		name string
		// setup 在模型与密钥就绪后布置禁用状态
		setup func(h *harness, m *store.Model, keys []store.ApiKey)
	}{
		{"全部冷却中", func(h *harness, m *store.Model, keys []store.ApiKey) {
			for _, k := range keys {
				h.banKey(m.ID, k.ID, "temp_banned", harnessNowUnix+60, 1, "timeout")
			}
		}},
		{"临时禁用已到期（半开可用）", func(h *harness, m *store.Model, keys []store.ApiKey) {
			for _, k := range keys {
				h.banKey(m.ID, k.ID, "temp_banned", harnessNowUnix-1, 2, "timeout")
			}
		}},
		{"一冷却一可用", func(h *harness, m *store.Model, keys []store.ApiKey) {
			h.banKey(m.ID, keys[0].ID, "temp_banned", harnessNowUnix+60, 1, "timeout")
		}},
		{"全部密钥已删除", func(h *harness, m *store.Model, keys []store.ApiKey) {
			if err := h.st.DB.Where("model_id = ?", m.ID).Delete(&store.ModelKey{}).Error; err != nil {
				h.t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			m, keys := h.seedModel("m", "k1", "k2")
			tt.setup(h, m, keys)

			h.checkHealth()
			for _, typ := range []string{store.NotifyTypeModelDisabled, store.NotifyTypeModelRecovered} {
				if rows := h.ofType(typ); len(rows) != 0 {
					t.Fatalf("瞬时态不应通知，%s 记了 %d 条: %+v", typ, len(rows), rows[0])
				}
			}
			if got := h.modelNotifiedStatus(m.ID); got != "" {
				t.Fatalf("不应写去重态，got %q", got)
			}
		})
	}
}

// TestCheckModelHealthRecoveryRequiresActive 从 disabled 转到 cooldown/no_key 只是换了一种
// 不可用，不能宣告「已恢复」——否则会发出「模型已恢复……0 个密钥可用」这种自相矛盾的通知。
func TestCheckModelHealthRecoveryRequiresActive(t *testing.T) {
	h := newHarness(t)
	m, keys := h.seedModel("m", "k1", "k2")
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")
	h.banKey(m.ID, keys[1].ID, "perm_banned", 0, 3, "401")
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 1 {
		t.Fatalf("全禁用应报 1 条，实际 %d", len(rows))
	}
	if got := h.modelNotifiedStatus(m.ID); got != "disabled" {
		t.Fatalf("notified_status = %q, want disabled", got)
	}

	// 换成「全部冷却中」：模型仍不可用，不该宣告恢复。扫描器用的是注入时钟
	// （LoadModelHealthAt），所以冷却截止要相对 harness 的假时间取未来，才落在冷却期内。
	future := int64(harnessNowUnix) + 3600
	h.unbanKey(m.ID, keys[0].ID)
	h.unbanKey(m.ID, keys[1].ID)
	h.banKey(m.ID, keys[0].ID, "temp_banned", future, 1, "timeout")
	h.banKey(m.ID, keys[1].ID, "temp_banned", future, 1, "timeout")
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelRecovered); len(rows) != 0 {
		t.Fatalf("cooldown 不是恢复，不该通知，实际 %d 条: %+v", len(rows), rows[0])
	}
	if got := h.modelNotifiedStatus(m.ID); got != "disabled" {
		t.Fatalf("去重态应保持 disabled 以便真正恢复时再报，got %q", got)
	}

	// 真正恢复（有可用密钥）才宣告，并清空去重态。
	h.unbanKey(m.ID, keys[0].ID)
	h.unbanKey(m.ID, keys[1].ID)
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelRecovered); len(rows) != 1 {
		t.Fatalf("active 应报 1 条恢复，实际 %d", len(rows))
	}
	if got := h.modelNotifiedStatus(m.ID); got != "" {
		t.Fatalf("恢复后应清空去重态，got %q", got)
	}
}

// TestCheckModelHealthSwitchOff 关掉开关后不再产生模型类通知，且不写去重态
// （重新打开时会补记当前异常，而不是静默漏掉）。
func TestCheckModelHealthSwitchOff(t *testing.T) {
	h := newHarness(t)
	m, keys := h.seedModel("m", "k1")
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")
	h.setSetting("notify.model_health_enabled", false)

	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 0 {
		t.Fatalf("开关关闭时不应记，实际 %d", len(rows))
	}
	if got := h.modelNotifiedStatus(m.ID); got != "" {
		t.Fatalf("关掉时不应写去重态，got %q", got)
	}

	// 打开后应补记当前异常
	h.setSetting("notify.model_health_enabled", true)
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 1 {
		t.Fatalf("重新打开应补记 1 条，实际 %d", len(rows))
	}
}

// TestModelHealthSwitchDoesNotAffectQuota 两个开关互不影响。
func TestModelHealthSwitchDoesNotAffectQuota(t *testing.T) {
	h := newHarness(t)
	h.seedVK("team-a", 9, 10, 0)
	h.setSetting("notify.model_health_enabled", false)

	h.check()
	if rows := h.ofType(store.NotifyTypeQuotaWarn); len(rows) != 1 {
		t.Fatalf("配额通知不受模型健康开关影响，实际 %d", len(rows))
	}
}

// TestQuotaSwitchOffSuppressesInAppToo quota.alert_enabled 关掉后配额类事件连站内
// 也不记：不给用户留「关了还在记」的意外。
func TestQuotaSwitchOffSuppressesInAppToo(t *testing.T) {
	h := newHarness(t)
	h.seedVK("team-a", 9, 10, 0)
	h.setSetting("quota.alert_enabled", false)

	h.check()
	if rows := h.notifications(); len(rows) != 0 {
		t.Fatalf("总开关关闭时不应记站内通知，实际 %d 条: %+v", len(rows), rows)
	}
	if got := h.unreadCount(); got != 0 {
		t.Fatalf("未读数 = %d, want 0", got)
	}
}

// TestDeletedNotificationIsNotResurrected 锁住架构决定：告警去重态存在被监控实体上，
// 不在通知表里。否则用户删掉一条通知，下一轮扫描就会把它重新创建出来 —— 删不干净。
func TestDeletedNotificationIsNotResurrected(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 9, 10, 0)

	h.check()
	rows := h.ofType(store.NotifyTypeQuotaWarn)
	if len(rows) != 1 {
		t.Fatalf("应记 1 条，实际 %d", len(rows))
	}

	if n, err := h.st.DeleteNotification(rows[0].ID); err != nil || n != 1 {
		t.Fatalf("删除失败: n=%d err=%v", n, err)
	}
	if got := h.unreadCount(); got != 0 {
		t.Fatalf("删除后未读数应为 0，got %d", got)
	}

	// 关键断言：再扫两轮不得复活，且档位仍未被重置
	h.check()
	h.check()
	if rows := h.ofType(store.NotifyTypeQuotaWarn); len(rows) != 0 {
		t.Fatalf("已删除的通知被复活了，%d 条: %+v", len(rows), rows[0])
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("notified_level 不应被删除动作重置，got %d", got)
	}
}

// TestDeletedModelNotificationIsNotResurrected 同上，模型类事件。
func TestDeletedModelNotificationIsNotResurrected(t *testing.T) {
	h := newHarness(t)
	m, keys := h.seedModel("m", "k1")
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")

	h.checkHealth()
	rows := h.ofType(store.NotifyTypeModelDisabled)
	if len(rows) != 1 {
		t.Fatalf("应记 1 条，实际 %d", len(rows))
	}
	if n, err := h.st.DeleteNotification(rows[0].ID); err != nil || n != 1 {
		t.Fatalf("删除失败: n=%d err=%v", n, err)
	}

	h.checkHealth()
	h.checkHealth()
	if rows := h.ofType(store.NotifyTypeModelDisabled); len(rows) != 0 {
		t.Fatalf("已删除的通知被复活了，%d 条", len(rows))
	}
	if got := h.modelNotifiedStatus(m.ID); got != "disabled" {
		t.Fatalf("去重态不应被删除动作影响，got %q", got)
	}
}

// TestQuotaNotificationNotAdvancedWhenWriteFails 站内通知写失败时不推进档位，
// 下轮重试，事件不会静默丢失。用只读库模拟写失败。
func TestQuotaNotificationNotAdvancedWhenWriteFails(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 9, 10, 0)

	// 删掉 notification 表让插入必然失败
	if err := h.st.DB.Exec("DROP TABLE notification").Error; err != nil {
		t.Fatal(err)
	}
	h.check()
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelOK {
		t.Fatalf("通知写失败时不得推进档位，got %d", got)
	}

	// 建回表后同一档位应能补记并推进
	if err := h.st.DB.AutoMigrate(&store.Notification{}); err != nil {
		t.Fatal(err)
	}
	h.check()
	if rows := h.ofType(store.NotifyTypeQuotaWarn); len(rows) != 1 {
		t.Fatalf("恢复后应补记 1 条，实际 %d", len(rows))
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("恢复后应推进档位，got %d", got)
	}
}

// TestFeedQuotaContent 锁定站内通知的文案要素（前端按标题/正文展示，不解析结构字段）。
func TestFeedQuotaContent(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("团队A", 8.23, 10, 0)

	h.check()
	n := h.ofType(store.NotifyTypeQuotaWarn)[0]
	if !strings.Contains(n.Title, "配额预警") || !strings.Contains(n.Title, "82.3%") {
		t.Errorf("预警标题不对: %s", n.Title)
	}
	if !strings.Contains(n.Body, "8.23 / 10 USD") || !strings.Contains(n.Body, "80%") {
		t.Errorf("预警正文不对: %s", n.Body)
	}
	if n.Subject != "vk:1" || n.Level != store.NotifyLevelWarning {
		t.Errorf("预警主体/级别不对: %+v", n)
	}

	h.setUsed(vk, 10)
	h.check()
	n = h.ofType(store.NotifyTypeQuotaExceeded)[0]
	if !strings.Contains(n.Title, "配额超限") || !strings.Contains(n.Body, "402") {
		t.Errorf("超限文案不对: %+v", n)
	}
	if n.Level != store.NotifyLevelError {
		t.Errorf("超限级别 = %q, want error", n.Level)
	}
}

// TestCheckModelHealthRunsInRunLoop Run 循环里模型健康与配额扫描各司其职。
func TestCheckModelHealthRunsInRunLoop(t *testing.T) {
	h := newHarness(t)
	m, keys := h.seedModel("m", "k1")
	h.banKey(m.ID, keys[0].ID, "perm_banned", 0, 3, "401")
	h.ck.initialDelay = 0
	h.ck.pollInterval = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.ck.Run(ctx)
		close(done)
	}()

	deadline := time.After(2 * time.Second)
	for {
		if len(h.ofType(store.NotifyTypeModelDisabled)) > 0 {
			break
		}
		select {
		case <-deadline:
			cancel()
			t.Fatal("Run 未执行模型健康扫描")
		case <-time.After(2 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未随 ctx 取消退出")
	}
}
