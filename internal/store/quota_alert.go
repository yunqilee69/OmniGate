package store

// DefaultWarnPct 全局预警阈值缺省值（未配置且密钥未覆盖时使用）。
const DefaultWarnPct = 80

// 告警档位。派生值，不落库；落库的 NotifiedLevel 记「已通知到的最高档位」。
const (
	AlertLevelOK       = 0 // 正常
	AlertLevelWarn     = 1 // 已达预警阈值
	AlertLevelExceeded = 2 // 已达某个窗口的额度（硬限生效，后续请求 402）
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

// windowLevel 单个窗口的档位。limit<=0 表示该窗口不限额，恒为正常。
// 超限用 used >= limit 直接比较，而不是看百分比是否达到 100：费用是浮点累加，
// 9.9999/10.00 这类值按百分比判等会漏判，而 CheckVKBudget 的硬限判定用的就是 >=，
// 两处口径必须一致。
func windowLevel(used, limit float64, warnPct int) int {
	if limit <= 0 {
		return AlertLevelOK
	}
	if used >= limit {
		return AlertLevelExceeded
	}
	if used/limit*100 >= float64(warnPct) {
		return AlertLevelWarn
	}
	return AlertLevelOK
}

// AlertLevelOf 派生密钥当前告警档位（0/1/2），取日窗口与月窗口里更高的那一档。
// 两个窗口都没配限额时恒为正常。调用方必须先把过期窗口的已用金额清掉
// （见 CheckVKBudget），否则昨天用满的额度会让今天一直报超限。
func AlertLevelOf(vk *VirtualKey, warnPct int) int {
	if vk == nil {
		return AlertLevelOK
	}
	day := windowLevel(vk.DailyUsedUSD, vk.DailyBudgetUSD, warnPct)
	month := windowLevel(vk.MonthlyUsedUSD, vk.MonthlyBudgetUSD, warnPct)
	if month > day {
		return month
	}
	return day
}

// AlertWindow 返回当前档位来自哪个窗口，供告警文案说明是日限额还是月限额。
// 两者同档时优先日报（更紧、用户先看到的是今天）。都未触发时 window 为空。
func AlertWindow(vk *VirtualKey, warnPct int) (window string, used, limit float64) {
	if vk == nil {
		return "", 0, 0
	}
	day := windowLevel(vk.DailyUsedUSD, vk.DailyBudgetUSD, warnPct)
	month := windowLevel(vk.MonthlyUsedUSD, vk.MonthlyBudgetUSD, warnPct)
	level := day
	if month > day {
		level = month
	}
	if level == AlertLevelOK {
		return "", 0, 0
	}
	if day == level {
		return "day", vk.DailyUsedUSD, vk.DailyBudgetUSD
	}
	return "month", vk.MonthlyUsedUSD, vk.MonthlyBudgetUSD
}
