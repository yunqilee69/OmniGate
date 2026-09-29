package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/cloudomni/omnigate/internal/store"
)

// 站内通知的文案渲染：「发生了什么」→ 一条 notification 行。
// 集中在这里，checker.go 只管控制流；外发报文的文案在 payload.go，两者互不影响。

// feedQuota 配额跨档通知。level 取 store.AlertLevelWarn / AlertLevelExceeded。
// 文案点明是日限额还是月限额：两个窗口共用同一套档位，不说清楚用户不知道该提哪一个。
func feedQuota(vk store.VirtualKey, level, warnPct int, at time.Time) store.Notification {
	window, used, budget := store.AlertWindow(&vk, warnPct)
	label := quotaWindowLabel(window)
	pct := 0.0
	if budget > 0 {
		pct = used / budget * 100
	}
	if level >= store.AlertLevelExceeded {
		return store.Notification{
			Type:      store.NotifyTypeQuotaExceeded,
			Level:     store.NotifyLevelError,
			Title:     fmt.Sprintf("配额超限：%s", vk.Name),
			Body:      fmt.Sprintf("已用满%s %s / %s USD，后续请求将返回 402。可在「虚拟密钥」里提额或重置用量。", label, money(used), money(budget)),
			Subject:   vkSubject(vk.ID),
			CreatedAt: at.Unix(),
		}
	}
	return store.Notification{
		Type:      store.NotifyTypeQuotaWarn,
		Level:     store.NotifyLevelWarning,
		Title:     fmt.Sprintf("配额预警：%s 已用 %s%%", vk.Name, oneDecimal(pct)),
		Body:      fmt.Sprintf("%s已用 %s / %s USD（%s%%），预警阈值 %d%%。额度用满后请求将返回 402。", label, money(used), money(budget), oneDecimal(pct), warnPct),
		Subject:   vkSubject(vk.ID),
		CreatedAt: at.Unix(),
	}
}

func quotaWindowLabel(window string) string {
	if window == "month" {
		return "月限额"
	}
	return "日限额"
}

// feedDeliveryFailure 配额告警外发失败：投递是旁路的，失败只能靠这条通知与渠道行的
// last_status 暴露，否则「告警静默发不出去」无人知道。
func feedDeliveryFailure(ch store.NotifyChannel, errMsg string, at time.Time) store.Notification {
	return store.Notification{
		Type:      store.NotifyTypeQuotaDeliveryFailed,
		Level:     store.NotifyLevelWarning,
		Title:     fmt.Sprintf("告警渠道投递失败：%s", ch.Name),
		Body:      fmt.Sprintf("向「%s」（%s）推送配额告警失败：%s", ch.Name, ch.Type, truncateErrMsg(errMsg)),
		Subject:   fmt.Sprintf("channel:%d", ch.ID),
		CreatedAt: at.Unix(),
	}
}

// feedModelHealth 模型健康跃迁通知。status 为派生态，"disabled" 之外的取值都视为恢复。
//
// 刻意不插入 ModelHealth 的 reason 文案：那串本身已含括号与「禁用」措辞，套进本函数的
// 句式会渲染成「全部被禁用（全部密钥已禁用（组合禁用））」这样的嵌套括号。正文里的
// 密钥计数与末次错误已足够说明问题。
func feedModelHealth(snap *store.ModelHealthSnapshot, m store.Model, status string, stats store.ModelKeyStats, lastError string, at time.Time) store.Notification {
	provider := snap.ProviderName(m.ProviderID)
	who := fmt.Sprintf("%s / %s", provider, m.Name)
	if provider == "" {
		who = m.Name
	}

	if status == "disabled" {
		body := fmt.Sprintf("%s：%d 个绑定密钥全部被禁用，路由无法再选中该模型。", who, stats.Total)
		if lastError != "" {
			body += fmt.Sprintf("最近错误：%s", lastError)
		}
		return store.Notification{
			Type:      store.NotifyTypeModelDisabled,
			Level:     store.NotifyLevelError,
			Title:     fmt.Sprintf("模型不可用：%s", m.Name),
			Body:      body,
			Subject:   modelSubject(m.ID),
			CreatedAt: at.Unix(),
		}
	}
	return store.Notification{
		Type:      store.NotifyTypeModelRecovered,
		Level:     store.NotifyLevelInfo,
		Title:     fmt.Sprintf("模型已恢复：%s", m.Name),
		Body:      fmt.Sprintf("%s 重新有可用密钥（%d 个密钥中 %d 个可用）。", who, stats.Total, stats.Active),
		Subject:   modelSubject(m.ID),
		CreatedAt: at.Unix(),
	}
}

func vkSubject(id int64) string    { return fmt.Sprintf("vk:%d", id) }
func modelSubject(id int64) string { return fmt.Sprintf("model:%d", id) }

// truncateErrMsg 控制写进通知正文的错误长度（网页端一行放不下，且多为重复的连接错误）。
func truncateErrMsg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 300 {
		return s
	}
	return s[:300] + "…"
}
