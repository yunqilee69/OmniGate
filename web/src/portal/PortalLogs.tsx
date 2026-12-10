import { useEffect, useMemo, useState } from 'react'
import { Space, Table, Select, Button, DatePicker, message } from 'antd'
import dayjs, { Dayjs } from 'dayjs'
import StatusTag from '../components/StatusTag'
import { endpointLabel } from '../constants/endpoints'
import { formatCost } from '../utils/format'
import { portalApi } from './portalApi'
import type { PortalLog } from './types'

const statusTag = (s: string) => {
  if (s === 'success') return <StatusTag tone="ok">成功</StatusTag>
  if (s === 'client_error') return <StatusTag tone="mute">客户端错误</StatusTag>
  if (s === 'canceled') return <StatusTag tone="mute">已取消</StatusTag>
  if (s === 'cooldown') return <StatusTag tone="warn">冷却</StatusTag>
  return <StatusTag tone="error">错误</StatusTag>
}

// 该密钥自己的请求日志（只读，仅元数据）。无上游密钥列、无内容捕获入口。
export default function PortalLogs() {
  const [items, setItems] = useState<PortalLog[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [status, setStatus] = useState<string | undefined>()
  // route 存的是调用方传入的 model 字段：逻辑路由名，或 provider/model 直达 id。
  const [route, setRoute] = useState<string | undefined>()
  const [provider, setProvider] = useState<string | undefined>()
  // null = 未手动圈定范围，默认「最近 7 天（含今天）」；每次 load 动态计算，刷新能看到最新日志。
  const [range, setRange] = useState<[Dayjs, Dayjs] | null>(null)
  const [routes, setRoutes] = useState<string[]>([])
  const [providers, setProviders] = useState<string[]>([])

  // 下拉只列这把密钥自己日志里出现过的值：改名或下线后的路由，历史记录仍能筛到。
  useEffect(() => {
    portalApi<{ routes: string[]; providers: string[] }>('GET', '/portal/api/logs/filters')
      .then((data) => {
        setRoutes(data.routes ?? [])
        setProviders(data.providers ?? [])
      })
      .catch(() => {})
  }, [])

  const routeOptions = useMemo(() => routes.map((v) => ({ value: v, label: v })), [routes])
  const providerOptions = useMemo(() => providers.map((v) => ({ value: v, label: v })), [providers])

  const load = async (p = page) => {
    const [start, end] = range ?? [dayjs().subtract(6, 'day'), dayjs()]
    const q = new URLSearchParams({
      from: String(start.startOf('day').unix()),
      to: String(end.endOf('day').unix()),
      page: String(p),
      size: '50',
    })
    if (status) q.set('status', status)
    if (route) q.set('route', route)
    if (provider) q.set('provider', provider)
    try {
      const res = await portalApi<{ total: number; items: PortalLog[] }>('GET', `/portal/api/logs?${q.toString()}`)
      setItems(res.items)
      setTotal(res.total)
    } catch (e: any) {
      message.error(e.message)
    }
  }
  useEffect(() => { setPage(1); load(1) }, [status, route, provider, range])

  return (
    <div>
      <Space style={{ marginBottom: 16 }} wrap>
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="模型 / 路由"
          style={{ width: 220 }}
          value={route}
          onChange={setRoute}
          options={routeOptions}
        />
        <Select
          allowClear
          showSearch
          optionFilterProp="label"
          placeholder="提供商"
          style={{ width: 150 }}
          value={provider}
          onChange={setProvider}
          options={providerOptions}
        />
        <Select
          allowClear
          placeholder="状态"
          style={{ width: 140 }}
          value={status}
          onChange={setStatus}
          options={[
            { value: 'success', label: '成功' },
            { value: 'error', label: '错误' },
            { value: 'client_error', label: '客户端错误' },
            { value: 'canceled', label: '已取消' },
          ]}
        />
        <DatePicker.RangePicker
          value={range ?? [dayjs().subtract(6, 'day'), dayjs()]}
          onChange={(v) => setRange(v?.[0] && v[1] ? [v[0], v[1]] : null)}
        />
        <Button onClick={() => load()}>刷新</Button>
      </Space>
      <Table<PortalLog>
        rowKey="id"
        dataSource={items}
        size="small"
        tableLayout="fixed"
        scroll={{ x: 1400 }}
        rowClassName={(l) => (l.status === 'error' ? 'log-row-error' : '')}
        expandable={{
          rowExpandable: (l) => !!l.error_body,
          expandedRowRender: (l) => (
            <pre style={{ margin: 0, whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12 }}>{l.error_body}</pre>
          ),
        }}
        pagination={{
          current: page,
          total,
          pageSize: 50,
          onChange: (p) => { setPage(p); load(p) },
          showTotal: (t) => `共 ${t} 条`,
        }}
      >
        <Table.Column title="时间" dataIndex="created_at" width={150} fixed="left" render={(v) => dayjs(v * 1000).format('MM-DD HH:mm:ss')} />
        <Table.Column title="路由" dataIndex="route" width={110} render={(v) => <code>{v}</code>} />
        <Table.Column title="类型" dataIndex="endpoint" width={110} render={(v) => endpointLabel(v)} />
        <Table.Column title="提供商/模型" dataIndex="model" width={200} ellipsis render={(_, l) => (l.provider ? `${l.provider}/${l.model}` : l.model)} />
        <Table.Column title="状态" dataIndex="status" width={100} render={(_, l) => statusTag(l.status)} />
        <Table.Column title="错误码" dataIndex="error_code" width={110} />
        <Table.Column
          title="Tokens"
          width={88}
          render={(_, l) => (
            <div style={{ lineHeight: '18px', color: '#666' }}>
              <div>↑ {l.prompt_tokens}</div>
              <div>↓ {l.completion_tokens}</div>
            </div>
          )}
        />
        <Table.Column
          title="首字/总耗时"
          width={120}
          render={(_, l) => (
            <div style={{ lineHeight: '18px', color: '#666' }}>
              <div>{l.ttft_ms}ms</div>
              <div style={{ color: '#8f8f8f' }}>{l.total_ms}ms</div>
            </div>
          )}
        />
        <Table.Column title="速度" width={118} render={(_, l) => (l.tps > 0 ? <code style={{ whiteSpace: 'nowrap' }}>{l.tps.toFixed(1)} tok/s</code> : <span style={{ color: '#8f8f8f' }}>-</span>)} />
        <Table.Column title="费用" dataIndex="cost" width={90} render={(v) => formatCost(Number(v))} />
        <Table.Column title="重试" dataIndex="retries" width={60} />
      </Table>
    </div>
  )
}
