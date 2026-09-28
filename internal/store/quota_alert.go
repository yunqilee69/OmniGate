package store

// DefaultWarnPct 全局预警阈值缺省值（未配置且密钥未覆盖时使用）。
const DefaultWarnPct = 80

// 告警档位。派生值，不落库；落库的 NotifiedLevel 记「已通知到的最高档位」。
const (
	AlertLevelOK       = 0 // 正常
	AlertLevelWarn     = 1 // 已达预警阈值
	AlertLevelExceeded = 2 // 已达总额度（硬限生效，后续请求 402）
)

// EffectiveWarnPct 返回密钥生效的预警阈值：密钥自身配置优先，0 或负值表示继承全局；
// 全局值非法时回落到 DefaultWarnPct。
func EffectiveWarnPct(vk *VirtualKey, globalPct int) int {
	if vk != nil && vk.WarnThresholdPct > 0 {
		return vk.WarnThresholdPct
	}
	if globalPct <= 0 {
		return DefaultWarnPct
	}
	return globalPct
}

// AlertLevelOf 派生密钥当前告警档位（0/1/2）。
//
// 超限用 used >= total 直接比较，而不是看百分比是否达到 100：费用是浮点累加，
// 9.9999/10.00 这类值按百分比判等会漏判，而 CheckVKBudget 的硬限判定用的就是 >=，
// 两处口径必须一致。无总额度（0=不限制）恒为正常。
func AlertLevelOf(vk *VirtualKey, warnPct int) int {
	if vk == nil || vk.TotalBudgetUSD <= 0 {
		return AlertLevelOK
	}
	if vk.UsedUSD >= vk.TotalBudgetUSD {
		return AlertLevelExceeded
	}
	if vk.UsedUSD/vk.TotalBudgetUSD*100 >= float64(warnPct) {
		return AlertLevelWarn
	}
	return AlertLevelOK
}
