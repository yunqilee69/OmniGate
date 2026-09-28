package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cloudomni/omnigate/internal/store"
)

// Runtime 是运行层配置快照。构建后只读，读者不得修改。
type Runtime struct {
	BreakerCooldownLadder   []time.Duration
	BreakerDisableThreshold int
	BreakerMaxHops          int
	RetryCooldownS          int
	RetryableStatuses       []int
	StreamIdleTimeoutS      int
	StreamInjectUsage       bool
	CaptureEnabled          bool
	CaptureRoutes           []string
	CaptureRetentionDays    int
	LogRetentionDays        int
	AffinityEnabled         bool
	AffinityHeaders         []string
	AffinityTTL             time.Duration
	DebugStreamLog          bool
	// HeaderProfilePresets 客户端模拟请求头模板库（JSON 数组文本，命名组供提供商表单一键插入）。
	HeaderProfilePresets string
	MaxAudioUploadMB     int // STT 上传上限（MB），默认 25

	// 软配额告警
	QuotaAlertEnabled    bool // 配额类事件总开关（站内通知 + 外发渠道；未配置渠道时外发为空转）
	QuotaWarnPct         int  // 全局预警阈值（百分比），密钥可用 WarnThresholdPct 覆盖
	QuotaCheckIntervalS  int  // 扫描间隔（秒）
	QuotaRepeatIntervalH int  // 同档位重复提醒间隔（小时），0=只在跨级时通知一次

	// 站内通知中心
	NotifyModelHealthEnabled bool // 模型健康（全部密钥被禁用/恢复）是否记入通知中心

	// 版本更新自检
	UpdateAutoCheck bool // 管理台进入页面时是否自动查询最新版本（关闭后只有「检查更新」按钮会查）
}

type settingSpec struct {
	key      string
	def      string // JSON 编码的默认值
	validate func(v any) error
}

func durArr(v any) error {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return errors.New(`must be a non-empty array like ["30s","1m"]`)
	}
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return errors.New(`elements must be duration strings like "30s"`)
		}
		if d, err := time.ParseDuration(s); err != nil || d <= 0 {
			return fmt.Errorf("invalid duration %q", s)
		}
	}
	return nil
}

func intRange(lo, hi int) func(any) error {
	return func(v any) error {
		n, ok := v.(float64)
		if !ok || n != float64(int(n)) || n < float64(lo) || n > float64(hi) {
			return fmt.Errorf("must be an integer in [%d, %d]", lo, hi)
		}
		return nil
	}
}

func boolVal(v any) error {
	if _, ok := v.(bool); !ok {
		return errors.New("must be true or false")
	}
	return nil
}

func strArr(v any) error {
	arr, ok := v.([]any)
	if !ok {
		return errors.New("must be an array of route names")
	}
	for _, e := range arr {
		s, ok := e.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return errors.New("elements must be non-empty route names")
		}
	}
	return nil
}

// intArr 校验整数数组（如 HTTP 状态码列表）。
func intArr(v any) error {
	arr, ok := v.([]any)
	if !ok {
		return errors.New("must be an integer array")
	}
	for _, e := range arr {
		n, ok := e.(float64)
		if !ok || n != float64(int(n)) {
			return errors.New("must be an integer array")
		}
	}
	return nil
}

// headerName 校验 HTTP 头名：非空、无空白与冒号、可打印 ASCII。
func headerName(v any) error {
	s, ok := v.(string)
	if !ok {
		return errors.New("must be a header name string")
	}
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 128 {
		return errors.New("must be a non-empty header name (max 128 chars)")
	}
	for _, r := range s {
		if r <= ' ' || r >= 127 || r == ':' {
			return errors.New("must not contain whitespace, ':' or non-ASCII characters")
		}
	}
	return nil
}

// headerArr 校验 HTTP 头名数组（如会话亲和请求头候选列表）。
func headerArr(v any) error {
	arr, ok := v.([]any)
	if !ok {
		return errors.New("must be an array of header names")
	}
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return errors.New("elements must be header name strings")
		}
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 128 {
			return errors.New("header name must be non-empty (max 128 chars)")
		}
		for _, r := range s {
			if r <= ' ' || r >= 127 || r == ':' {
				return errors.New("header name must not contain whitespace, ':' or non-ASCII")
			}
		}
	}
	return nil
}

// headerProfilePresets 校验请求头模板库（命名组 JSON 数组，供提供商表单插入拷贝）：
// 结构合法性复用 store.ParseHeaderProfiles；保留头同样拒绝（与提供商侧校验文案一致）。
func headerProfilePresets(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("invalid value: %w", err)
	}
	profiles, err := store.ParseHeaderProfiles(string(b))
	if err != nil {
		return err
	}
	for _, p := range profiles {
		for k := range p.Headers {
			if store.ReservedHeaderKeys[strings.ToLower(k)] {
				return fmt.Errorf("header key %q is reserved and cannot be overridden", k)
			}
		}
	}
	return nil
}

var settingSpecs = []settingSpec{
	{key: "breaker.cooldown_ladder", def: `["30s","1m","3m"]`, validate: durArr},
	{key: "breaker.disable_threshold", def: `3`, validate: intRange(1, 100)},
	{key: "breaker.max_hops", def: `3`, validate: intRange(1, 10)},
	{key: "retry.cooldown_s", def: `60`, validate: intRange(1, 86400)},
	{key: "retry.statuses", def: `[401,403,429,500,502,503,504]`, validate: intArr},
	{key: "stream.idle_timeout_s", def: `300`, validate: intRange(1, 86400)},
	{key: "stream.inject_usage", def: `true`, validate: boolVal},
	{key: "capture.enabled", def: `false`, validate: boolVal},
	{key: "capture.routes", def: `[]`, validate: strArr},
	{key: "capture.retention_days", def: `3`, validate: intRange(1, 365)},
	{key: "log.retention_days", def: `0`, validate: intRange(0, 3650)},
	{key: "affinity.enabled", def: `false`, validate: boolVal},
	{key: "affinity.headers", def: `["X-Session-ID"]`, validate: headerArr},
	{key: "affinity.ttl_s", def: `3600`, validate: intRange(10, 86400)},
	{key: "header_profile_presets", def: `[]`, validate: headerProfilePresets},
	{key: "debug.stream_log", def: `false`, validate: boolVal},
	{key: "audio.max_upload_mb", def: `25`, validate: intRange(1, 200)},
	// 软配额告警。总开关默认开：投递的必要条件是有启用的渠道，没配渠道时扫描纯空转，
	// 而「配了渠道却因第二个开关没打开而静默不通知」是更难排查的坑。
	// 该开关同时管站内通知：关掉后配额类事件连站内也不记，避免「关了还在记」。
	{key: "quota.alert_enabled", def: `true`, validate: boolVal},
	{key: "quota.warn_pct", def: `80`, validate: intRange(1, 99)},
	{key: "quota.check_interval_s", def: `300`, validate: intRange(30, 86400)},
	{key: "quota.repeat_interval_h", def: `0`, validate: intRange(0, 720)},
	// 站内通知中心：模型健康事件的开关。站内通知只写本地库，不外发，故默认开。
	{key: "notify.model_health_enabled", def: `true`, validate: boolVal},
	// 版本更新自检：管理台进入页面时查询 GitHub 最新版本。这是本工具唯一默认开启的
	// 出站"打卡"请求，故给一个总开关；关掉后仅「检查更新」按钮（用户显式点击）会查询。
	{key: "update.auto_check", def: `true`, validate: boolVal},
}

// RuntimeManager 管理运行层配置：DB 为事实来源，内存快照 atomic 替换（保存即热生效）。
type RuntimeManager struct {
	db   *store.Store
	snap atomic.Pointer[Runtime]
}

// NewRuntimeManager 打开（并按需播种默认值）运行层配置。
func NewRuntimeManager(db *store.Store) (*RuntimeManager, error) {
	m := &RuntimeManager{db: db}
	if err := m.seedDefaults(); err != nil {
		return nil, err
	}
	if err := m.migrateSettings(); err != nil {
		return nil, err
	}
	if err := m.rebuild(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *RuntimeManager) seedDefaults() error {
	var existing []store.AppConfig
	if err := m.db.DB.Find(&existing).Error; err != nil {
		return fmt.Errorf("load app_config: %w", err)
	}
	have := map[string]bool{}
	for _, r := range existing {
		have[r.Key] = true
	}
	for _, sp := range settingSpecs {
		if have[sp.key] {
			continue
		}
		if err := m.db.DB.Create(&store.AppConfig{Key: sp.key, Value: sp.def}).Error; err != nil {
			return fmt.Errorf("seed %s: %w", sp.key, err)
		}
	}
	return nil
}

func (m *RuntimeManager) migrateSettings() error {
	if err := m.migrateAffinityHeader(); err != nil {
		return err
	}
	// 兜底配置已下沉到路由级（routes.fallback_model_id），历史全局键（fallback.model_id /
	// fallback.enabled / fallback.<endpoint>_model_id）就地删除，不做迁移。
	return m.db.DB.Where("key LIKE ?", "fallback.%").Delete(&store.AppConfig{}).Error
}

// migrateAffinityHeader 把单值 affinity.header 迁移为候选头数组 affinity.headers。
func (m *RuntimeManager) migrateAffinityHeader() error {
	var old store.AppConfig
	if err := m.db.DB.Where("key = ?", "affinity.header").First(&old).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return fmt.Errorf("check affinity.header: %w", err)
	}

	var oldVal string
	if err := json.Unmarshal([]byte(old.Value), &oldVal); err != nil {
		return fmt.Errorf("parse affinity.header: %w", err)
	}

	newVal := []string{}
	if strings.TrimSpace(oldVal) != "" {
		newVal = append(newVal, strings.TrimSpace(oldVal))
	}
	newJSON, _ := json.Marshal(newVal)

	if err := m.db.DB.Where("key = ?", "affinity.headers").
		Assign(store.AppConfig{Key: "affinity.headers", Value: string(newJSON)}).
		FirstOrCreate(&store.AppConfig{}).Error; err != nil {
		return fmt.Errorf("migrate to affinity.headers: %w", err)
	}

	if err := m.db.DB.Delete(&old).Error; err != nil {
		return fmt.Errorf("delete old affinity.header: %w", err)
	}

	return nil
}

// rawMap 返回「默认值 + DB 行覆盖」合并后的原始 JSON 串。
func (m *RuntimeManager) rawMap() (map[string]string, error) {
	raw := map[string]string{}
	for _, sp := range settingSpecs {
		raw[sp.key] = sp.def
	}
	var rows []store.AppConfig
	if err := m.db.DB.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load app_config: %w", err)
	}
	for _, r := range rows {
		if _, isKnown := raw[r.Key]; isKnown {
			raw[r.Key] = r.Value
		}
	}
	return raw, nil
}

func (m *RuntimeManager) rebuild() error {
	raw, err := m.rawMap()
	if err != nil {
		return err
	}
	rt := &Runtime{}

	var ladder []string
	if err := json.Unmarshal([]byte(raw["breaker.cooldown_ladder"]), &ladder); err != nil {
		return fmt.Errorf("parse breaker.cooldown_ladder: %w", err)
	}
	for _, s := range ladder {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("parse breaker.cooldown_ladder: %w", err)
		}
		rt.BreakerCooldownLadder = append(rt.BreakerCooldownLadder, d)
	}

	getInt := func(key string) int {
		var n int
		if err := json.Unmarshal([]byte(raw[key]), &n); err != nil {
			return 0 // seed + validate 已保证不会发生
		}
		return n
	}
	getBool := func(key string) bool {
		var b bool
		_ = json.Unmarshal([]byte(raw[key]), &b)
		return b
	}

	rt.BreakerDisableThreshold = getInt("breaker.disable_threshold")
	rt.BreakerMaxHops = getInt("breaker.max_hops")
	rt.RetryCooldownS = getInt("retry.cooldown_s")
	var statuses []int
	_ = json.Unmarshal([]byte(raw["retry.statuses"]), &statuses)
	rt.RetryableStatuses = statuses
	rt.StreamIdleTimeoutS = getInt("stream.idle_timeout_s")
	rt.StreamInjectUsage = getBool("stream.inject_usage")
	rt.CaptureEnabled = getBool("capture.enabled")
	_ = json.Unmarshal([]byte(raw["capture.routes"]), &rt.CaptureRoutes)
	rt.CaptureRetentionDays = getInt("capture.retention_days")
	rt.LogRetentionDays = getInt("log.retention_days")
	rt.AffinityEnabled = getBool("affinity.enabled")
	_ = json.Unmarshal([]byte(raw["affinity.headers"]), &rt.AffinityHeaders)
	rt.AffinityTTL = time.Duration(getInt("affinity.ttl_s")) * time.Second
	rt.DebugStreamLog = getBool("debug.stream_log")
	rt.MaxAudioUploadMB = getInt("audio.max_upload_mb")
	if rt.MaxAudioUploadMB <= 0 {
		rt.MaxAudioUploadMB = 25
	}
	rt.HeaderProfilePresets = raw["header_profile_presets"]

	rt.QuotaAlertEnabled = getBool("quota.alert_enabled")
	rt.QuotaWarnPct = getInt("quota.warn_pct")
	if rt.QuotaWarnPct <= 0 {
		rt.QuotaWarnPct = store.DefaultWarnPct
	}
	rt.QuotaCheckIntervalS = getInt("quota.check_interval_s")
	if rt.QuotaCheckIntervalS <= 0 {
		rt.QuotaCheckIntervalS = 300
	}
	rt.QuotaRepeatIntervalH = getInt("quota.repeat_interval_h")
	rt.NotifyModelHealthEnabled = getBool("notify.model_health_enabled")
	rt.UpdateAutoCheck = getBool("update.auto_check")

	m.snap.Store(rt)
	return nil
}

// Snapshot 返回当前运行层配置（只读，调用方不得修改）。
func (m *RuntimeManager) Snapshot() *Runtime { return m.snap.Load() }

// All 返回合并默认值后的已解码配置 map，用于 GET /api/settings。
func (m *RuntimeManager) All() (map[string]any, error) {
	raw, err := m.rawMap()
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for k, v := range raw {
		var dec any
		if err := json.Unmarshal([]byte(v), &dec); err != nil {
			out[k] = v
			continue
		}
		out[k] = dec
	}
	return out, nil
}

// Update 校验并写入部分配置，然后原子重建快照（热生效）。
func (m *RuntimeManager) Update(payload map[string]json.RawMessage) error {
	if len(payload) == 0 {
		return errors.New("empty settings payload")
	}
	specByKey := map[string]settingSpec{}
	for _, sp := range settingSpecs {
		specByKey[sp.key] = sp
	}
	type kv struct{ key, value string }
	updates := make([]kv, 0, len(payload))
	for k, rawMsg := range payload {
		sp, ok := specByKey[k]
		if !ok {
			continue
		}
		var v any
		if err := json.Unmarshal(rawMsg, &v); err != nil {
			return fmt.Errorf("setting %q: invalid JSON value", k)
		}
		if sp.validate != nil {
			if err := sp.validate(v); err != nil {
				return fmt.Errorf("setting %q: %w", k, err)
			}
		}
		updates = append(updates, kv{k, string(rawMsg)})
	}
	err := m.db.DB.Transaction(func(tx *gorm.DB) error {
		for _, u := range updates {
			row := store.AppConfig{Key: u.key, Value: u.value}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value"}),
			}).Create(&row).Error; err != nil {
				return fmt.Errorf("save %s: %w", u.key, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return m.rebuild()
}
