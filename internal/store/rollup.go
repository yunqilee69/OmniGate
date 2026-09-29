package store

import (
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
)

// request_log_daily 的键列与累加列。INSERT 的列清单、SET 子句与绑定参数顺序都由这两个
// 清单生成，避免手抄 60 个列名时彼此错位。累加列的顺序必须与 UpsertDaily / Backfill
// 组装参数值的顺序一致。
var (
	dailyKeyCols = []string{"day", "route", "model", "provider", "status"}
	dailySumCols = slices.Concat(
		[]string{
			"total", "success", "errors",
			"prompt_tokens", "completion_tokens", "cached_tokens",
			"audio_seconds", "input_chars", "cost", "retries_sum",
		},
		bucketCols("ttftb"), bucketCols("totalb"), bucketCols("tpsb"),
	)
)

func bucketCols(prefix string) []string {
	out := make([]string, 0, 10)
	for i := range 10 {
		out = append(out, fmt.Sprintf("%s%d", prefix, i))
	}
	return out
}

// dailyInsertSQL 生成写入 request_log_daily 的语句。占位符个数为
// len(dailyKeyCols) + len(dailySumCols) + 1（末位是 updated_at）。
//
// ignore 为真时冲突保留原行：明细与日聚合可以各自单独删除（clear-logs 与保留期清理只删
// request_log，日聚合按 design.md §8.1 保留），此时若用残缺明细重算，会把已保留的聚合值改小，
// 所以回填只补缺失的行。
//
// ignore 为假时冲突累加：SET 子句与 VALUES 子句绑定同一份参数（调用方把参数列表拼两遍），
// 因此不需要 excluded / VALUES() 这类方言伪表，两个后端只差一个引导串。
func dailyInsertSQL(d Dialect, ignore bool) string {
	cols := slices.Concat(dailyKeyCols, dailySumCols, []string{"updated_at"})

	var b strings.Builder
	b.WriteString("INSERT INTO request_log_daily (")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(")\nVALUES (")
	for i := range cols {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("?")
	}
	b.WriteString(") ")

	if ignore {
		b.WriteString(d.ConflictIgnoreTail(dailyKeyCols))
		return b.String()
	}
	b.WriteString(d.ConflictUpdatePrefix(dailyKeyCols))
	for i, col := range dailySumCols {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(col + " = " + col + " + ?")
	}
	b.WriteString(", updated_at = ?")
	return b.String()
}

// 直方桶边界（ms）。桶 i (i=0..8) 装 [bounds[i-1], bounds[i])（首桶从 0 起），
// 桶 9 是开区间 [bounds[8], +∞)。p95 反查返回桶的上界（开区间桶返回 bounds[8]*2）。
var (
	TTFTBucketBounds  = [9]int64{50, 100, 200, 500, 1000, 2000, 5000, 10000, 30000}
	TotalBucketBounds = [9]int64{100, 300, 1000, 3000, 10000, 30000, 60000, 120000, 300000}
	// TPSBucketBounds 生成速度直方桶（tok/s，左开右闭按上界）。0 值（非流式/无有效样本）
	// 不入桶：见 UpsertDaily 与 Backfill 的过滤条件。
	TPSBucketBounds = [9]int64{1, 5, 10, 20, 40, 80, 150, 300, 600}
)

func ttftBucketIdx(ms int64) int {
	for i, b := range TTFTBucketBounds {
		if ms < b {
			return i
		}
	}
	return 9
}

func totalBucketIdx(ms int64) int {
	for i, b := range TotalBucketBounds {
		if ms < b {
			return i
		}
	}
	return 9
}

// tpsBucketIdx 返回生成速度所在桶；tps<=0（无有效样本：非流式/估算/失败）返回 -1，不落入任何桶。
func tpsBucketIdx(tps float64) int {
	if tps <= 0 {
		return -1
	}
	for i, b := range TPSBucketBounds {
		if tps < float64(b) {
			return i
		}
	}
	return 9
}

// MonthKey 把时刻转成 yyyymm（进程本地时区，与 DayKey 同一口径）。
func MonthKey(t time.Time) int64 {
	local := t.In(time.Local)
	return int64(local.Year()*100 + int(local.Month()))
}

// DayKey 把 unix 秒转成 yyyymmdd（进程本地时区，与 dayjs 默认一致）。
func DayKey(unixSec int64) int64 {
	t := time.Unix(unixSec, 0).Local()
	return int64(t.Year()*10000 + int(t.Month())*100 + t.Day())
}

// DayStartUnix 返回本地时区该 yyyymmdd 当天 00:00:00 的 unix 秒。
func DayStartUnix(day int64) int64 {
	y := int(day / 10000)
	m := time.Month((day / 100) % 100)
	d := int(day % 100)
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local).Unix()
}

// NextDayStartUnix 返回本地时区该 yyyymmdd 次日 00:00:00 的 unix 秒。
// time.Date 会正规化溢出（3 月 32 日 → 4 月 1 日），不能对 yyyymmdd 直接 +1。
func NextDayStartUnix(day int64) int64 {
	y := int(day / 10000)
	m := time.Month((day / 100) % 100)
	d := int(day % 100)
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.Local).Unix()
}

// UpsertDaily 把一条 request_log 同步 UPSERT 进 request_log_daily。
// 与 Create(&entry) 串行调用，失败仅记日志，不影响主流程。
func UpsertDaily(db *gorm.DB, log *RequestLog) {
	if log.Status == "pending" {
		return
	}
	day := DayKey(log.CreatedAt)
	if log.CreatedAt == 0 {
		day = DayKey(time.Now().Unix())
	}
	args := dailyUpsertArgs(log, day, time.Now().Unix())
	if err := db.Exec(dailyInsertSQL(dialectOf(db), false), args...).Error; err != nil {
		slog.Warn("upsert request_log_daily failed", "err", err, "request_id", log.RequestID)
	}
}

// dailyUpsertArgs 组装 dailyInsertSQL(ignore=false) 的绑定参数，顺序与列清单严格一致：
// 键列 + 累加列（顺序同 dailySumCols）+ updated_at，再把「累加列 + updated_at」重复一遍给
// SET 子句。单独成函数是为了让测试能拿同一份参数在各方言下核对占位符个数——列名与取值
// 一旦错位，只有真实后端才会报错，本地 sqlite 跑得再绿也发现不了。
func dailyUpsertArgs(log *RequestLog, day, now int64) []any {
	ti, tb := -1, -1
	if log.Status == "success" {
		ti = ttftBucketIdx(log.TTFTMs)
		tb = totalBucketIdx(log.TotalMs)
	}
	pb := tpsBucketIdx(log.Tps)
	successDelta := int64(0)
	errorDelta := int64(0)
	if log.Status == "success" {
		successDelta = 1
	} else if log.Status == "error" {
		errorDelta = 1
	}

	// 累加列的值，顺序与 dailySumCols 一致（total / success / errors / ... / 30 个直方桶 / updated_at）。
	sums := make([]any, 0, len(dailySumCols)+1)
	sums = append(sums, int64(1), successDelta, errorDelta,
		log.PromptTokens, log.CompletionTokens, log.CachedTokens,
		log.AudioSeconds, log.InputChars, log.Cost, log.Retries)
	for i := range 10 {
		sums = append(sums, boolToInt64(ti == i))
	}
	for i := range 10 {
		sums = append(sums, boolToInt64(tb == i))
	}
	for i := range 10 {
		sums = append(sums, boolToInt64(pb == i))
	}
	sums = append(sums, now)

	// 参数拼两遍：前一份给 VALUES，后一份给冲突累加的 SET 子句。
	args := make([]any, 0, len(dailyKeyCols)+2*len(sums))
	args = append(args, day, log.Route, log.Model, log.Provider, log.Status)
	args = append(args, sums...)
	args = append(args, sums...)
	return args
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Backfill 用一次 GROUP BY 把现有 request_log 回填进 request_log_daily，已存在的
// (day, route, model, provider, status) 行保持不动（DO NOTHING）。
// 设计上仅在启动时调用一次：实时路径（UpsertDaily）负责维护当天及之后的数据。
//
// 不能整行覆盖：明细与日聚合可以各自单独删除——clear-logs 与保留期清理只删 request_log，
// 日聚合按设计保留（design.md §8.1），此时用残缺明细重算会把已保留的聚合值直接改小。
func Backfill(db *gorm.DB) error {
	d := dialectOf(db)
	// 本地日历日表达式与取值折算都按方言来，见 Dialect.backfillDay。
	day := d.backfillDay("created_at")
	dayCol := "  " + day.expr + " AS day,"

	now := time.Now().Unix()
	rows, err := db.Raw(`
SELECT
`+dayCol+`
  route, model, provider, status,
  COUNT(*) AS total,
  SUM(CASE WHEN status='success' THEN 1 ELSE 0 END) AS success,
  SUM(CASE WHEN status='error'   THEN 1 ELSE 0 END) AS errors,
  COALESCE(SUM(prompt_tokens),0)     AS p_tok,
  COALESCE(SUM(completion_tokens),0) AS c_tok,
  COALESCE(SUM(cached_tokens),0)     AS cached_tok,
  COALESCE(SUM(audio_seconds),0)     AS audio_sec,
  COALESCE(SUM(input_chars),0)       AS input_chars,
  COALESCE(SUM(cost),0)              AS cost,
  COALESCE(SUM(retries),0)           AS retries_sum
FROM request_log
WHERE status <> 'pending'
GROUP BY day, route, model, provider, status`, day.args...).Rows()
	if err != nil {
		return err
	}
	type agg struct {
		Day                                                                   int64
		Route, Model, Provider, Status                                        string
		Total, Success, Errors, PTok, CTok, CachedTok, InputChars, RetriesSum int64
		AudioSeconds                                                          float64
		Cost                                                                  float64
	}
	defer rows.Close()
	var aggs []agg
	for rows.Next() {
		var a agg
		if err := rows.Scan(&a.Day, &a.Route, &a.Model, &a.Provider, &a.Status,
			&a.Total, &a.Success, &a.Errors, &a.PTok, &a.CTok, &a.CachedTok, &a.AudioSeconds, &a.InputChars, &a.Cost, &a.RetriesSum); err != nil {
			return err
		}
		a.Day = day.normalize(a.Day)
		aggs = append(aggs, a)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// 第二遍：把每行的 ttft/total/tps 直方桶计算出来（同 SQL 用 SUM(CASE) 一次性生成）。
	histRows, err := db.Raw(`
SELECT
` + dayCol + `
  route, model, provider, status,
  SUM(CASE WHEN status='success' AND ttft_ms < 50                       THEN 1 ELSE 0 END) AS t0,
  SUM(CASE WHEN status='success' AND ttft_ms >= 50     AND ttft_ms < 100     THEN 1 ELSE 0 END) AS t1,
  SUM(CASE WHEN status='success' AND ttft_ms >= 100    AND ttft_ms < 200     THEN 1 ELSE 0 END) AS t2,
  SUM(CASE WHEN status='success' AND ttft_ms >= 200    AND ttft_ms < 500     THEN 1 ELSE 0 END) AS t3,
  SUM(CASE WHEN status='success' AND ttft_ms >= 500    AND ttft_ms < 1000    THEN 1 ELSE 0 END) AS t4,
  SUM(CASE WHEN status='success' AND ttft_ms >= 1000   AND ttft_ms < 2000    THEN 1 ELSE 0 END) AS t5,
  SUM(CASE WHEN status='success' AND ttft_ms >= 2000   AND ttft_ms < 5000    THEN 1 ELSE 0 END) AS t6,
  SUM(CASE WHEN status='success' AND ttft_ms >= 5000   AND ttft_ms < 10000   THEN 1 ELSE 0 END) AS t7,
  SUM(CASE WHEN status='success' AND ttft_ms >= 10000  AND ttft_ms < 30000   THEN 1 ELSE 0 END) AS t8,
  SUM(CASE WHEN status='success' AND ttft_ms >= 30000                        THEN 1 ELSE 0 END) AS t9,
  SUM(CASE WHEN status='success' AND total_ms < 100                        THEN 1 ELSE 0 END) AS T0,
  SUM(CASE WHEN status='success' AND total_ms >= 100    AND total_ms < 300    THEN 1 ELSE 0 END) AS T1,
  SUM(CASE WHEN status='success' AND total_ms >= 300    AND total_ms < 1000   THEN 1 ELSE 0 END) AS T2,
  SUM(CASE WHEN status='success' AND total_ms >= 1000   AND total_ms < 3000   THEN 1 ELSE 0 END) AS T3,
  SUM(CASE WHEN status='success' AND total_ms >= 3000   AND total_ms < 10000  THEN 1 ELSE 0 END) AS T4,
  SUM(CASE WHEN status='success' AND total_ms >= 10000  AND total_ms < 30000  THEN 1 ELSE 0 END) AS T5,
  SUM(CASE WHEN status='success' AND total_ms >= 30000  AND total_ms < 60000  THEN 1 ELSE 0 END) AS T6,
  SUM(CASE WHEN status='success' AND total_ms >= 60000  AND total_ms < 120000 THEN 1 ELSE 0 END) AS T7,
  SUM(CASE WHEN status='success' AND total_ms >= 120000 AND total_ms < 300000 THEN 1 ELSE 0 END) AS T8,
  SUM(CASE WHEN status='success' AND total_ms >= 300000                       THEN 1 ELSE 0 END) AS T9,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 1   THEN 1 ELSE 0 END) AS p0,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 1   AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 5   THEN 1 ELSE 0 END) AS p1,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 5   AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 10  THEN 1 ELSE 0 END) AS p2,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 10  AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 20  THEN 1 ELSE 0 END) AS p3,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 20  AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 40  THEN 1 ELSE 0 END) AS p4,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 40  AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 80  THEN 1 ELSE 0 END) AS p5,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 80  AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 150 THEN 1 ELSE 0 END) AS p6,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 150 AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 300 THEN 1 ELSE 0 END) AS p7,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 300 AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) < 600 THEN 1 ELSE 0 END) AS p8,
  SUM(CASE WHEN status='success' AND is_stream AND NOT tokens_estimated AND completion_tokens > 0 AND total_ms - ttft_ms >= 500
            AND CAST(completion_tokens AS REAL) * 1000 / (total_ms - ttft_ms) >= 600 THEN 1 ELSE 0 END) AS p9
FROM request_log
WHERE status <> 'pending'
GROUP BY day, route, model, provider, status`).Rows()
	if err != nil {
		return err
	}
	type histKey struct {
		Day                            int64
		Route, Model, Provider, Status string
	}
	hists := map[histKey][30]int64{}
	defer histRows.Close()
	for histRows.Next() {
		var k histKey
		var h [30]int64
		if err := histRows.Scan(&k.Day, &k.Route, &k.Model, &k.Provider, &k.Status,
			&h[0], &h[1], &h[2], &h[3], &h[4], &h[5], &h[6], &h[7], &h[8], &h[9],
			&h[10], &h[11], &h[12], &h[13], &h[14], &h[15], &h[16], &h[17], &h[18], &h[19],
			&h[20], &h[21], &h[22], &h[23], &h[24], &h[25], &h[26], &h[27], &h[28], &h[29]); err != nil {
			return err
		}
		k.Day = day.normalize(k.Day)
		hists[k] = h
	}
	histRows.Close()

	insertSQL := dailyInsertSQL(d, true)
	tx := db.Begin()
	defer tx.Rollback()
	for _, a := range aggs {
		h := hists[histKey{a.Day, a.Route, a.Model, a.Provider, a.Status}]
		args := make([]any, 0, len(dailyKeyCols)+len(dailySumCols)+1)
		args = append(args, a.Day, a.Route, a.Model, a.Provider, a.Status,
			a.Total, a.Success, a.Errors, a.PTok, a.CTok, a.CachedTok, a.AudioSeconds, a.InputChars, a.Cost, a.RetriesSum)
		for _, v := range h {
			args = append(args, v)
		}
		args = append(args, now)
		if err := tx.Exec(insertSQL, args...).Error; err != nil {
			return err
		}
	}
	return tx.Commit().Error
}

// P95FromBuckets 从 10 桶直方反查 p95（毫秒）：自低桶向高桶累加计数定位 p95 所在桶，
// 再按桶内均匀分布线性插值出具体延迟。桶 i 覆盖 [bounds[i-1], bounds[i])（首桶自 0 起），
// 桶 9 是开区间 [bounds[8], +∞)，插值上界取 bounds[8]*2。
//
// 不能直接返回所在桶的上界：p95 常落在宽尾桶（TTFT 10s~30s、总耗时 30s~60s 各占一个桶），
// 取上界会系统性高估到 2~3 倍桶宽，且输出恒为 30000/60000 这类桶边界整数。
func P95FromBuckets(counts [10]int64, bounds [9]int64) int64 {
	var total int64
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		return 0
	}
	// 0.95 分位的连续秩（0-based），与百分位定义一致；桶内按此秩插值。
	rank := 0.95 * float64(total)
	var acc int64
	for i, c := range counts {
		acc += c
		if float64(acc) < rank {
			continue
		}
		// c 恒 > 0：acc 首次达到 rank，说明进入本桶前累计量仍小于 rank。
		lower := int64(0)
		if i > 0 {
			lower = bounds[i-1]
		}
		upper := bounds[8] * 2
		if i < 9 {
			upper = bounds[i]
		}
		pos := (rank - float64(acc-c)) / float64(c)
		if pos < 0 {
			pos = 0
		} else if pos > 1 {
			pos = 1
		}
		return lower + int64(math.Round(pos*float64(upper-lower)))
	}
	return 0
}
