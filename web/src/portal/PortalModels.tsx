import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Card, Col, Empty, Input, Row, Spin, Typography, message } from 'antd'
import { ReloadOutlined, SearchOutlined } from '@ant-design/icons'
import { endpointLabel } from '../constants/endpoints'
import ModelCard from './PlazaCard'
import PortalModelDetail from './PortalModelDetail'
import { portalApi } from './portalApi'
import { toPlazaItems, type PlazaItem } from './plaza'
import type { PortalModels as PortalModelsData } from './types'

const ALL = '' // 提供商/端点筛选的「全部」哨兵值

/** 筛选侧栏的一行：名称 + 数量，选中态用左侧墨色竖条 + 浅底区分。 */
function FilterRow({ label, count, active, onClick }: { label: string; count: number; active: boolean; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      style={{
        display: 'flex',
        alignItems: 'center',
        gap: 8,
        width: '100%',
        padding: '6px 8px',
        border: 'none',
        borderRadius: 6,
        background: active ? '#f2f2f2' : 'transparent',
        color: active ? '#171717' : '#4d4d4d',
        fontWeight: active ? 500 : 400,
        fontSize: 13,
        cursor: 'pointer',
        textAlign: 'left',
      }}
    >
      <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{label}</span>
      <span style={{ fontSize: 12, color: '#8f8f8f' }}>{count}</span>
    </button>
  )
}

// 模型广场：把「模型与路由」整理成统一的卡片视图——逻辑路由与 provider/model 直达都是
// 一张卡，支持按提供商/端点筛选与名称搜索，点开是详情弹窗（占比、用量、curl、一键测试）。
export default function PortalModels() {
  const [data, setData] = useState<PortalModelsData | null>(null)
  const [loading, setLoading] = useState(true)
  const [query, setQuery] = useState('')
  const [provider, setProvider] = useState(ALL)
  const [endpoint, setEndpoint] = useState(ALL)
  const [selected, setSelected] = useState<PlazaItem | null>(null)

  const load = () => {
    setLoading(true)
    portalApi<PortalModelsData>('GET', '/portal/api/models')
      .then(setData)
      .catch((e: any) => message.error(e.message))
      .finally(() => setLoading(false))
  }
  useEffect(load, [])

  // MCP 路由有独立菜单，广场只放模型与其余路由，避免同一条路由出现在两处。
  const items = useMemo(() => toPlazaItems(data).filter((it) => it.endpoint !== 'mcp'), [data])

  const providerCounts = useMemo(() => {
    const m = new Map<string, number>()
    for (const it of items) for (const p of it.providers) m.set(p, (m.get(p) ?? 0) + 1)
    return [...m.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  }, [items])

  const endpointCounts = useMemo(() => {
    const m = new Map<string, number>()
    for (const it of items) m.set(it.endpoint, (m.get(it.endpoint) ?? 0) + 1)
    return [...m.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  }, [items])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return items.filter((it) => {
      if (provider !== ALL && !it.providers.includes(provider)) return false
      if (endpoint !== ALL && it.endpoint !== endpoint) return false
      if (!q) return true
      const hay = [it.name, it.remark, ...it.providers, ...it.targets.map((t) => t.model)].join(' ').toLowerCase()
      return hay.includes(q)
    })
  }, [items, provider, endpoint, query])

  const routeCount = items.filter((i) => i.kind === 'route').length
  const reset = () => {
    setProvider(ALL)
    setEndpoint(ALL)
    setQuery('')
  }
  const dirty = provider !== ALL || endpoint !== ALL || query !== ''

  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'flex-end', justifyContent: 'space-between', gap: 16, marginBottom: 16 }}>
        <div>
          <Typography.Title level={4} style={{ margin: 0 }}>
            模型广场
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            本密钥当前可调用 {items.length} 个模型，其中 {routeCount} 条路由、{items.length - routeCount} 个模型。
            价格为上游计费单价，路由价格按各目标流量权重加权平均。
          </Typography.Text>
        </div>
        <Button icon={<ReloadOutlined />} loading={loading} onClick={load}>
          刷新
        </Button>
      </div>

      {data?.restricted && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          message="本密钥被限定在部分路由"
          description="这里只列出允许调用的路由。被限定时不能直接使用 provider/model 形式的模型名。"
        />
      )}

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={7} xl={5}>
          <Card
            title="筛选"
            size="small"
            extra={
              <Button type="link" size="small" disabled={!dirty} onClick={reset}>
                重置
              </Button>
            }
            styles={{ body: { padding: 12 } }}
          >
            <Input
              allowClear
              prefix={<SearchOutlined style={{ color: '#8f8f8f' }} />}
              placeholder="搜索模型、提供商或说明"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              style={{ marginBottom: 12 }}
            />
            <div className="eyebrow" style={{ marginBottom: 4 }}>
              提供商
            </div>
            <div style={{ marginBottom: 12 }}>
              <FilterRow label="全部提供商" count={items.length} active={provider === ALL} onClick={() => setProvider(ALL)} />
              {providerCounts.map(([name, n]) => (
                <FilterRow key={name} label={name} count={n} active={provider === name} onClick={() => setProvider(name)} />
              ))}
            </div>
            <div className="eyebrow" style={{ marginBottom: 4 }}>
              端点类型
            </div>
            <FilterRow label="全部类型" count={items.length} active={endpoint === ALL} onClick={() => setEndpoint(ALL)} />
            {endpointCounts.map(([ep, n]) => (
              <FilterRow key={ep} label={`${endpointLabel(ep)}（${ep}）`} count={n} active={endpoint === ep} onClick={() => setEndpoint(ep)} />
            ))}
          </Card>
        </Col>

        <Col xs={24} lg={17} xl={19}>
          <div style={{ display: 'flex', alignItems: 'center', marginBottom: 12 }}>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {dirty ? `筛选出 ${filtered.length} 个模型` : `${items.length} 个模型`}
            </Typography.Text>
          </div>
          <Spin spinning={loading}>
            {filtered.length === 0 ? (
              <Card>
                <Empty
                  description={items.length === 0 ? '暂无可调用的模型' : '没有符合筛选条件的模型'}
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                />
              </Card>
            ) : (
              <Row gutter={[16, 16]}>
                {filtered.map((it) => (
                  <Col key={it.key} xs={24} sm={12} xl={8} xxl={6}>
                    <ModelCard item={it} onOpen={() => setSelected(it)} />
                  </Col>
                ))}
              </Row>
            )}
          </Spin>
        </Col>
      </Row>

      <PortalModelDetail item={selected} onClose={() => setSelected(null)} />
    </div>
  )
}
