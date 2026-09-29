// 模型广场的视图模型：把只读接口返回的「逻辑路由」与「provider/model 直达」两套结构
// 归一成同一种卡片。价格、占比、用量都只在这里推导，组件只负责渲染。
import { formatCost } from '../utils/format'
import type { PortalDirect, PortalMcpTool, PortalModels as PortalModelsData, PortalRoute, PortalTarget, PortalUsage } from './types'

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
  /** 派生健康态：active / cooldown / disabled。 */
  status: string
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
  mcpTools?: PortalMcpTool[]
  exposedAll?: boolean
  price: PlazaPrice
  /** 该密钥近 30 天的聚合用量；从未调用过为 undefined。 */
  usage?: PortalUsage
  /**
   * 卡片整体状态。路由：有任一目标可用即 active，否则全部冷却才 cooldown，其余 disabled；
   * MCP 路由没有物理模型，恒为 active。直达：就是该模型自己的状态。
   */
  status: string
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
    status: t.status || 'active',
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
    // MCP 没有物理模型，谈不上熔断；模型路由按目标归并，有一个能用整条路由就能用。
    status: r.endpoint === 'mcp' ? 'active' : aggregateStatus(targets),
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
    status: d.status || 'active',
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
    status: target.status,
  }
}

/** 路由在前、直达在后：路由是本网关的推荐入口，直达是补充。 */
export function toPlazaItems(data: PortalModelsData | null): PlazaItem[] {
  if (!data) return []
  return [...(data.routes ?? []).map(routeToItem), ...(data.direct ?? []).map(directToItem)]
}

/**
 * 路由卡片的整体状态：有一个目标可用，请求就能落到它上面，所以整卡是可用；
 * 全部冷却才算冷却中；没有目标、或剩下的都是禁用，算被禁用。
 */
export function aggregateStatus(targets: { status: string }[]): string {
  if (targets.length === 0) return 'disabled'
  if (targets.some((t) => t.status === 'active' || !t.status)) return 'active'
  if (targets.every((t) => t.status === 'cooldown')) return 'cooldown'
  return 'disabled'
}

export const STATUS_LABEL: Record<string, string> = {
  active: '可用',
  cooldown: '冷却',
  disabled: '禁用',
}

export function statusLabel(status: string): string {
  return STATUS_LABEL[status] ?? STATUS_LABEL.disabled
}

/**
 * 卡片/弹窗共用的价格文案。mcp 路由没有单价，由调用方单独说明。
 * 缓存价始终带上：0 或负数在计费侧回退成输入价，写成 $0 会让人以为缓存免费。
 */
export function priceText(p: Pick<PlazaPrice, 'billing_mode' | 'input_price' | 'cached_price' | 'output_price' | 'per_call_price'>): string {
  if (p.billing_mode === 'per_call') return `${formatCost(p.per_call_price)} / 次`
  const cache = p.cached_price > 0 ? `${formatCost(p.cached_price)}/M` : '按输入价'
  return [`输入 ${formatCost(p.input_price)}/M`, `缓存 ${cache}`, `输出 ${formatCost(p.output_price)}/M`].join(' · ')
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

/** provider 头像底色：名字哈希到一个固定调色板，同一提供商跨页面同色。 */
const AVATAR_COLORS = ['#0070f3', '#7928ca', '#f5a623', '#ee0000', '#17c964', '#0a72ef', '#ff0080', '#8f8f8f']
export function avatarColor(name: string): string {
  let h = 0
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0
  return AVATAR_COLORS[h % AVATAR_COLORS.length]
}
