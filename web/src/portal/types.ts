// 门户（只读面）的响应类型，与 internal/api/portal.go 的输出一一对应。

export interface PortalKeyInfo {
  id: number
  key_value: string // 脱敏值（前 12 位 + ...）
  name: string
  status: string
  rph_limit: number
  concurrency_limit: number
  daily_budget: number
  daily_used: number
  monthly_budget: number
  monthly_used: number
  /** 当前告警来自哪个窗口：'' 未触发 / 'day' / 'month'。 */
  alert_window: string
  // 不限路由时后端返回 null（不是空数组）：null/[] 都表示不限制。
  allowed_routes: string[] | null
  // true=白名单存的是一个无法解析的值，此时 allowed_routes 为空但**不代表不限路由**：
  // /v1 会拒绝该密钥的全部路由，页面必须显式提示，不能显示成「全部路由」。
  allowed_routes_invalid?: boolean
  total_requests: number
  last_used_at: number
  created_at: number
  updated_at: number
  warn_threshold_pct: number
  effective_warn_pct: number
  notified_level: number
  alert_level: number
}

/** 计费信息：billing_mode=token 看三档每百万 token 单价，per_call 看每次调用价。 */
export interface PortalPrice {
  billing_mode: string
  input_price: number
  cached_price: number
  output_price: number
  per_call_price: number
  price_currency: string
}

/** 该密钥近 30 天、按 provider/model 聚合的真实用量（从未调用过为 null）。 */
export interface PortalUsage {
  total: number
  errors: number
  avg_latency_ms: number
  avg_tps: number
}

export interface PortalTarget extends PortalPrice {
  model_name: string
  provider_name: string
  weight: number
  type: string
  usage?: PortalUsage
  /** 派生健康态：active 可用 / cooldown 冷却 / disabled 禁用。只读。 */
  status: string
}

/** MCP 路由上该密钥能调用的一个工具。白名单有、快照还没同步到时只有 name。 */
export interface PortalMcpTool {
  name: string
  description?: string
  input_schema?: Record<string, unknown>
}

export interface PortalRoute {
  id: number
  name: string
  endpoint: string
  remark: string
  fallback_model_name?: string
  targets: PortalTarget[]
  mcp_tools?: PortalMcpTool[]
  exposed_all?: boolean
}

/** provider/model 直达模型，直接把 id 作为请求的 model 字段。 */
export interface PortalDirect extends PortalPrice {
  id: string
  provider_name: string
  model_name: string
  type: string
  usage?: PortalUsage
  /** 与路由目标同一套派生健康态。 */
  status: string
}

export interface PortalModels {
  routes: PortalRoute[]
  direct: PortalDirect[]
  /** true=密钥被限定在部分路由；此时直达模型不可用，direct 恒为空。 */
  restricted: boolean
}

export interface PortalLog {
  id: number
  created_at: number
  status: string
  endpoint: string
  route: string
  provider: string
  model: string
  request_id: string
  error_code: string
  is_stream: boolean
  is_fallback: boolean
  retries: number
  prompt_tokens: number
  completion_tokens: number
  cached_tokens: number
  ttft_ms: number
  total_ms: number
  tps: number
  cost: number
  error_body?: string
}
