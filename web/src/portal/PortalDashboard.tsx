import { useEffect, useRef, useState } from 'react'
import { Card, Col, Empty, Progress, Row, Segmented, Space, Statistic, Table, Tag, message } from 'antd'
import dayjs from 'dayjs'
import Chart from '../components/Chart'
import { requestTrendOption, costTokenOption, distributionOption } from '../helpers/statsChartOptions'
import type { Item, Overview, TimeseriesPoint } from '../fixtures/statsFixtures'
import { formatCost, formatNumber } from '../utils/format'
import { useMe } from './PortalContext'
import { portalApi } from './portalApi'

type RangeMode = 'today' | '24h' | '7d'

// today/24h 用小时桶，7d 用天桶（后端 bucket 参数是 Go duration，"1d" 不合法，写 24h）。
const queryBucket = (m: RangeMode) => (m === '7d' ? '24h' : '1h')
const chartBucket = (m: RangeMode) => (m === '7d' ? '1d' : '1h')

const ALERT_COLORS = ['#0070f3', '#fa8c16', '#ee0000']

export default function PortalDashboard() {
  const { me } = useMe()
  const [ov, setOv] = useState<Overview | null>(null)
  const [points, setPoints] = useState<TimeseriesPoint[]>([])
  const [models, setModels] = useState<Item[]>([])
  const [mode, setMode] = useState<RangeMode>('today')
  const modeRef = useRef(mode)
  modeRef.current = mode

  const load = async () => {
    const endSec = Math.floor(Date.now() / 1000)
    let from: number
    let to = endSec
    if (modeRef.current === 'today') {
      from = dayjs().startOf('day').unix()
      to = dayjs().endOf('day').unix()
    } else if (modeRef.current === '24h') {
      from = endSec - 24 * 3600
    } else {
      from = dayjs().subtract(6, 'day').startOf('day').unix()
      to = dayjs().endOf('day').unix()
    }
    const bucket = queryBucket(modeRef.current)
    try {
      const [o, ts, bd] = await Promise.all([
        portalApi<Overview>('GET', `/portal/api/stats/overview?from=${from}&to=${to}`),
        portalApi<{ points: TimeseriesPoint[] }>('GET', `/portal/api/stats/timeseries?from=${from}&to=${to}&bucket=${bucket}`),
        portalApi<Item[]>('GET', `/portal/api/stats/breakdown?dim=model&from=${from}&to=${to}`),
      ])
      setOv(o)
      setPoints(ts.points ?? [])
      setModels(bd ?? [])
    } catch (e: any) {
      message.error(e.message)
    }
  }
  useEffect(() => { load() }, [mode])
  useEffect(() => {
    const t = setInterval(load, 15000)
    return () => clearInterval(t)
  }, [])

  const rangeLabel = mode === 'today' ? '今日' : mode === '24h' ? '最近 24 小时' : '最近 7 天'
  const budget = me?.total_budget ?? 0
  const used = me?.used_usd ?? 0
  const level = me?.alert_level ?? 0
  const pct = budget > 0 ? Math.min(100, Number(((used / budget) * 100).toFixed(1))) : 0

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
        <Segmented
          value={mode}
          onChange={(v) => setMode(v as RangeMode)}
          options={[
            { label: '今天', value: 'today' },
            { label: '最近 24 小时', value: '24h' },
            { label: '最近 7 天', value: '7d' },
          ]}
        />
        {budget > 0 && (
          <Space size={8} style={{ minWidth: 320 }}>
            {level === 2 && <Tag color="red" style={{ marginInlineEnd: 0 }}>已超限</Tag>}
            {level === 1 && <Tag color="orange" style={{ marginInlineEnd: 0 }}>预警</Tag>}
            <span style={{ fontSize: 12, color: '#666' }}>
              配额 {formatCost(used)} / {formatCost(budget)}
            </span>
            <Progress
              percent={pct}
              size="small"
              strokeColor={ALERT_COLORS[level] ?? ALERT_COLORS[0]}
              showInfo={false}
              style={{ width: 160, marginBottom: 0 }}
            />
          </Space>
        )}
      </div>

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
                  </span>
                </span>
              )}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#f0fbe8', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic title="费用" value={ov?.cost ?? 0} formatter={(v) => formatCost(+v)} valueStyle={{ color: '#171717' }} />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#f4f0ff', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic title="总 Tokens" value={ov?.total_tokens ?? 0} formatter={(v) => formatNumber(+v)} valueStyle={{ color: '#171717' }} />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#e8fbf4', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic title="输入 Tokens" value={ov?.prompt_tokens ?? 0} formatter={(v) => formatNumber(+v)} valueStyle={{ color: '#171717' }} />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#fff4e6', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic title="输出 Tokens" value={ov?.completion_tokens ?? 0} formatter={(v) => formatNumber(+v)} valueStyle={{ color: '#171717' }} />
          </div>
        </Col>
        <Col flex="1 1 0">
          <div style={{ background: '#e6f7ff', padding: 20, borderRadius: 12, minHeight: 96 }}>
            <Statistic
              title="成功率"
              value={ov?.success_rate ?? 0}
              formatter={(v) => `${(+v * 100).toFixed(1)}%`}
              valueStyle={{ color: '#171717' }}
            />
          </div>
        </Col>
      </Row>

      <Row gutter={[16, 16]} style={{ marginTop: 16 }}>
        <Col xs={24} lg={14}>
          <Card title={`${rangeLabel}请求趋势`}>
            {points.length === 0 ? (
              <Empty description="暂无调用" image={Empty.PRESENTED_IMAGE_SIMPLE} />
            ) : (
              <Chart option={requestTrendOption(points, chartBucket(mode))} height={280} />
            )}
          </Card>
        </Col>
        <Col xs={24} lg={10}>
          <Card title={`${rangeLabel}费用与 Tokens`}>
            {points.length === 0 ? (
              <Empty description="暂无调用" image={Empty.PRESENTED_IMAGE_SIMPLE} />
            ) : (
              <Chart option={costTokenOption(points, chartBucket(mode))} height={280} />
            )}
          </Card>
        </Col>
      </Row>

      <Row gutter={[16, 16]} style={{ marginTop: 16 }}>
        <Col xs={24} lg={10}>
          <Card title="模型调用占比">
            {models.length === 0 ? (
              <Empty description="暂无调用" image={Empty.PRESENTED_IMAGE_SIMPLE} />
            ) : (
              <Chart
                option={distributionOption(models.map((m) => ({ name: m.dim, value: m.total })))}
                height={300}
              />
            )}
          </Card>
        </Col>
        <Col xs={24} lg={14}>
          <Card title="模型调用详情">
            {models.length === 0 ? (
              <Empty description="暂无调用" image={Empty.PRESENTED_IMAGE_SIMPLE} />
            ) : (
              <Table<Item>
                rowKey="dim"
                dataSource={models}
                size="small"
                pagination={false}
                tableLayout="fixed"
                rowClassName={() => 'log-row-clean'}
              >
                <Table.Column title="提供商/模型" dataIndex="dim" ellipsis />
                <Table.Column title="请求数" dataIndex="total" width={90} sorter={(a, b) => a.total - b.total} render={(v) => formatNumber(+v)} />
                <Table.Column title="失败" dataIndex="errors" width={80} render={(v) => formatNumber(+v)} />
                <Table.Column
                  title="总 Tokens"
                  width={110}
                  sorter={(a, b) => (b.prompt_tokens + b.completion_tokens) - (a.prompt_tokens + a.completion_tokens)}
                  render={(_, r) => formatNumber(r.prompt_tokens + r.completion_tokens)}
                />
                <Table.Column title="生成速度" width={110} render={(_, r) => (r.avg_tps > 0 ? `${r.avg_tps.toFixed(1)} tok/s` : '-')} />
                <Table.Column title="费用" dataIndex="cost" width={100} sorter={(a, b) => a.cost - b.cost} render={(v) => formatCost(+v)} />
              </Table>
            )}
          </Card>
        </Col>
      </Row>
    </div>
  )
}
