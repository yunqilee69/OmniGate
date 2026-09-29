package store

import (
	"log/slog"
	"time"

	"gorm.io/gorm"
)

// SettleRequest 把一次请求的收尾写入合并进单个事务：尝试明细、日志终态、
// 日聚合 UPSERT、虚拟 key 用量结算。
//
// 高并发写路径上把原先每请求 4 次以上独立提交（attempt INSERT × N、request_log
// UPDATE/INSERT、daily UPSERT、virtual_keys UPDATE）压成 1 次，显著降低 SQLite
// 写锁争用与提交开销。事务内单条语句失败只记日志、不回滚其余写入（与原逐条写入的
// 容错语义一致）；仅事务本身失败（如 SQLITE_BUSY 超时）才返回错误。
func (s *Store) SettleRequest(log *RequestLog, attempts []RequestAttempt) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		if len(attempts) > 0 {
			if err := tx.Create(&attempts).Error; err != nil {
				slog.Warn("insert request_attempt failed", "err", err, "request_id", log.RequestID)
			}
		}

		if log.ID > 0 {
			// Save 为全列 UPDATE，autoCreateTime 只在 Create 生效：
			// 调用方已显式带请求开始时间，避免 pending 行的 created_at 被零值覆盖。
			// endpoint 在入口已写入 pending 行；Omit 防止零值覆盖。
			if err := tx.Omit("endpoint").Save(log).Error; err != nil {
				slog.Error("update request_log failed", "err", err, "request_id", log.RequestID)
				return nil
			}
		} else if err := tx.Create(log).Error; err != nil {
			slog.Error("write request_log failed", "err", err, "request_id", log.RequestID)
			return nil
		}

		UpsertDaily(tx, log)

		// 成功且非估算才结算 VK 用量：估算 token 会把虚假费用写入预算。
		// 日/月窗口的换桶与入账在同一条更新里完成（见 creditVKUsage）：
		// 窗口过期时这笔费用从 0 起算，不能先读旧的已用金额再另写一笔。
		// 有限额时 used + cost 不得超过限额，并发成功请求不会把额度冲穿；
		// 不限额（0）仍无条件累加，供管理台展示「今日/本月已用」。
		if log.VKID > 0 && log.Status == "success" && !log.TokensEstimated {
			if err := creditVKUsage(tx, log); err != nil {
				slog.Warn("record vk usage failed", "err", err, "vk_id", log.VKID, "request_id", log.RequestID)
			}
		}
		return nil
	})
}

// creditVKUsage 把一笔成功费用计入密钥的日窗口与月窗口。
//
// 换桶不能拆成「先读再写」：读到的是昨天的已用金额，另写一笔会把昨天的账带进今天。
// 所以窗口过期与否放进同一条 UPDATE 的表达式里——窗口键不是当前日/月时从 0 起算，
// 否则在已用金额上累加。限额为 0 表示该窗口不限制，无条件累加；限额大于 0 时
// 累加后不得超过限额，超出则整笔不入账（日与月必须一起成功，不能只记一边）。
func creditVKUsage(tx *gorm.DB, log *RequestLog) error {
	now := time.Now()
	day, month := DayKey(now.Unix()), MonthKey(now)
	res := tx.Model(&VirtualKey{}).Where("id = ?", log.VKID).Where(`
		(daily_budget_usd = 0 OR (CASE WHEN daily_window = ? THEN daily_used_usd ELSE 0 END) + ? <= daily_budget_usd)
		AND (monthly_budget_usd = 0 OR (CASE WHEN monthly_window = ? THEN monthly_used_usd ELSE 0 END) + ? <= monthly_budget_usd)`,
		day, log.Cost, month, log.Cost).Updates(map[string]any{
		"daily_used_usd":   gorm.Expr("CASE WHEN daily_window = ? THEN daily_used_usd ELSE 0 END + ?", day, log.Cost),
		"daily_window":     day,
		"monthly_used_usd": gorm.Expr("CASE WHEN monthly_window = ? THEN monthly_used_usd ELSE 0 END + ?", month, log.Cost),
		"monthly_window":   month,
		"total_requests":   gorm.Expr("total_requests + 1"),
		"last_used_at":     now.Unix(),
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		slog.Warn("vk budget exceeded at settle", "vk_id", log.VKID, "cost", log.Cost, "request_id", log.RequestID)
	}
	return nil
}
