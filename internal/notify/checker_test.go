package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
)

// harness 组装「临时库 + 运行配置 + 可观测的假渠道」。
type harness struct {
	t  *testing.T
	st *store.Store
	rt *config.RuntimeManager
	ck *Checker
	// now 是注入的当前时间，测试里随意推进以验证重复提醒节流。
	now time.Time

	srv *httptest.Server

	mu        sync.Mutex
	bodies    []string
	failWith  int
	channelID int64
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	f, err := os.CreateTemp("", "omnigate-notify-*.db")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	st, err := store.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		_ = os.Remove(f.Name())
	})

	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatal(err)
	}

	h := &harness{t: t, st: st, rt: rt, now: time.Unix(1700000000, 0)}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.failWith != 0 {
			w.WriteHeader(h.failWith)
			_, _ = w.Write([]byte("upstream down"))
			return
		}
		h.bodies = append(h.bodies, string(body))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.srv.Close)

	ch := &store.NotifyChannel{Name: "test", Type: TypeWebhook, URL: h.srv.URL, Enabled: true}
	if err := st.CreateNotifyChannel(ch); err != nil {
		t.Fatal(err)
	}
	h.channelID = ch.ID

	h.ck = New(st, rt)
	h.ck.now = func() time.Time { return h.now }
	return h
}

// setSetting 写入一项运行层配置并热生效。
func (h *harness) setSetting(key string, value any) {
	h.t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.rt.Update(map[string]json.RawMessage{key: raw}); err != nil {
		h.t.Fatalf("update %s: %v", key, err)
	}
}

// seedVK 建一个带日限额的虚拟密钥并直接写入当日用量（绕过结算路径）。
// 窗口键写成今天，否则扫描会把用量当成过期窗口清掉。
func (h *harness) seedVK(name string, used, budget float64, warnPct int) *store.VirtualKey {
	h.t.Helper()
	vk := &store.VirtualKey{
		Name: name, Status: "active", DailyBudgetUSD: budget, WarnThresholdPct: warnPct,
		DailyWindow: store.DayKey(h.now.Unix()),
	}
	if err := h.st.CreateVirtualKey(vk); err != nil {
		h.t.Fatal(err)
	}
	h.setUsed(vk, used)
	return vk
}

func (h *harness) setUsed(vk *store.VirtualKey, used float64) {
	h.t.Helper()
	// 直接写用量列：UpdateVirtualKey 会因配额/阈值未变而不动告警档位，
	// 正好模拟「结算只累加用量」的真实语义。
	if err := h.st.DB.Model(&store.VirtualKey{}).Where("id = ?", vk.ID).Update("daily_used_usd", used).Error; err != nil {
		h.t.Fatal(err)
	}
	vk.DailyUsedUSD = used
}

func (h *harness) raiseBudget(vk *store.VirtualKey, budget float64) {
	h.t.Helper()
	vk.DailyBudgetUSD = budget
	if err := h.st.UpdateVirtualKey(vk); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) hits() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.bodies)
}

func (h *harness) lastBody() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.bodies) == 0 {
		return ""
	}
	return h.bodies[len(h.bodies)-1]
}

func (h *harness) setFail(status int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failWith = status
}

func (h *harness) notifiedLevel(id int64) int {
	h.t.Helper()
	vk, err := h.st.GetVirtualKey(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return vk.NotifiedLevel
}

func (h *harness) check() {
	h.t.Helper()
	if err := h.ck.CheckOnce(context.Background()); err != nil {
		h.t.Fatalf("CheckOnce: %v", err)
	}
}

// checkHealth 跑一轮模型健康扫描。
func (h *harness) checkHealth() {
	h.t.Helper()
	if err := h.ck.CheckModelHealth(); err != nil {
		h.t.Fatalf("CheckModelHealth: %v", err)
	}
}

// notifications 按 id 倒序读取全部通知。
func (h *harness) notifications() []store.Notification {
	h.t.Helper()
	rows, _, err := h.st.ListNotifications(store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin, false, 200, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	out := make([]store.Notification, len(rows))
	for i := range rows {
		out[i] = rows[i].Notification
	}
	return out
}

// ofType 过滤出指定类型的通知。
func (h *harness) ofType(typ string) []store.Notification {
	var out []store.Notification
	for _, n := range h.notifications() {
		if n.Type == typ {
			out = append(out, n)
		}
	}
	return out
}

func (h *harness) unreadCount() int64 {
	h.t.Helper()
	n, err := h.st.CountUnreadNotifications(store.NotificationScope{Admin: true}, store.NotifyAudienceAdmin)
	if err != nil {
		h.t.Fatal(err)
	}
	return n
}

// seedModel 建「提供商 + 模型 + N 个绑定密钥」，密钥默认可用（无禁用行）。
func (h *harness) seedModel(name string, keyNames ...string) (*store.Model, []store.ApiKey) {
	h.t.Helper()
	p := &store.Provider{Name: "prov-" + name, BaseURL: "https://upstream.invalid"}
	if err := h.st.DB.Create(p).Error; err != nil {
		h.t.Fatal(err)
	}
	m := &store.Model{ProviderID: p.ID, Name: name, Type: "chat", Protocol: "completions"}
	if err := h.st.DB.Create(m).Error; err != nil {
		h.t.Fatal(err)
	}
	var keys []store.ApiKey
	for _, kn := range keyNames {
		k := &store.ApiKey{ProviderID: p.ID, Name: kn, KeyValue: "sk-" + kn}
		if err := h.st.DB.Create(k).Error; err != nil {
			h.t.Fatal(err)
		}
		if err := h.st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: k.ID, Weight: 1}).Error; err != nil {
			h.t.Fatal(err)
		}
		keys = append(keys, *k)
	}
	return m, keys
}

// banKey 写一条组合禁用行（模拟熔断器把该 模型×密钥 打成临时/永久禁用）。
func (h *harness) banKey(modelID, keyID int64, status string, bannedUntil int64, failCount int, lastErr string) {
	h.t.Helper()
	ban := &store.ModelKeyBan{
		ModelID: modelID, KeyID: keyID, Status: status,
		BannedUntil: bannedUntil, FailCount: failCount, LastError: lastErr,
		BanReason: "test",
	}
	if err := h.st.DB.Create(ban).Error; err != nil {
		h.t.Fatal(err)
	}
}

// unbanKey 删除组合禁用行（模拟密钥恢复/管理员解禁）。
func (h *harness) unbanKey(modelID, keyID int64) {
	h.t.Helper()
	if err := h.st.DB.Where("model_id = ? AND key_id = ?", modelID, keyID).
		Delete(&store.ModelKeyBan{}).Error; err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) modelNotifiedStatus(id int64) string {
	h.t.Helper()
	var m store.Model
	if err := h.st.DB.First(&m, id).Error; err != nil {
		h.t.Fatal(err)
	}
	return m.NotifiedStatus
}

func TestCheckOnceEscalatesThenDeduplicates(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 8.5, 10, 0) // 85%，越过默认 80% 阈值

	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("首次跨阈值应投递 1 次，实际 %d", got)
	}
	if !strings.Contains(h.lastBody(), "配额预警") || !strings.Contains(h.lastBody(), "team-a") {
		t.Errorf("报文体不对: %s", h.lastBody())
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("notified_level = %d, want %d", got, store.AlertLevelWarn)
	}

	// 同档位重复扫描不得重发
	h.check()
	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("同档位不应重发，累计 %d 次", got)
	}

	// 用满额度 → 升级到超限档，应再发一次
	h.setUsed(vk, 10)
	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("升级到超限应再发 1 次，累计 %d", got)
	}
	if !strings.Contains(h.lastBody(), "配额超限") {
		t.Errorf("超限文案不对: %s", h.lastBody())
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelExceeded {
		t.Fatalf("notified_level = %d, want %d", got, store.AlertLevelExceeded)
	}

	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("超限档不应重复发，累计 %d", got)
	}
}

func TestCheckOnceStaysSilentBelowThreshold(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("quiet", 5, 10, 0) // 50%

	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("未越阈值不应投递，实际 %d", got)
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelOK {
		t.Fatalf("notified_level = %d, want 0", got)
	}
}

func TestCheckOnceIgnoresUnlimitedKeys(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("unlimited", 999, 0, 0)

	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("无额度密钥不应告警，实际 %d", got)
	}
	if got := h.notifiedLevel(vk.ID); got != 0 {
		t.Fatalf("notified_level = %d, want 0", got)
	}
}

func TestCheckOnceGlobalSwitchOff(t *testing.T) {
	h := newHarness(t)
	h.seedVK("team-a", 9, 10, 0)
	h.setSetting("quota.alert_enabled", false)

	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("总开关关闭时不应投递，实际 %d", got)
	}
}

// TestCheckOncePerKeyThresholdOverride 验证每密钥阈值覆盖全局阈值。
func TestCheckOncePerKeyThresholdOverride(t *testing.T) {
	tests := []struct {
		name      string
		warnPct   int
		used      float64
		wantHits  int
		wantLevel int
	}{
		{"覆盖为 50% 时 55% 越线", 50, 5.5, 1, store.AlertLevelWarn},
		{"覆盖为 95% 时 85% 未越线", 95, 8.5, 0, store.AlertLevelOK},
		{"继承全局 80% 时 85% 越线", 0, 8.5, 1, store.AlertLevelWarn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			vk := h.seedVK("k", tt.used, 10, tt.warnPct)

			h.check()
			if got := h.hits(); got != tt.wantHits {
				t.Fatalf("hits = %d, want %d", got, tt.wantHits)
			}
			if got := h.notifiedLevel(vk.ID); got != tt.wantLevel {
				t.Fatalf("notified_level = %d, want %d", got, tt.wantLevel)
			}
		})
	}
}

// TestCheckOnceNoChannelStillRecordsInApp 行为变化后的契约：没有启用渠道时，配额事件仍然
// 记进站内通知并推进档位——否则用户根本看不到配额事件，等于事件被静默丢弃。
func TestCheckOnceNoChannelStillRecordsInApp(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 9, 10, 0)

	if err := h.st.DB.Model(&store.NotifyChannel{}).Where("id = ?", h.channelID).
		Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("无启用渠道时不应外发，实际 %d", got)
	}
	rows := h.ofType(store.NotifyTypeQuotaWarn)
	if len(rows) != 1 {
		t.Fatalf("无渠道时仍应记 1 条站内通知，实际 %d", len(rows))
	}
	if rows[0].Level != store.NotifyLevelWarning || !strings.Contains(rows[0].Title, "team-a") {
		t.Errorf("通知内容不对: %+v", rows[0])
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("站内通知写入即应推进档位，got %d", got)
	}
	if got := h.unreadCount(); got != 1 {
		t.Fatalf("未读数 = %d, want 1", got)
	}

	// 再次扫描：档位已推进，不得重复记
	h.check()
	if rows := h.ofType(store.NotifyTypeQuotaWarn); len(rows) != 1 {
		t.Fatalf("同档位不应重复记，累计 %d", len(rows))
	}
}

// TestCheckOnceAllChannelsFailStillRecordsAndFlagsFailure 行为变化后的契约：渠道全失败
// 不再阻止档位推进（否则同一档位会反复写站内通知），但失败必须另记一条 delivery_failed，
// 并写在渠道行的 last_status 上——投递是旁路的，静默失败只能靠这两处暴露。
func TestCheckOnceAllChannelsFailStillRecordsAndFlagsFailure(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 9, 10, 0)
	h.setFail(http.StatusInternalServerError)

	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("上游 500 不应计入成功投递，实际 %d", got)
	}
	if rows := h.ofType(store.NotifyTypeQuotaWarn); len(rows) != 1 {
		t.Fatalf("配额通知仍应记录，实际 %d", len(rows))
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("档位应推进（避免同档位刷屏），got %d", got)
	}
	fails := h.ofType(store.NotifyTypeQuotaDeliveryFailed)
	if len(fails) != 1 {
		t.Fatalf("投递失败应记 1 条通知，实际 %d", len(fails))
	}
	if !strings.Contains(fails[0].Title, "test") || fails[0].Subject != "channel:1" {
		t.Errorf("失败通知内容不对: %+v", fails[0])
	}
	// 失败要记在渠道行上，管理台才能看出告警没发出去
	ch, err := h.st.GetNotifyChannel(h.channelID)
	if err != nil {
		t.Fatal(err)
	}
	if ch.LastStatus != "error" || ch.LastError == "" {
		t.Fatalf("渠道失败结果未记录: %+v", ch)
	}

	// 渠道恢复后：下一档位升级会重新外发，且成功后清掉错误
	h.setFail(0)
	h.setUsed(vk, 10) // 升级到超限档
	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("渠道恢复后升级档位应外发，实际 %d", got)
	}
	ch, _ = h.st.GetNotifyChannel(h.channelID)
	if ch.LastStatus != "ok" || ch.LastError != "" {
		t.Fatalf("成功后应清掉错误: %+v", ch)
	}
	if rows := h.ofType(store.NotifyTypeQuotaExceeded); len(rows) != 1 {
		t.Fatalf("超限档应记 1 条站内通知，实际 %d", len(rows))
	}
}

// TestCheckOnceDowngradeIsSilentAndUnwritten 派生档位下降时既不通知也不写库：
// 显示档位由用量实时推导，写库只会引入不一致。
func TestCheckOnceDowngradeIsSilentAndUnwritten(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 8.5, 10, 0) // 派生档位 1
	if err := h.st.SetVKNotifiedLevel(vk.ID, store.AlertLevelExceeded, 1700000000); err != nil {
		t.Fatal(err)
	}

	h.check()
	if got := h.hits(); got != 0 {
		t.Fatalf("派生档位低于已通知档位时不应通知，实际 %d", got)
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelExceeded {
		t.Fatalf("派生档位下降不得改写已通知档位，got %d", got)
	}
}

// TestRearmAfterBudgetRaiseIsNotSilenced 回答「预警后用户提额，再爬过阈值还会不会通知」：
// 提额重新武装档位 → 回落期间静默 → 再次越线照常通知。
func TestRearmAfterBudgetRaiseIsNotSilenced(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 10, 10, 0) // 已用满

	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("超限应通知一次，实际 %d", got)
	}

	// 提额 10 → 20：档位重新武装，派生比例降到 50%
	h.raiseBudget(vk, 20)
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelOK {
		t.Fatalf("提额后应重新武装，got %d", got)
	}
	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("提额后回落到阈值以下不应补发，累计 %d", got)
	}

	// 用量爬到 17/20 = 85%，应重新预警
	h.setUsed(vk, 17)
	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("再次越阈值应通知，累计 %d", got)
	}
	if !strings.Contains(h.lastBody(), "配额预警") {
		t.Errorf("应为预警文案: %s", h.lastBody())
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("notified_level = %d, want %d", got, store.AlertLevelWarn)
	}

	// 再到 20/20 应升级为超限通知
	h.setUsed(vk, 20)
	h.check()
	if got := h.hits(); got != 3 {
		t.Fatalf("再次超限应通知，累计 %d", got)
	}
	if !strings.Contains(h.lastBody(), "配额超限") {
		t.Errorf("应为超限文案: %s", h.lastBody())
	}
}

// TestRearmAfterBudgetReset 重置预算同样重新武装。
func TestRearmAfterBudgetReset(t *testing.T) {
	h := newHarness(t)
	vk := h.seedVK("team-a", 10, 10, 0)

	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("hits = %d, want 1", got)
	}

	if err := h.st.ResetVirtualKeyBudget(vk.ID); err != nil {
		t.Fatal(err)
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelOK {
		t.Fatalf("重置预算后应重新武装，got %d", got)
	}

	h.setUsed(vk, 9)
	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("重置后再越线应通知，累计 %d", got)
	}
}

func TestCheckOnceRepeatReminder(t *testing.T) {
	h := newHarness(t)
	h.setSetting("quota.repeat_interval_h", 1)
	vk := h.seedVK("team-a", 9, 10, 0)

	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("首次应通知，实际 %d", got)
	}

	h.now = h.now.Add(30 * time.Minute)
	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("未到重复间隔不应重发，累计 %d", got)
	}

	h.now = h.now.Add(31 * time.Minute) // 累计 61 分钟
	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("超过重复间隔应重发提醒，累计 %d", got)
	}
	if got := h.notifiedLevel(vk.ID); got != store.AlertLevelWarn {
		t.Fatalf("重发不应改变档位，got %d", got)
	}
}

// TestCheckOnceRepeatDisabledByDefault 默认 repeat=0 表示只在跨级时通知一次。
func TestCheckOnceRepeatDisabledByDefault(t *testing.T) {
	h := newHarness(t)
	h.seedVK("team-a", 9, 10, 0)

	h.check()
	h.now = h.now.Add(100 * time.Hour)
	h.check()
	if got := h.hits(); got != 1 {
		t.Fatalf("repeat=0 时不应重发，累计 %d", got)
	}
}

// TestCheckOnceMultipleKeys 一轮扫描里多个越线密钥各自通知一次。
func TestCheckOnceMultipleKeys(t *testing.T) {
	h := newHarness(t)
	h.seedVK("a", 9, 10, 0)
	h.seedVK("b", 10, 10, 0)
	h.seedVK("c", 1, 10, 0) // 不越线

	h.check()
	if got := h.hits(); got != 2 {
		t.Fatalf("hits = %d, want 2 (a 与 b)", got)
	}
}

func TestRunScansOnBootThenHonoursInterval(t *testing.T) {
	h := newHarness(t)
	h.seedVK("team-a", 9, 10, 0)

	// 把内部步长压到很小、启动延迟归零，让首轮立即执行；
	// quota.check_interval_s 最小 30，因此后续 tick 都应被「未到点」挡掉。
	h.ck.initialDelay = 0
	h.ck.pollInterval = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.ck.Run(ctx)
		close(done)
	}()

	deadline := time.After(2 * time.Second)
	for h.hits() == 0 {
		select {
		case <-deadline:
			cancel()
			t.Fatalf("Run 未执行首轮扫描")
		case <-time.After(2 * time.Millisecond):
		}
	}

	time.Sleep(60 * time.Millisecond) // 留出若干个 tick
	if got := h.hits(); got != 1 {
		cancel()
		t.Fatalf("扫描间隔未生效，hits = %d, want 1", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未随 ctx 取消退出")
	}
}

// TestDeliveryCancelledByCtxNotRecordedAsFailure 停机时被 ctx 中断的在途投递不算失败。
// 记成 delivery_failed 会让每次正常重启都留下一批假告警，渠道行的最近结果也被涂成 error。
func TestDeliveryCancelledByCtxNotRecordedAsFailure(t *testing.T) {
	f, err := os.CreateTemp("", "omnigate-notify-cancel-*.db")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	st, err := store.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		_ = os.Remove(f.Name())
	})
	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 必须先把 body 读完：服务端只在 body 消费完后才启动后台读来探测客户端断开，
		// 否则 r.Context() 永远不取消，httptest.Server.Close 会挂死。
		_, _ = io.ReadAll(r.Body)
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-r.Context().Done(): // 客户端取消：不发响应，让 Do 以 context canceled 收场
		case <-time.After(3 * time.Second): // 兜底，避免任何情况下挂死 cleanup
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)

	ch := &store.NotifyChannel{Name: "slow", Type: TypeWebhook, URL: srv.URL, Enabled: true}
	if err := st.CreateNotifyChannel(ch); err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1700000000, 0)
	vk := &store.VirtualKey{Name: "vk", Status: "active", DailyBudgetUSD: 10, DailyUsedUSD: 9.5, DailyWindow: store.DayKey(fixed.Unix())}
	if err := st.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}

	ck := New(st, rt)
	ck.now = func() time.Time { return fixed }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ck.CheckOnce(ctx) }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("投递未发起")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("CheckOnce 未随 ctx 取消返回")
	}

	var rows []store.Notification
	if err := st.DB.Where("type = ?", store.NotifyTypeQuotaDeliveryFailed).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("取消不该记投递失败，实际 %d 条: %+v", len(rows), rows[0])
	}

	var row store.NotifyChannel
	if err := st.DB.First(&row, ch.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.LastStatus == "error" {
		t.Error("渠道最近结果不该被涂成 error")
	}
}
