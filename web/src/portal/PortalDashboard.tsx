import { useEffect, useRef, useState } from 'react'
import {
  Button,
  Card,
  Col,
  Descriptions,
  Empty,
  Progress,
  Row,
  Segmented,
  Space,
  Statistic,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import Chart from '../components/Chart'
import { ModelDimCell, modelDimRowKey, modelDimText } from '../helpers/modelDim'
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

const fmtTime = (ts: number) =>
  ts > 0
    ? new Date(ts * 1000).toLocaleString('zh-CN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      })
    : '从未使用'

// 密钥概览：余额与 RPM 用带数字的进度条直观呈现，其余密钥属性收在右侧只读描述里。
// rpmNow 是最近 60 秒的调用数（由仪表盘轮询带来），用于对照 RPM 上限。
function KeyOverview({ rpmNow }: { rpmNow: number }) {
  const { me, reload } = useMe()
  if (!me) return null

  const limited = me.total_budget > 0
  const pct = limited ? Math.min(100, Number(((me.used_usd / me.total_budget) * 100).toFixed(1))) : 0
  const rpmLimited = me.rpm_limit > 0
  const rpmPct = rpmLimited ? Math.min(100, Math.round((rpmNow / me.rpm_limit) * 100)) : 0

  return (
    <Card
      title="密钥信息"
      extra={
        <Button size="small" icon={<ReloadOutlined />} onClick={reload}>
          刷新
        </Button>
      }
      style={{ marginBottom: 16 }}
    >
      <Row gutter={[32, 16]}>
        <Col xs={24} lg={9}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div>
              <Space size={8} style={{ marginBottom: 2 }}>
                <span style={{ fontSize: 13, color: '#666' }}>余额</span>
                {limited && me.alert_level === 2 && <Tag color="red" style={{ marginInlineEnd: 0 }}>已超限</Tag>}
                {limited && me.alert_level === 1 && <Tag color="orange" style={{ marginInlineEnd: 0 }}>预警</Tag>}
              </Space>
              {limited ? (
                <>
                  <Progress
                    percent={pct}
                    strokeColor={ALERT_COLORS[me.alert_level] ?? ALERT_COLORS[0]}
                    format={() => `${formatCost(me.used_usd)} / ${formatCost(me.total_budget)}（${pct}%）`}
                  />
                  <div style={{ fontSize: 11, color: '#999', marginTop: -8 }}>预警阈值 ≥{me.effective_warn_pct ?? 80}%</div>
                </>
              ) : (
                <div style={{ fontSize: 13, lineHeight: '22px' }}>
                  <span style={{ color: '#999' }}>无限制</span>
                  <span style={{ marginLeft: 12 }}>已用 {formatCost(me.used_usd)}</span>
                </div>
              )}
            </div>
            {rpmLimited && (
              <div>
                <span style={{ fontSize: 13, color: '#666' }}>本分钟调用（上限 {me.rpm_limit} 次）</span>
                <Progress
                  percent={rpmPct}
                  strokeColor={rpmNow >= me.rpm_limit ? ALERT_COLORS[2] : ALERT_COLORS[0]}
                  format={() => `${rpmNow} / ${me.rpm_limit} 次`}
                />
              </div>
            )}
            <div style={{ fontSize: 13, color: '#666' }}>
              累计调用 <span style={{ color: '#171717', fontWeight: 600 }}>{formatNumber(me.total_requests)}</span> 次
            </div>
          </Space>
        </Col>
        <Col xs={24} lg={15}>
          <Descriptions column={2} size="small" colon={false} labelStyle={{ color: '#999', width: 88 }}>
            <Descriptions.Item label="名称">{me.name}</Descriptions.Item>
            <Descriptions.Item label="状态">
              <Tag color={me.status === 'active' ? 'green' : 'default'} style={{ marginInlineEnd: 0 }}>
                {me.status === 'active' ? '启用' : '已禁用'}
              </Tag>
            </Descriptions.Item>
            <Descriptions.Item label="密钥">
              <Typography.Text code copyable style={{ fontSize: 12 }}>
                {me.key_value}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="RPM">
              {me.rpm_limit > 0 ? `${me.rpm_limit} 次/分钟` : <span style={{ color: '#999' }}>无限制</span>}
            </Descriptions.Item>
            <Descriptions.Item label="允许的路由" span={2}>
              {me.allowed_routes_invalid ? (
                <Tooltip title="密钥的路由白名单存储值无法解析，实际调用会被拒绝。请联系管理员重新设置。">
                  <Tag color="error">配置异常</Tag>
                </Tooltip>
              ) : me.allowed_routes && me.allowed_routes.length > 0 ? (
                <Space size={[0, 4]} wrap>
                  {me.allowed_routes.map((n) => (
                    <Tag key={n}>{n}</Tag>
                  ))}
                </Space>
              ) : (
                <span style={{ color: '#999' }}>全部路由</span>
              )}
            </Descriptions.Item>
            <Descriptions.Item label="创建时间">{fmtTime(me.created_at)}</Descriptions.Item>
            <Descriptions.Item label="最近使用">{fmtTime(me.last_used_at)}</Descriptions.Item>
          </Descriptions>
        </Col>
      </Row>
    </Card>
  )
}

export default function PortalDashboard() {
  const { me, reload: reloadMe } = useMe()
  const [ov, setOv] = useState<Overview | null>(null)
  const [points, setPoints] = useState<TimeseriesPoint[]>([])
  const [models, setModels] = useState<Item[]>([])
  // 最近 60 秒调用数，对照 RPM 上限画进度条；密钥未设 RPM 时不展示。
  const [rpmNow, setRpmNow] = useState(0)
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
    const rpmLimited = (me?.rpm_limit ?? 0) > 0
    try {
      const [o, ts, bd, rpmOv] = await Promise.all([
        portalApi<Overview>('GET', `/portal/api/stats/overview?from=${from}&to=${to}`),
        portalApi<{ points: TimeseriesPoint[] }>('GET', `/portal/api/stats/timeseries?from=${from}&to=${to}&bucket=${bucket}`),
        portalApi<Item[]>('GET', `/portal/api/stats/breakdown?dim=model&from=${from}&to=${to}`),
        // 未设 RPM 上限（含管理台事后取消）时不打这一枪，键名保持稳定便于下面统一取值
        rpmLimited
          ? portalApi<Overview>('GET', `/portal/api/stats/overview?from=${endSec - 60}&to=${endSec}`)
          : Promise.resolve(null),
      ])
      setOv(o)
      setPoints(ts.points ?? [])
      setModels(bd ?? [])
      setRpmNow(rpmOv?.total ?? 0)
    } catch (e: any) {
      message.error(e.message)
    }
  }
  useEffect(() => { load() }, [mode])
  useEffect(() => {
    const t = setInterval(() => {
      load()
      // 仪表盘轮询时顺带刷新密钥信息（余额/最近使用随用随变）
      reloadMe()
    }, 15000)
    return () => clearInterval(t)
  }, [])

  const rangeLabel = mode === 'today' ? '今日' : mode === '24h' ? '最近 24 小时' : '最近 7 天'

  return (
    <div>
      <KeyOverview rpmNow={rpmNow} />

      <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 16 }}>
        <Segmented
          value={mode}
          onChange={(v) => setMode(v as RangeMode)}
          options={[
            { label: '今天', value: 'today' },
            { label: '最近 24 小时', value: '24h' },
            { label: '最近 7 天', value: '7d' },
          ]}
        />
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
                option={distributionOption(models.map((m) => ({ name: modelDimText(m), value: m.total })))}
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
                rowKey={modelDimRowKey}
                dataSource={models}
                size="small"
                pagination={false}
                tableLayout="fixed"
                rowClassName={() => 'log-row-clean'}
              >
                <Table.Column title="提供商/模型" ellipsis={{ showTitle: false }} render={(_, r: Item) => <ModelDimCell item={r} />} />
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
