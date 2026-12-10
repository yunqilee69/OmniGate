// Package store 定义全部实体模型与 SQLite 存取。
// 时间戳一律使用 unix 秒（int64 + GORM autoCreateTime/autoUpdateTime）。
package store

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Provider 大模型提供商。上游协议由各 Model 自己声明（model.protocol），提供商级别不再持有。
type Provider struct {
	ID        int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Name      string `json:"name" gorm:"size:191;not null;uniqueIndex"`
	BaseURL   string `json:"base_url" gorm:"column:base_url;size:512;not null"`
	ProxyURL  string `json:"proxy_url" gorm:"column:proxy_url;size:512;not null;default:''"`
	TimeoutMs int    `json:"timeout_ms" gorm:"not null;default:120000"`
	Remark    string `json:"remark" gorm:"size:1024;not null;default:''"`
	// 客户端模拟请求头（JSON 对象 {"User-Agent":"..."}）；空 = 不模拟，透传客户端自带头。
	HeaderProfile string `json:"header_profile" gorm:"type:text;not null"`
	CreatedAt     int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt     int64  `json:"updated_at" gorm:"autoUpdateTime"`
}

// HeaderProfile 模板库中的命名请求头组（模拟某个客户端发出的完整头集合）。
type HeaderProfile struct {
	Name    string            `json:"name"`
	Headers map[string]string `json:"headers"`
}

// ReservedHeaderKeys 上游请求中不允许由模拟组覆盖的保留头（canonical 小写）：
// 认证头由适配器写入，其余为传输控制头。
var ReservedHeaderKeys = map[string]bool{
	"authorization":   true,
	"x-api-key":       true,
	"host":            true,
	"content-length":  true,
	"content-type":    true,
	"accept-encoding": true,
}

// ParseHeaderProfiles 解析模板库上的请求头组 JSON 文本。
// raw 为空 → (nil, nil)；JSON 非法、组名为空、组名重复、header key 为空 → 报错（错误信息含具体 name/key）。
func ParseHeaderProfiles(raw string) ([]HeaderProfile, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var profiles []HeaderProfile
	if err := json.Unmarshal([]byte(raw), &profiles); err != nil {
		return nil, fmt.Errorf("header_profiles JSON 非法: %w", err)
	}
	seen := make(map[string]bool, len(profiles))
	for i, p := range profiles {
		if strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("header_profiles 第 %d 组名为空", i+1)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("header_profiles 组名重复: %s", p.Name)
		}
		seen[p.Name] = true
		for k := range p.Headers {
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("header_profiles 组 %s 存在空 header key", p.Name)
			}
		}
	}
	return profiles, nil
}

// ParseHeaderProfile 解析提供商上的单个客户端模拟请求头 JSON 对象文本。
// raw 为空 → (nil, nil)；JSON 非法或 key 为空 → 报错。保留头由 API 层校验拒绝。
func ParseHeaderProfile(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var headers map[string]string
	if err := json.Unmarshal([]byte(raw), &headers); err != nil {
		return nil, fmt.Errorf("header_profile JSON 非法: %w", err)
	}
	for k := range headers {
		if strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("header_profile 存在空 header key")
		}
	}
	return headers, nil
}

// ApiKey 密钥：直接归属某提供商，由模型通过 ModelKey 多对多绑定。KeyValue 带 json:"-"，
// 任何意外的 json 序列化都不会泄露密钥值。
type ApiKey struct {
	ID         int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ProviderID int64  `json:"provider_id" gorm:"not null;index"`
	KeyValue   string `json:"-" gorm:"column:key_value;size:512;not null"`
	Name       string `json:"name" gorm:"size:191;not null;default:''"`
	CreatedAt  int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt  int64  `json:"updated_at" gorm:"autoUpdateTime"`
}

// Model 真实模型。禁用/熔断状态机已退役，粒度下沉为模型×密钥组合（ModelKeyBan）。
// Protocol 决定上游调用格式：completions(/chat/completions) | responses(/responses) | messages(/messages) | gemini(/models/x:generateContent)。
// Type 决定端点家族：chat(/v1/chat/completions) | embedding(/v1/embeddings) | rerank(/v1/rerank) | image(/v1/images/generations)
// | tts(/v1/audio/speech) | stt(/v1/audio/transcriptions) | video(/v1/videos，异步任务)；非 chat 仅 completions 直通。
type Model struct {
	ID            int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	ProviderID    int64   `json:"provider_id" gorm:"not null;uniqueIndex:idx_model_provider_name"`
	Name          string  `json:"name" gorm:"size:191;not null;uniqueIndex:idx_model_provider_name"`
	Type          string  `json:"type" gorm:"size:32;not null;default:'chat'"`          // chat | embedding | rerank | image | tts | stt | video
	Protocol      string  `json:"protocol" gorm:"size:32;not null;default:completions"` // completions | responses | messages | gemini
	ApiPath       string  `json:"api_path" gorm:"size:512;not null;default:''"`         // 自定义 API 路径覆盖
	BodyOverride  string  `json:"body_override" gorm:"type:text;not null"`              // 请求体覆盖 JSON
	InputPrice    float64 `json:"input_price" gorm:"not null;default:0"`                // 每 1M prompt token 价格（billing_mode=token）
	CachedPrice   float64 `json:"cached_price" gorm:"not null;default:0"`               // 每 1M 命中缓存输入 token 价格；<=0 回退输入价
	OutputPrice   float64 `json:"output_price" gorm:"not null;default:0"`               // 每 1M completion token 价格（billing_mode=token）
	PerCallPrice  float64 `json:"per_call_price" gorm:"not null;default:0"`             // 每次调用价格（billing_mode=per_call）
	BillingMode   string  `json:"billing_mode" gorm:"size:16;not null;default:'token'"` // token=按量 | per_call=按次
	PriceCurrency string  `json:"price_currency" gorm:"size:8;not null;default:'USD'"`  // 价格币种：仅 USD
	// NotifiedStatus 已就哪个健康态通知过：'' = 未处于已通知的异常态，'disabled' = 已就
	// 「全部密钥被禁用」通知过。派生健康态由 store.ModelHealth 实时算出，本列只抑制重复通知；
	// 通知行可被用户删除，所以状态必须放这里而不是通知表。
	NotifiedStatus string `json:"-" gorm:"size:32;not null;default:''"`
	CreatedAt      int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt      int64  `json:"updated_at" gorm:"autoUpdateTime"`
}

// ModelKey 模型 × 密钥 多对多关联。
type ModelKey struct {
	ModelID int64 `json:"model_id" gorm:"primaryKey"`
	KeyID   int64 `json:"key_id" gorm:"primaryKey"`
	Weight  int   `json:"weight" gorm:"not null;default:1"`
}

// 禁用来源。只有 auto 允许被定时探测自动解禁；manual 必须由人显式解除。
const (
	BanOriginAuto   = "auto"
	BanOriginManual = "manual"
	// ManualBanReason 是管理台手动禁用写入的原因文案。迁移回填与运行时判断共用同一常量，
	// 避免靠字符串字面量在两处漂移。
	ManualBanReason = "manually disabled via admin API"
)

// ModelKeyBan 模型-密钥组合禁用记录（细粒度熔断）。
// 当某个模型+密钥组合出现错误时，短暂或永久禁用该组合，而不影响其他组合。
type ModelKeyBan struct {
	ID          int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	ModelID     int64  `json:"model_id" gorm:"not null;uniqueIndex:idx_model_key_ban"`
	KeyID       int64  `json:"key_id" gorm:"not null;uniqueIndex:idx_model_key_ban"`
	Status      string `json:"status" gorm:"size:32;not null;default:temp_banned"` // temp_banned | perm_banned
	BannedUntil int64  `json:"banned_until" gorm:"not null;default:0"`             // 临时禁用到期时间（unix秒），永久禁用时为0
	BanReason   string `json:"ban_reason" gorm:"size:512;not null;default:''"`
	LastError   string `json:"last_error" gorm:"size:512;not null;default:''"`
	FailCount   int    `json:"fail_count" gorm:"not null;default:0"` // 连续失败次数

	// Origin 区分自动归因与管理员手动禁用，决定能否被定时探测自动解禁。
	Origin string `json:"origin" gorm:"size:16;not null;default:'auto'"`
	// 自动恢复的探测状态。ProbeFailCount 与 FailCount 分开：探测失败不推进真实熔断计数。
	LastProbeAt     int64  `json:"last_probe_at" gorm:"not null;default:0"`
	LastProbeOK     bool   `json:"last_probe_ok" gorm:"not null;default:false"`
	LastProbeError  string `json:"last_probe_error" gorm:"size:512;not null;default:''"`
	ProbeFailCount  int    `json:"probe_fail_count" gorm:"not null;default:0"`
	NextProbeAt     int64  `json:"next_probe_at" gorm:"not null;default:0"`
	ProbeLeaseUntil int64  `json:"-" gorm:"not null;default:0"`

	CreatedAt int64 `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt int64 `json:"updated_at" gorm:"autoUpdateTime"`
}

// Route 逻辑路由（客户端请求的 modelId）。
// Endpoint 决定协议族：completions(/v1/chat/completions) | messages(/v1/messages) | responses(/v1/responses) | gemini(/v1/gemini) | mcp(/v1/mcp/{name})。
type Route struct {
	ID       int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Name     string `json:"name" gorm:"size:191;not null;uniqueIndex"`
	Endpoint string `json:"endpoint" gorm:"size:32;not null;default:completions"` // completions | messages | responses | gemini | mcp
	// FallbackModelID 路由级兜底模型：目标后端全灭时单次尝试的目标（0=不兜底）。
	// 协议/类型必须匹配 Endpoint（创建/更新时校验），触发条件与统计口径不变（is_fallback）。
	FallbackModelID int64            `json:"fallback_model_id" gorm:"not null;default:0"`
	BodyOverride    string           `json:"body_override" gorm:"type:text;not null"` // 请求体覆盖 JSON
	Remark          string           `json:"remark" gorm:"size:1024;not null;default:''"`
	Targets         []RouteTarget    `json:"targets" gorm:"foreignKey:RouteID"`
	McpTargets      []RouteMcpTarget `json:"mcp_targets" gorm:"foreignKey:RouteID"`
	CreatedAt       int64            `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt       int64            `json:"updated_at" gorm:"autoUpdateTime"`
}

// RouteTarget 路由目标：路由 → 真实模型（带权重）。
type RouteTarget struct {
	ID      int64 `json:"id" gorm:"primaryKey;autoIncrement"`
	RouteID int64 `json:"route_id" gorm:"not null;index:idx_rt_route;uniqueIndex:idx_rt_route_model"`
	ModelID int64 `json:"model_id" gorm:"not null;uniqueIndex:idx_rt_route_model"`
	Weight  int   `json:"weight" gorm:"not null;default:1"`
}

// MCPBackend 上游 MCP Server 连接信息（仅 Streamable HTTP）。
type MCPBackend struct {
	ID            int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Name          string `json:"name" gorm:"size:191;not null;uniqueIndex"`
	TargetURL     string `json:"target_url" gorm:"size:512;not null"`
	ApiKey        string `json:"api_key" gorm:"size:512;not null;default:''"`
	TimeoutMs     int    `json:"timeout_ms" gorm:"not null;default:30000"`
	Status        string `json:"status" gorm:"size:32;not null;default:'active'"`
	Remark        string `json:"remark" gorm:"size:1024;not null;default:''"`
	ToolsJSON     string `json:"-" gorm:"column:tools_json;type:text;not null"`
	ToolsSyncedAt int64  `json:"tools_synced_at" gorm:"not null;default:0"`
	CreatedAt     int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt     int64  `json:"updated_at" gorm:"autoUpdateTime"`
}

// RouteMcpTarget 路由 ↔ MCPBackend 多对多关联。
// ExposedToolsJSON 为该后端在本路由上对外暴露的工具名 JSON 数组：
// 空字符串 = 暴露该后端全部工具；"[]" = 一个都不暴露；["a","b"] = 白名单。
type RouteMcpTarget struct {
	ID               int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	RouteID          int64  `json:"route_id" gorm:"not null;index:idx_rmt_route;uniqueIndex:idx_rmt_route_mcp"`
	MCPBackendID     int64  `json:"mcp_backend_id" gorm:"not null;uniqueIndex:idx_rmt_route_mcp"`
	ExposedToolsJSON string `json:"-" gorm:"column:exposed_tools;type:text;not null"`
}

// ParseExposedTools 解析路由目标上的工具白名单。
// all=true 表示未配置（暴露全部）；否则 names 为允许的工具名（可为空切片=一个都不暴露）。
func ParseExposedTools(raw string) (all bool, names []string) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return true, nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return true, nil
	}
	return false, list
}

// EncodeExposedTools 把工具名列表编码为存储值。nil 表示暴露全部（空字符串）。
func EncodeExposedTools(names []string) string {
	if names == nil {
		return ""
	}
	b, err := json.Marshal(names)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ToolExposed 判断工具名是否在该路由目标的白名单内。
func ToolExposed(raw, name string) bool {
	all, names := ParseExposedTools(raw)
	if all {
		return true
	}
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// NormalizeExposedToolNames 去空白、去重（保序）；空名报错。
func NormalizeExposedToolNames(names []string) ([]string, error) {
	if names == nil {
		return nil, nil
	}
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, fmt.Errorf("exposed tool name must not be empty")
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out, nil
}

// AppConfig 运行层配置（key-value，value 为 JSON 编码）。
type AppConfig struct {
	Key   string `json:"key" gorm:"primaryKey;column:key;size:64"`
	Value string `json:"value" gorm:"type:text;not null"`
}

// VirtualKey 虚拟密钥（消费者凭证）。客户端使用虚拟 key 访问网关，网关负责限流、配额控制和转发。
type VirtualKey struct {
	ID       int64  `gorm:"primaryKey;autoIncrement"`
	KeyValue string `gorm:"size:191;uniqueIndex;not null" json:"-"` // vk-xxx 格式
	Name     string `gorm:"not null"`
	Status   string `gorm:"not null;default:active"` // active | disabled

	// 限流。RPH 与并发都是进程内计数（见 api.vkLimiter），不落用量：
	// 每小时请求数对齐墙钟、重启清零；并发是在飞请求数，请求结束即释放。
	RPHLimit         int64 `gorm:"not null;default:0"` // 每小时请求数，0=不限制
	ConcurrencyLimit int64 `gorm:"not null;default:0"` // 同时在飞的请求数，0=不限制

	// 配额：按本地自然日 / 自然月的美元硬限，0=该窗口不限制。
	// 已用金额只记当前窗口，窗口键（yyyymmdd / yyyymm）过期时由结算与预检在同一条更新里清零，
	// 不保留「累计已用」——历史消耗从 request_log 按密钥汇总，不从这两列回放。
	DailyBudgetUSD   float64 `gorm:"not null;default:0"` // 日限额（美元）
	DailyUsedUSD     float64 `gorm:"not null;default:0"` // 当日已用
	DailyWindow      int64   `gorm:"not null;default:0"` // 当日窗口键 yyyymmdd，0=尚未入账
	MonthlyBudgetUSD float64 `gorm:"not null;default:0"` // 月限额（美元）
	MonthlyUsedUSD   float64 `gorm:"not null;default:0"` // 当月已用
	MonthlyWindow    int64   `gorm:"not null;default:0"` // 当月窗口键 yyyymm，0=尚未入账

	// 软配额告警。当前档位不落库（由两个窗口的 used/limit + 生效阈值实时推导，见 quota_alert.go），
	// 这两列只记「已经通知到什么程度」，作为抑制重复通知的依据。
	WarnThresholdPct int   `gorm:"not null;default:0"` // 该密钥预警阈值，0=继承全局 quota.warn_pct
	NotifiedLevel    int   `gorm:"not null;default:0"` // 已通知过的最高档位 0/1/2，仅投递成功后推进
	NotifiedAt       int64 `gorm:"not null;default:0"` // 最近一次通知时间（repeat 节流用）

	// 访问控制
	AllowedRoutes string `gorm:"type:text;not null"` // JSON 数组，允许的路由 ID 列表，空=全部

	// 统计
	TotalRequests int64 `gorm:"not null;default:0"`
	LastUsedAt    int64 `gorm:"not null;default:0"`

	CreatedAt int64 `gorm:"autoCreateTime"`
	UpdatedAt int64 `gorm:"autoUpdateTime"`
}

func (AppConfig) TableName() string { return "app_config" }

// NotifyChannel 通知渠道：软配额告警的出站目标。Headers 为自定义请求头的 JSON 对象文本，
// Secret 为飞书/钉钉机器人加签密钥。Last* 记录最近一次投递结果，供管理台判断
// 「告警到底有没有发出去」——投递是旁路的，静默失败只能靠这里暴露。
type NotifyChannel struct {
	ID      int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Name    string `json:"name" gorm:"size:191;not null"`
	Type    string `json:"type" gorm:"size:32;not null;default:'webhook'"` // webhook|feishu|dingtalk|wecom|slack
	URL     string `json:"url" gorm:"size:1024;not null"`
	Secret  string `json:"secret" gorm:"size:512;not null;default:''"`
	Headers string `json:"headers" gorm:"type:text;not null"`
	// Enabled 刻意不带 default 标签：GORM 对带默认值的字段会跳过零值插入，
	// 那样「创建时就关闭渠道」会被静默写成启用。默认启用由 API 层显式赋值。
	Enabled    bool   `json:"enabled" gorm:"not null"`
	LastStatus string `json:"last_status" gorm:"size:32;not null;default:''"` // ok | error
	LastError  string `json:"last_error" gorm:"type:text;not null"`
	LastSentAt int64  `json:"last_sent_at" gorm:"not null;default:0"`
	CreatedAt  int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt  int64  `json:"updated_at" gorm:"autoUpdateTime"`
}

// Notification 站内通知（一条事实记录，管理台与密钥门户共用）。
// 与 NotifyChannel 的分工：NotifyChannel 是「往哪里外发」的配置，这里是「发生了什么」的站内记录。
//
// 告警去重状态刻意不放在本表：表行可由用户删除，若靠「查最近一条同 subject 的通知」判断
// 是否需要再通知，删掉即复活、永远删不干净。去重状态一律落在被监控实体自己的列上
// （virtual_key.notified_level、model.notified_status），本表只存事实。
//
// 已读状态同样不放在本表。同一条事实要给管理台和多把密钥门户看，各自的已读互不影响：
// 一把密钥在门户里标已读，不能把管理台或其他密钥的同一条也标掉。读态落在
// notification_read（audience = "admin" 或 "vk:<id>"）。
type Notification struct {
	ID    int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	Type  string `json:"type" gorm:"size:64;not null;index"` // 见 NotifyType* 常量
	Level string `json:"level" gorm:"size:16;not null;default:'info'"`
	Title string `json:"title" gorm:"size:255;not null"`
	Body  string `json:"body" gorm:"type:text;not null"`
	// Subject 事件主体，"model:12" / "vk:3" / "channel:2"。
	// 谁能看见这条由 subject 决定，见 store.NotificationVisible：
	// vk:* 只给这把密钥的门户和管理台；model:* 给能用到该模型的密钥门户和管理台；
	// 其余（渠道投递失败等）只给管理台。
	Subject   string `json:"subject" gorm:"size:64;not null;default:'';index"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime;index"`
}

// NotificationRead 一条通知对一个受众的已读时刻。
// Audience 取 "admin"（管理台）或 "vk:<id>"（某把密钥的门户）。没有行就是未读。
type NotificationRead struct {
	NotificationID int64  `json:"notification_id" gorm:"primaryKey"`
	Audience       string `json:"audience" gorm:"primaryKey;size:64"`
	ReadAt         int64  `json:"read_at" gorm:"not null"`
}

func (NotificationRead) TableName() string { return "notification_read" }

// 通知级别与类型。Type 是自由字符串，新增事件类型不需要改表。
const (
	NotifyLevelInfo    = "info"
	NotifyLevelWarning = "warning"
	NotifyLevelError   = "error"

	NotifyTypeModelDisabled       = "model.disabled"        // 模型全部密钥被永久禁用
	NotifyTypeModelRecovered      = "model.recovered"       // 从「全禁用」回到可用
	NotifyTypeQuotaWarn           = "quota.warn"            // 虚拟密钥用量跨过预警阈值
	NotifyTypeQuotaExceeded       = "quota.exceeded"        // 虚拟密钥用量用满额度
	NotifyTypeQuotaDeliveryFailed = "quota.delivery_failed" // 配额告警外发渠道投递失败
)

// RequestStatusCanceled 请求终态之一：客户端主动断开（用户手动终止模型调用）。
// 它既非成功也非上游故障：计入 total 但不计 errors、不计熔断、不计费。
const RequestStatusCanceled = "canceled"

// RequestLog 请求日志（统计事实表，只增不改；表结构上不存在任何请求内容字段）。
// Endpoint 记录请求进入的端点类型（completions/messages/responses/embedding/rerank/image/tts/stt/video），
// 在入口创建 pending 行时写入；路由删除后日志仍自包含。
type RequestLog struct {
	ID               int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	CreatedAt        int64   `json:"created_at" gorm:"autoCreateTime;index:idx_rl_time_route,priority:1;index:idx_rl_time_provider,priority:1"`
	Status           string  `json:"status" gorm:"size:32;not null"`
	Endpoint         string  `json:"endpoint" gorm:"size:32;not null;default:''"`
	Route            string  `json:"route" gorm:"size:191;not null;index:idx_rl_route;index:idx_rl_time_route,priority:2"`
	Provider         string  `json:"provider" gorm:"size:191;not null;index:idx_rl_provider;index:idx_rl_time_provider,priority:2"`
	Model            string  `json:"model" gorm:"size:191;not null"`
	KeyID            int64   `json:"key_id" gorm:"not null;default:0;index:idx_rl_key"`
	VKID             int64   `json:"vk_id" gorm:"column:vk_id;not null;default:0;index:idx_rl_vk"`
	RequestID        string  `json:"request_id" gorm:"size:64;not null"`
	ErrorCode        string  `json:"error_code" gorm:"size:64;not null;default:''"`
	IsStream         bool    `json:"is_stream" gorm:"not null;default:false"`
	IsFallback       bool    `json:"is_fallback" gorm:"not null;default:false"`
	TokensEstimated  bool    `json:"tokens_estimated" gorm:"not null;default:false"`
	Retries          int     `json:"retries" gorm:"not null;default:0"`
	PromptTokens     int     `json:"prompt_tokens" gorm:"not null;default:0"`
	CompletionTokens int     `json:"completion_tokens" gorm:"not null;default:0"`
	CachedTokens     int     `json:"cached_tokens" gorm:"not null;default:0"`
	AudioSeconds     float64 `json:"audio_seconds" gorm:"not null;default:0"` // STT 输入音频时长（秒）
	InputChars       int     `json:"input_chars" gorm:"not null;default:0"`   // TTS 输入字符数
	TTFTMs           int64   `json:"ttft_ms" gorm:"not null;default:0"`
	TotalMs          int64   `json:"total_ms" gorm:"not null;default:0"`
	// Tps 流式输出速度（tok/s）= completion_tokens / ((total_ms - ttft_ms)/1000)。
	// 仅流式成功、usage 非估算且生成时长 >= 500ms 时记录，否则为 0。
	Tps       float64 `json:"tps" gorm:"not null;default:0"`
	Cost      float64 `json:"cost" gorm:"not null;default:0"`
	ErrorBody string  `json:"error_body,omitempty" gorm:"type:text"`
}

// ContentLog 内容日志（可选；全局与路由白名单开关均开启时才写入）。
// 覆盖三次往返：客户端入站请求（ClientRequest*，客户端 → OmniGate 原始数据）、
// 出站请求（Request*，OmniGate 协议转换/模型替换/请求头设置之后的最终形态）、
// 上游响应（Response*，上游返回）。头按 "Key: value" 多行文本存储，敏感头值脱敏；
// 重试多次时记录最终落点的那次 attempt。
type ContentLog struct {
	RequestID            string `json:"request_id" gorm:"primaryKey;column:request_id;size:64"`
	Route                string `json:"route" gorm:"size:191;not null"`
	ClientRequestHeaders string `json:"client_request_headers" gorm:"type:text;not null"` // 入站请求头（客户端 → OmniGate，未修改）
	ClientRequestBody    string `json:"client_request_body" gorm:"type:text;not null"`    // 入站请求体（客户端原始提交，未修改）
	RequestURL           string `json:"request_url" gorm:"size:512;not null;default:''"`  // 出站请求完整 URL（OmniGate → 上游，含 path 与 query；query 中的密钥参数值脱敏）
	RequestHeaders       string `json:"request_headers" gorm:"type:text;not null"`        // 出站请求头（OmniGate → 上游）
	RequestBody          string `json:"request_body" gorm:"type:text;not null"`           // 出站请求体（转换后实际发送）
	ResponseHeaders      string `json:"response_headers" gorm:"type:text;not null"`
	ResponseBody         string `json:"response_body" gorm:"type:text;not null"`
	CreatedAt            int64  `json:"created_at" gorm:"autoCreateTime;index"` // 保留期清理按时间扫描
}

// VideoTask 视频生成任务追踪（POST /v1/videos 返回的异步任务）。
// 存储视频 ID → 路由/模型/提供商映射，轮询 GET /v1/videos/{id} 时需要此表定位上游。
type VideoTask struct {
	ID         int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	VideoID    string `json:"video_id" gorm:"size:191;not null;uniqueIndex"` // 上游返回的 video_xxx
	Route      string `json:"route" gorm:"size:191;not null"`
	ModelID    int64  `json:"model_id" gorm:"not null"`
	ProviderID int64  `json:"provider_id" gorm:"not null"`
	KeyID      int64  `json:"key_id" gorm:"not null;default:0"` // 命中的密钥 ID
	CreatedAt  int64  `json:"created_at" gorm:"autoCreateTime"`
}

// RequestAttempt 单次尝试的明细记录（含中间失败与最终成功）。request_log 仍记最终结果与总重试次数，
// attempt 表逐次落盘：失败重试链路可在日志详情里完整回放。
type RequestAttempt struct {
	ID               int64   `json:"id" gorm:"primaryKey;autoIncrement"`
	RequestID        string  `json:"request_id" gorm:"size:64;not null;index:idx_ra_request,priority:1"`
	Attempt          int     `json:"attempt" gorm:"not null;index:idx_ra_request,priority:2"`
	Route            string  `json:"route" gorm:"size:191;not null"`
	Model            string  `json:"model" gorm:"size:191;not null"`
	Provider         string  `json:"provider" gorm:"size:191;not null"`
	KeyID            int64   `json:"key_id" gorm:"not null;default:0"`
	Status           string  `json:"status" gorm:"size:32;not null"`
	HTTPStatus       int     `json:"http_status" gorm:"not null;default:0"`
	ErrorCode        string  `json:"error_code" gorm:"size:64;not null;default:''"`
	ErrorBody        string  `json:"error_body,omitempty" gorm:"type:text"`
	LatencyMs        int64   `json:"latency_ms" gorm:"not null;default:0"`
	TTFTMs           int64   `json:"ttft_ms" gorm:"not null;default:0"`
	Tps              float64 `json:"tps" gorm:"not null;default:0"`
	PromptTokens     int     `json:"prompt_tokens" gorm:"not null;default:0"`
	CompletionTokens int     `json:"completion_tokens" gorm:"not null;default:0"`
	CreatedAt        int64   `json:"created_at" gorm:"autoCreateTime;index"`
}

// RequestLogDaily 请求日志按“天 × 全维度 × 状态”的预聚合表（每行一条 UPSERT）。
// 统计接口优先读这张表：overview/breakdown 从 O(请求数) 降到 O(天×维度组合)。
// p95 用 TTFTB0..9 / TotalB0..9 直方桶反查，避免把全部 ttft_ms / total_ms 拉进 Go 排序。
type RequestLogDaily struct {
	Day              int64   `gorm:"primaryKey;column:day"`
	Route            string  `gorm:"primaryKey;size:191;default:''"`
	Model            string  `gorm:"primaryKey;size:191;default:''"`
	Provider         string  `gorm:"primaryKey;size:191;default:''"`
	Status           string  `gorm:"primaryKey;size:32;default:''"`
	Total            int64   `gorm:"not null;default:0"`
	Success          int64   `gorm:"not null;default:0"`
	Errors           int64   `gorm:"not null;default:0"`
	PromptTokens     int64   `gorm:"not null;default:0"`
	CompletionTokens int64   `gorm:"not null;default:0"`
	CachedTokens     int64   `gorm:"not null;default:0"`
	AudioSeconds     float64 `gorm:"not null;default:0"`
	InputChars       int64   `gorm:"not null;default:0"`
	Cost             float64 `gorm:"not null;default:0"`
	RetriesSum       int64   `gorm:"not null;default:0"`
	TTFTB0           int64   `gorm:"not null;default:0;column:ttftb0"`
	TTFTB1           int64   `gorm:"not null;default:0;column:ttftb1"`
	TTFTB2           int64   `gorm:"not null;default:0;column:ttftb2"`
	TTFTB3           int64   `gorm:"not null;default:0;column:ttftb3"`
	TTFTB4           int64   `gorm:"not null;default:0;column:ttftb4"`
	TTFTB5           int64   `gorm:"not null;default:0;column:ttftb5"`
	TTFTB6           int64   `gorm:"not null;default:0;column:ttftb6"`
	TTFTB7           int64   `gorm:"not null;default:0;column:ttftb7"`
	TTFTB8           int64   `gorm:"not null;default:0;column:ttftb8"`
	TTFTB9           int64   `gorm:"not null;default:0;column:ttftb9"`
	TotalB0          int64   `gorm:"not null;default:0;column:totalb0"`
	TotalB1          int64   `gorm:"not null;default:0;column:totalb1"`
	TotalB2          int64   `gorm:"not null;default:0;column:totalb2"`
	TotalB3          int64   `gorm:"not null;default:0;column:totalb3"`
	TotalB4          int64   `gorm:"not null;default:0;column:totalb4"`
	TotalB5          int64   `gorm:"not null;default:0;column:totalb5"`
	TotalB6          int64   `gorm:"not null;default:0;column:totalb6"`
	TotalB7          int64   `gorm:"not null;default:0;column:totalb7"`
	TotalB8          int64   `gorm:"not null;default:0;column:totalb8"`
	TotalB9          int64   `gorm:"not null;default:0;column:totalb9"`
	TpsB0            int64   `gorm:"not null;default:0;column:tpsb0"`
	TpsB1            int64   `gorm:"not null;default:0;column:tpsb1"`
	TpsB2            int64   `gorm:"not null;default:0;column:tpsb2"`
	TpsB3            int64   `gorm:"not null;default:0;column:tpsb3"`
	TpsB4            int64   `gorm:"not null;default:0;column:tpsb4"`
	TpsB5            int64   `gorm:"not null;default:0;column:tpsb5"`
	TpsB6            int64   `gorm:"not null;default:0;column:tpsb6"`
	TpsB7            int64   `gorm:"not null;default:0;column:tpsb7"`
	TpsB8            int64   `gorm:"not null;default:0;column:tpsb8"`
	TpsB9            int64   `gorm:"not null;default:0;column:tpsb9"`
	UpdatedAt        int64   `gorm:"not null;default:0"`
}

func (RequestLogDaily) TableName() string { return "request_log_daily" }
