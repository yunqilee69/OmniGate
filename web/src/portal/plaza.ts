// 模型广场的视图模型：把只读接口返回的「逻辑路由」与「provider/model 直达」两套结构
// 归一成同一种卡片。价格、占比、用量都只在这里推导，组件只负责渲染。
import { formatCost } from '../utils/format'
import type { PortalDirect, PortalModels as PortalModelsData, PortalRoute, PortalTarget, PortalUsage } from './types'

export type PlazaKind = 'route' | 'direct'

/** 直达模型只给 type（chat/embedding/…），路由给的是 endpoint；两者都归到端点族。 */
const TYPE_ENDPOINT: Record<string, string> = {
  chat: 'completions',
  embedding: 'embedding',
  rerank: 'rerank',
  image: 'image',
  tts: 'tts',
  stt: 'stt',
  video: 'video',
}

export const endpointOfModelType = (type: string) => TYPE_ENDPOINT[type] ?? 'completions'

export interface PlazaPrice {
  billing_mode: string
  input_price: number
  cached_price: number
  output_price: number
  per_call_price: number
  price_currency: string
  /** true=由多个目标按权重加权平均而来（路由卡片），界面需标注口径。 */
  weighted: boolean
  /** true=目标计费模式不一致，加权只在主导模式内进行，卡片要提示存在另一种计费。 */
  mixed: boolean
}

export interface PlazaTarget {
  provider: string
  model: string
  weight: number
  /** 流量占比 0..1（按配置权重推导，权重全 0 时按等权）。 */
  share: number
  type: string
  billing_mode: string
  input_price: number
  cached_price: number
  output_price: number
  per_call_price: number
  price_currency: string
  usage?: PortalUsage
}

export interface PlazaItem {
  /** 列表 key：route-<id> / direct-<provider>/<model>。 */
  key: string
  kind: PlazaKind
  /** 直接作为请求的 model 字段：逻辑路由名，或 provider/model。 */
  name: string
  endpoint: string
  remark: string
  providers: string[]
  targets: PlazaTarget[]
  fallback?: string
  mcpTools?: string[]
  exposedAll?: boolean
  price: PlazaPrice
  /** 该密钥近 30 天的聚合用量；从未调用过为 undefined。 */
  usage?: PortalUsage
}

const EMPTY_PRICE: PlazaPrice = {
  billing_mode: 'token',
  input_price: 0,
  cached_price: 0,
  output_price: 0,
  per_call_price: 0,
  price_currency: 'USD',
  weighted: false,
  mixed: false,
}

/** 多目标加权平均：权重是配置的流量分布，权重全 0 时退化为等权（而不是全算成 0）。 */
function weightedPrice(targets: PlazaTarget[]): PlazaPrice {
  if (targets.length === 0) return EMPTY_PRICE

  const totalWeight = targets.reduce((a, t) => a + Math.max(t.weight, 0), 0)
  const weightOf = (t: PlazaTarget) => (totalWeight > 0 ? Math.max(t.weight, 0) / totalWeight : 1 / targets.length)

  // 计费模式不一致时，加权只对主导模式的目标做（把 token 与按次混在一起平均没有意义），
  // 另加 mixed 让界面说明另一种计费模式的存在。
  const byMode = new Map<string, number>()
  for (const t of targets) byMode.set(t.billing_mode, (byMode.get(t.billing_mode) ?? 0) + weightOf(t))
  const billingMode = [...byMode.entries()].sort((a, b) => b[1] - a[1])[0][0]
  const mixed = byMode.size > 1
  const picked = mixed ? targets.filter((t) => t.billing_mode === billingMode) : targets

  const pickedWeight = picked.reduce((a, t) => a + Math.max(t.weight, 0), 0)
  const shareIn = (t: PlazaTarget) => (pickedWeight > 0 ? Math.max(t.weight, 0) / pickedWeight : 1 / picked.length)
  const avg = (f: (t: PlazaTarget) => number) => picked.reduce((a, t) => a + f(t) * shareIn(t), 0)

  return {
    billing_mode: billingMode,
    input_price: avg((t) => t.input_price),
    cached_price: avg((t) => t.cached_price),
    output_price: avg((t) => t.output_price),
    per_call_price: avg((t) => t.per_call_price),
    price_currency: picked[0].price_currency,
    weighted: targets.length > 1,
    mixed,
  }
}

/** 把各目标的用量按调用量加权汇总成一个「这个模型整体」的口径。 */
function aggregateUsage(targets: PlazaTarget[]): PortalUsage | undefined {
  const withUsage = targets.filter((t) => t.usage && t.usage.total > 0)
  if (withUsage.length === 0) return undefined
  const total = withUsage.reduce((a, t) => a + (t.usage?.total ?? 0), 0)
  if (total === 0) return undefined
  const wAvg = (f: (u: PortalUsage) => number) =>
    withUsage.reduce((a, t) => a + f(t.usage as PortalUsage) * ((t.usage as PortalUsage).total / total), 0)
  return {
    total,
    errors: withUsage.reduce((a, t) => a + (t.usage?.errors ?? 0), 0),
    avg_latency_ms: wAvg((u) => u.avg_latency_ms),
    avg_tps: wAvg((u) => u.avg_tps),
  }
}

function toPlazaTarget(t: PortalTarget, totalWeight: number, fallbackShare: number): PlazaTarget {
  return {
    provider: t.provider_name,
    model: t.model_name,
    weight: t.weight,
    share: totalWeight > 0 ? Math.max(t.weight, 0) / totalWeight : fallbackShare,
    type: t.type,
    billing_mode: t.billing_mode,
    input_price: t.input_price,
    cached_price: t.cached_price,
    output_price: t.output_price,
    per_call_price: t.per_call_price,
    price_currency: t.price_currency,
    usage: t.usage,
  }
}

function routeToItem(r: PortalRoute): PlazaItem {
  const totalWeight = r.targets.reduce((a, t) => a + Math.max(t.weight, 0), 0)
  const targets = r.targets.map((t) => toPlazaTarget(t, totalWeight, r.targets.length ? 1 / r.targets.length : 0))
  return {
    key: `route-${r.id}`,
    kind: 'route',
    name: r.name,
    endpoint: r.endpoint || 'completions',
    remark: r.remark,
    providers: [...new Set(targets.map((t) => t.provider))],
    targets,
    fallback: r.fallback_model_name,
    mcpTools: r.mcp_tools,
    exposedAll: r.exposed_all,
    price: weightedPrice(targets),
    usage: aggregateUsage(targets),
  }
}

function directToItem(d: PortalDirect): PlazaItem {
  const target: PlazaTarget = {
    provider: d.provider_name,
    model: d.model_name,
    weight: 1,
    share: 1,
    type: d.type,
    billing_mode: d.billing_mode,
    input_price: d.input_price,
    cached_price: d.cached_price,
    output_price: d.output_price,
    per_call_price: d.per_call_price,
    price_currency: d.price_currency,
    usage: d.usage,
  }
  return {
    key: `direct-${d.id}`,
    kind: 'direct',
    name: d.id,
    endpoint: endpointOfModelType(d.type),
    remark: '',
    providers: [d.provider_name],
    targets: [target],
    price: weightedPrice([target]),
    usage: d.usage,
  }
}

/** 路由在前、直达在后：路由是本网关的推荐入口，直达是补充。 */
export function toPlazaItems(data: PortalModelsData | null): PlazaItem[] {
  if (!data) return []
  return [...(data.routes ?? []).map(routeToItem), ...(data.direct ?? []).map(directToItem)]
}

/** 卡片/弹窗共用的价格文案。mcp 路由没有单价，由调用方单独说明。 */
export function priceText(p: PlazaPrice): string {
  if (p.billing_mode === 'per_call') return `${formatCost(p.per_call_price)} / 次`
  const parts = [`输入 ${formatCost(p.input_price)}/M`]
  if (p.cached_price > 0) parts.push(`缓存 ${formatCost(p.cached_price)}/M`)
  parts.push(`输出 ${formatCost(p.output_price)}/M`)
  return parts.join(' · ')
}

/**
 * MCP 路由的工具数量口径。exposed_all 只是「没配白名单」，数量来自后端已同步的工具清单，
 * 后端还没探测过时是 0——写成「0 个工具（全部）」自相矛盾，所以两种来源分开讲。
 */
export function mcpToolCountText(item: PlazaItem): string {
  const n = item.mcpTools?.length ?? 0
  if (n === 0) return item.exposedAll ? '全部工具（清单待同步）' : '未暴露任何工具'
  return `${n} 个工具${item.exposedAll ? '（全部）' : ''}`
}

/** 详情弹窗里的工具清单：exposed_all 时列出的是后端同步来的工具名，不是配置的白名单。 */
export function mcpToolsText(item: PlazaItem): string {
  const names = item.mcpTools ?? []
  if (names.length === 0) return item.exposedAll ? '全部工具（清单尚未同步）' : '未暴露任何工具'
  return item.exposedAll ? `全部工具：${names.join('、')}` : names.join('、')
}

/** provider 头像底色：名字哈希到一个固定调色板，同一提供商跨页面同色。 */
const AVATAR_COLORS = ['#0070f3', '#7928ca', '#f5a623', '#ee0000', '#17c964', '#0a72ef', '#ff0080', '#8f8f8f']
export function avatarColor(name: string): string {
  let h = 0
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0
  return AVATAR_COLORS[h % AVATAR_COLORS.length]
}
