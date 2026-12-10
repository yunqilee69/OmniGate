import { useEffect, useRef, useState } from 'react'
import { Alert, Card, Col, Empty, Row, Segmented, Space, Statistic, Table, Tag, Tooltip, Button, message } from 'antd'
import { Link } from 'react-router-dom'
import dayjs from 'dayjs'
import { api } from '../api'
import Chart from '../components/Chart'
import StatusTag from '../components/StatusTag'
import { ModelDimCell, modelDimRowKey } from '../helpers/modelDim'
import { formatNumber, formatCost } from '../utils/format'

interface Overview {
  total: number
  success: number
  errors: number
  /** 客户端主动取消（用户终止调用）：计入 total，但不计错误、不进成功率分母。 */
  canceled: number
  success_rate: number
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  cache_hit_rate: number
  cost: number
}

interface KeyStats {
  total: number
  active: number
  cooldown: number
  disabled: number
}

interface HealthModel {
  id: number
  name: string
  provider: string
  status: string
  fail_count: number
  cooldown_until: number
  disable_reason: string
  last_error: string
  key_stats?: KeyStats
}

interface TopModelRow {
  dim: string
  /** 仅「未选中模型」的行非空：provider/model 都是空串，值为按路由拆开回传的路由名。 */
  unresolved_route?: string
  total: number
  success: number
  prompt_tokens: number
  completion_tokens: number
  cost: number
  avg_tps: number
}

// 流量图单个小时桶：timeseries 接口按 epoch 小时分桶返回
interface FlowPoint {
  bucket: number
  success: number
  errors: number
  total_tokens: number
}

// 虚拟密钥的配额情况：alert_level 由后端按日/月窗口实时推导（0 正常 1 预警 2 超限），
// alert_window 指出是哪个窗口触发的。
interface QuotaRow {
  id: number
  name: string
  daily_budget: number
  daily_used: number
  monthly_budget: number
  monthly_used: number
  alert_level: number
  alert_window: string
}

// quotaRatio 告警排序用：取触发窗口的用量占比，没有限额的窗口不参与。
function quotaRatio(v: QuotaRow): number {
  const day = v.daily_budget > 0 ? v.daily_used / v.daily_budget : 0
  const month = v.monthly_budget > 0 ? v.monthly_used / v.monthly_budget : 0
  return Math.max(day, month)
}

function quotaText(v: QuotaRow): string {
  const window = v.alert_window === 'month'
    ? { label: '本月', used: v.monthly_used, budget: v.monthly_budget }
    : { label: '今日', used: v.daily_used, budget: v.daily_budget }
  const pct = window.budget > 0 ? `（${((window.used / window.budget) * 100).toFixed(1)}%）` : ''
  return ` ${window.label}已用 ${formatCost(window.used)} / ${formatCost(window.budget)}${pct}`
}

const modelStatusTag = (m: HealthModel) => {
  if (m.status === 'active') return <StatusTag tone="ok">正常</StatusTag>
  if (m.status === 'cooldown') {
    const remain = m.cooldown_until - Math.floor(Date.now() / 1000)
    return <StatusTag tone="warn">限流冷却{remain > 0 ? ` ${remain}s` : ''}</StatusTag>
  }
  return <Tooltip title={m.disable_reason}><StatusTag tone="error">不可用</StatusTag></Tooltip>
}

// 水平柱图：按总 Tokens 倒序自上而下，每条标注调用次数与总 Tokens
function topChartOption(rows: TopModelRow[]) {
  const reversed = [...rows].reverse()
  const yData = reversed.map((r) => r.dim)
  const sData = reversed.map((r) => ({
    value: r.prompt_tokens + r.completion_tokens,
    modelName: r.dim,
    count: r.total,
    tokens: r.prompt_tokens + r.completion_tokens,
  }))
  return {
    tooltip: {
      trigger: 'axis',
      axisPointer: { type: 'shadow' },
      formatter: (params: any) => {
        const p = params[0]
        return `${p.data.modelName}<br/>调用次数：${p.data.count}<br/>总 Tokens：${p.data.tokens}`
      },
    },
    grid: { left: 120, right: 100, top: 16, bottom: 20 },
    xAxis: { type: 'value', name: '总 Tokens' },
    yAxis: { type: 'category', data: yData, axisTick: { show: false } },
    series: [{
      type: 'bar',
      data: sData,
      itemStyle: { color: '#171717' },
      label: {
        show: true,
        position: 'right',
        formatter: (p: any) => `${p.data.count}次 / ${p.data.tokens}tok`,
        color: '#4d4d4d',
      },
    }],
  }
}

export default function Dashboard() {
  const [ov, setOv] = useState<Overview | null>(null)
  const [series, setSeries] = useState<any[]>([])
  const [models, setModels] = useState<HealthModel[]>([])
  const [vkStats, setVkStats] = useState<any[]>([])
  const [topModels, setTopModels] = useState<TopModelRow[]>([])
  const [quotaAlerts, setQuotaAlerts] = useState<QuotaRow[]>([])
  const [now, setNow] = useState(Math.floor(Date.now() / 1000))
  const [rangeMode, setRangeMode] = useState<'today' | '24h'>('today')
  const rangeRef = useRef(rangeMode)
  rangeRef.current = rangeMode

  const load = async () => {
    // today=自然日（本地 0 点起）；24h=最近 24 小时滚动窗口
    const endSec = Math.floor(Date.now() / 1000)
    const from = rangeRef.current === 'today' ? dayjs().startOf('day').unix() : endSec - 24 * 3600
    const to = rangeRef.current === 'today' ? dayjs().endOf('day').unix() : endSec
    try {
      const [o, ts, h, top, vk, vks] = await Promise.all([
        api('GET', `/api/stats/overview?from=${from}&to=${to}`),
        api('GET', `/api/stats/timeseries?from=${from}&to=${to}&bucket=1h`),
        api('GET', '/api/health'),
        api('GET', `/api/stats/breakdown?dim=model&from=${from}&to=${to}`),
        api('GET', `/api/stats/vk?from=${from}&to=${to}`),
        api<QuotaRow[]>('GET', '/api/virtual-keys'),
      ])
      setOv(o)
      setSeries(ts.points ?? [])
      setModels(h.models ?? [])
      setNow(h.now ?? Math.floor(Date.now() / 1000))
      const sorted = [...(top ?? [])].sort(
        (a, b) => (b.prompt_tokens + b.completion_tokens) - (a.prompt_tokens + a.completion_tokens),
      ).slice(0, 10)
      setTopModels(sorted)
      setVkStats(vk ?? [])
      // 配额告警只看当前快照，不随时间窗切换（派生档位由后端按用量实时算出）
      setQuotaAlerts(
        (vks ?? [])
          .filter((v) => (v.alert_level ?? 0) > 0)
          .sort((a, b) => (b.alert_level - a.alert_level) || quotaRatio(b) - quotaRatio(a)),
      )
    } catch (e: any) {
      message.error(e.message)
    }
  }
  useEffect(() => { load() }, [])
  useEffect(() => {
    const t = setInterval(load, 10000)
    return () => clearInterval(t)
  }, [])
  useEffect(() => { load() }, [rangeMode])

  // 固定整点桶（后端按 epoch 小时分桶，这里对齐同样的 key）：today=今日 0 点起，
  // 24h=最近 24 个整点。缺失小时补 0（柱图保留空柱，不省略 x 轴）。
  const epochHour = Math.floor(now / 3600) * 3600
  const bucketTs: number[] = []
  if (rangeMode === 'today') {
    const dayStart = Math.floor(dayjs(now * 1000).startOf('day').unix() / 3600) * 3600
    for (let t = dayStart; t <= epochHour; t += 3600) bucketTs.push(t)
  } else {
    for (let i = 23; i >= 0; i--) bucketTs.push(epochHour - i * 3600)
  }
  const bucketMap: Record<number, FlowPoint> = {}
  for (const p of series) bucketMap[p.bucket] = p
  const chartOption = {
    tooltip: { trigger: 'axis' },
    legend: { data: ['成功请求', '失败请求', '总 Tokens'] },
    grid: { left: 50, right: 70, bottom: 30 },
    xAxis: { type: 'category', data: bucketTs.map((t) => dayjs(t * 1000).format(rangeMode === 'today' ? 'HH:00' : 'MM-DD HH:00')) },
    yAxis: [
      { type: 'value', name: '请求数' },
      { type: 'value', name: '总 Tokens' },
    ],
    series: [
      // 成功/失败堆叠成一根柱：成功绿 / 失败红（降饱和，红与全站错误色一致），失败段叠在成功上方
      { name: '成功请求', type: 'bar', stack: 'requests', yAxisIndex: 0, data: bucketTs.map((t) => bucketMap[t]?.success ?? 0), itemStyle: { color: '#5da43a' } },
      { name: '失败请求', type: 'bar', stack: 'requests', yAxisIndex: 0, data: bucketTs.map((t) => bucketMap[t]?.errors ?? 0), itemStyle: { color: '#c12d2d' } },
      { name: '总 Tokens', type: 'bar', yAxisIndex: 1, data: bucketTs.map((t) => bucketMap[t]?.total_tokens ?? 0), itemStyle: { color: '#69b1ff' } },
    ],
  }
  const rangeLabel = rangeMode === 'today' ? '今日' : '最近 24 小时'

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 12, marginBottom: 8 }}>
        <Segmented
          value={rangeMode}
          onChange={(v) => setRangeMode(v as 'today' | '24h')}
          options={[
            { label: '今天', value: 'today' },
            { label: '最近 24 小时', value: '24h' },
          ]}
        />
      </div>
      {quotaAlerts.length > 0 && (
        <Alert
          type={quotaAlerts.some((v) => v.alert_level === 2) ? 'error' : 'warning'}
          showIcon
          style={{ marginBottom: 16 }}
          message={`${quotaAlerts.length} 个虚拟密钥的配额需要关注`}
          description={
            <Space direction="vertical" size={2}>
              {quotaAlerts.map((v) => (
                <span key={v.id}>
                  <Tag color={v.alert_level === 2 ? 'red' : 'orange'}>
                    {v.alert_level === 2 ? '已超限' : '预警'}
                  </Tag>
                  <strong>{v.name}</strong>
                  {quotaText(v)}
                  {v.alert_level === 2 && '，后续请求已返回 402'}
                </span>
              ))}
            </Space>
          }
          action={
            <Link to="/keys">
              <Button size="small">查看虚拟密钥</Button>
            </Link>
          }
        />
      )}
      <Row gutter={[16, 16]}>
        <Col flex="1 1 0">
          <div style={{ background: '#eaf4ff', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="总调用次数"
              value={ov?.total ?? 0}
              formatter={(v) => (
                <span style={{ display: 'inline-flex', alignItems: 'baseline', gap: 12 }}>
                  <span>{formatNumber(+v)}</span>
                  <span style={{ fontSize: 12, color: '#4d4d4d', fontWeight: 400 }}>
                    成功: {formatNumber(ov?.success ?? 0)} 次
                    {(ov?.canceled ?? 0) > 0 ? ` · 已取消: ${formatNumber(ov?.canceled ?? 0)} 次` : ''}
                  </span>
                </span>
              )}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#f0fbe8', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="费用"
              value={ov?.cost ?? 0}
              formatter={(v) => formatCost(+v)}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#f4f0ff', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="总 Tokens"
              value={ov?.total_tokens ?? 0}
              formatter={(v) => formatNumber(+v)}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#e8fbf4', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="输入 Tokens"
              value={ov?.prompt_tokens ?? 0}
              formatter={(v) => formatNumber(+v)}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#fff4e6', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="输出 Tokens"
              value={ov?.completion_tokens ?? 0}
              formatter={(v) => formatNumber(+v)}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#e6f7ff', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="缓存命中率"
              value={ov?.cache_hit_rate ?? 0}
              formatter={(v) => `${(+v * 100).toFixed(1)}%`}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
      </Row>
      <Card title={`${rangeLabel}流量`} style={{ marginTop: 16 }}>
        <Chart option={chartOption} height={280} />
      </Card>
      <Card title="虚拟密钥调用分布" style={{ marginTop: 16 }}>
        {vkStats.length === 0 ? (
          <Empty description={`${rangeLabel}暂无虚拟密钥调用`} image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : (
          <Chart
            option={{
              tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
              grid: { left: 120, right: 50, bottom: 30 },
              xAxis: { type: 'value', name: '调用次数' },
              yAxis: { 
                type: 'category', 
                data: vkStats.map(v => v.vk_name || `VK-${v.vk_id}`),
                axisLabel: { interval: 0 }
              },
              series: [
                {
                  type: 'bar',
                  data: vkStats.map(v => v.requests),
                  itemStyle: { color: '#4FD1C5' },
                  label: { show: true, position: 'right', formatter: '{c}' }
                }
              ]
            }}
            height={Math.max(200, vkStats.length * 40)}
          />
        )}
      </Card>
      <Card title="模型调用详情" style={{ marginTop: 16 }}>
        {topModels.length === 0 ? (
          <Empty description={`${rangeLabel}暂无调用`} image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : (
          <Table<TopModelRow>
            rowKey={modelDimRowKey}
            dataSource={topModels}
            size="small"
            pagination={false}
            tableLayout="fixed"
            rowClassName={() => 'log-row-clean'}
          >
            <Table.Column title="提供商/模型" width={220} ellipsis={{ showTitle: false }} render={(_, r: TopModelRow) => <ModelDimCell item={r} />} />
            <Table.Column title="请求数" dataIndex="total" width={90} sorter={(a, b) => a.total - b.total} render={(v) => formatNumber(+v)} />
            <Table.Column title="平均 Tokens" width={120} sorter={(a, b) => ((b.prompt_tokens + b.completion_tokens) / Math.max(b.total, 1)) - ((a.prompt_tokens + a.completion_tokens) / Math.max(a.total, 1))} render={(_, r) => formatNumber(Math.round((r.prompt_tokens + r.completion_tokens) / Math.max(r.total, 1)))} />
            <Table.Column title="总 Tokens" width={120} sorter={(a, b) => (b.prompt_tokens + b.completion_tokens) - (a.prompt_tokens + a.completion_tokens)} render={(_, r) => formatNumber(r.prompt_tokens + r.completion_tokens)} />
            <Table.Column title="输入 Tokens" dataIndex="prompt_tokens" width={110} sorter={(a, b) => a.prompt_tokens - b.prompt_tokens} render={(v) => formatNumber(+v)} />
            <Table.Column title="输出 Tokens" dataIndex="completion_tokens" width={110} sorter={(a, b) => a.completion_tokens - b.completion_tokens} render={(v) => formatNumber(+v)} />
            <Table.Column title="生成速度" width={110} sorter={(a, b) => a.avg_tps - b.avg_tps} render={(_, r) => r.avg_tps > 0 ? `${r.avg_tps.toFixed(1)} tok/s` : '-'} />
            <Table.Column title="费用" dataIndex="cost" width={100} sorter={(a, b) => a.cost - b.cost} render={(v) => formatCost(+v)} />
          </Table>
        )}
      </Card>
      <Card
        title={
          <span>
            模型健康
            <Tooltip title="按真实可达性：所有 key 限流时不算正常">
              <span style={{ marginLeft: 8, color: '#8f8f8f', cursor: 'help' }}>ⓘ</span>
            </Tooltip>
          </span>
        }
        style={{ marginTop: 16 }}
      >
        {models.length === 0 ? (
          <Empty description="暂无模型" image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : (
          <Table<HealthModel> rowKey="id" dataSource={models} pagination={false} size="small">
            <Table.Column title="ID" dataIndex="id" width={60} />
            <Table.Column
              title="提供商/模型"
              dataIndex="name"
              render={(_, m: HealthModel) => {
                const label = m.provider ? `${m.provider}/${m.name}` : m.name
                return (
                  <Tooltip title={label}>
                    <span style={{ display: 'inline-block', maxWidth: 420, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', verticalAlign: 'bottom' }}>
                      {label}
                    </span>
                  </Tooltip>
                )
              }}
            />
            <Table.Column 
              title="密钥状态" 
              width={140}
              render={(_, m: HealthModel) => {
                if (!m.key_stats || m.key_stats.total === 0) {
                  return <span style={{ color: '#8f8f8f' }}>无密钥</span>
                }
                const { total, active, cooldown, disabled } = m.key_stats
                return (
                  <span style={{ fontSize: 12 }}>
                    {active > 0 && <span style={{ color: '#52c41a', marginRight: 8 }}>正常 {active}</span>}
                    {cooldown > 0 && <span style={{ color: '#faad14', marginRight: 8 }}>限流 {cooldown}</span>}
                    {disabled > 0 && <span style={{ color: '#cf1322', marginRight: 8 }}>禁用 {disabled}</span>}
                    <span style={{ color: '#8f8f8f' }}>共 {total}</span>
                  </span>
                )
              }}
            />
            <Table.Column title="模型状态" width={100} render={(_, m: HealthModel) => modelStatusTag(m)} />
            <Table.Column title="连续失败" dataIndex="fail_count" width={90} />
            <Table.Column
              title="冷却/禁用详情"
              render={(_, m: HealthModel) => {
                if (m.status === 'cooldown') {
                  const remain = m.cooldown_until - now
                  return remain > 0 ? <span>{remain}s 后可探测</span> : <span>冷却已到期（待请求触发）</span>
                }
                if (m.status === 'no_key' || m.status === 'error') {
                  return <Tooltip title={m.last_error}><span style={{ color: '#cf1322' }}>{m.disable_reason || m.last_error || '-'}</span></Tooltip>
                }
                if (m.status === 'disabled') {
                  return <span style={{ color: '#cf1322' }}>{m.disable_reason || '已禁用'}</span>
                }
                return <span style={{ color: '#8f8f8f' }}>-</span>
              }}
            />
            <Table.Column
              title="操作"
              width={120}
              render={(_, m) => m.status === 'disabled' ? (
                <Button size="small" type="primary" danger ghost onClick={() => enable(m.id)}>手动解禁</Button>
              ) : <span style={{ color: '#8f8f8f' }}>-</span>}
            />
          </Table>
        )}
      </Card>
    </div>
  )
}

function enable(id: number) {
  api('POST', `/api/models/${id}/enable`).then(() => message.success('已重新启用')).catch((e) => message.error(e.message))
}
