import { useEffect, useState } from 'react'
import {
  Button, Col, Drawer, Form, Input, InputNumber, Modal, Popconfirm, Progress, Row, Segmented, Select, Space, Table, Tag,
  Tooltip, Typography, message, Switch,
} from 'antd'
import { PlusOutlined, DeleteOutlined, EyeOutlined, ReloadOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { api } from '../api'
import Chart from '../components/Chart'
import { formatCost } from '../utils/format'

interface VirtualKey {
  id: number
  key_value: string
  name: string
  status: string
  rph_limit: number
  concurrency_limit: number
  daily_budget: number
  daily_used: number
  monthly_budget: number
  monthly_used: number
  alert_window: string
  allowed_routes: string[]
  // true=白名单存的是无法解析的值：此时 allowed_routes 为空，但**不是**不限路由
  // （/v1 会拒绝该密钥的全部路由），列表里必须显式提示而不是显示「全部」。
  allowed_routes_invalid?: boolean
  created_at: number
  updated_at: string
  total_requests: number
  last_used_at: number
  // 软配额告警：alert_level 是按日/月窗口实时推导的档位（0 正常 1 预警 2 超限），
  // notified_level 是已通知到的最高档位，两者可不一致（如已发通知后用户提额）。
  warn_threshold_pct: number
  effective_warn_pct: number
  notified_level: number
  alert_level: number
}

interface SpendPoint { period: number; cost: number }
interface SpendResponse { bucket: 'day' | 'month'; points: SpendPoint[] }

interface Route { id: number; name: string }

// 档位配色：正常蓝、预警橙、超限红
const ALERT_COLORS = ['#0070f3', '#fa8c16', '#ee0000']

const fmtTime = (ts: number) =>
  ts > 0
    ? new Date(ts * 1000).toLocaleString('zh-CN', {
        year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
      })
    : '从未使用'

// 限额进度：0 表示该窗口不限制，只展示已用金额。
function BudgetCell({ label, used, budget, level, active }: {
  label: string
  used: number
  budget: number
  level: number
  active: boolean
}) {
  if (!budget || budget <= 0) {
    return (
      <div style={{ fontSize: 12 }}>
        <span style={{ color: '#999' }}>{label} 无限制</span>
        <span style={{ marginLeft: 8, color: '#666' }}>已用 {formatCost(used)}</span>
      </div>
    )
  }
  const pct = Math.min(100, (used / budget) * 100)
  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
        <span>{label} {formatCost(budget)}</span>
        {active && level === 2 && <Tag color="red" style={{ marginInlineEnd: 0 }}>已超限</Tag>}
        {active && level === 1 && <Tag color="orange" style={{ marginInlineEnd: 0 }}>预警</Tag>}
      </div>
      <Progress
        percent={Number(pct.toFixed(1))}
        size="small"
        strokeColor={active ? (ALERT_COLORS[level] ?? ALERT_COLORS[0]) : ALERT_COLORS[0]}
        showInfo={false}
        style={{ marginBottom: 0 }}
      />
      <div style={{ fontSize: 11, color: '#666' }}>已用 {formatCost(used)}</div>
    </div>
  )
}

function countText(n: number, unit: string) {
  return n > 0 ? `${n} ${unit}` : '无限制'
}

// 金额历史：后端只返回有消耗的窗口，图上要把近 30 日 / 近 12 月的空窗补成 0。
function spendOption(bucket: 'day' | 'month', points: SpendPoint[]) {
  const byPeriod = new Map(points.map((p) => [p.period, p.cost]))
  const labels: string[] = []
  const costs: number[] = []
  const now = dayjs()
  if (bucket === 'month') {
    for (let i = 11; i >= 0; i--) {
      const d = now.subtract(i, 'month')
      const period = d.year() * 100 + d.month() + 1
      labels.push(d.format('YYYY-MM'))
      costs.push(byPeriod.get(period) ?? 0)
    }
  } else {
    for (let i = 29; i >= 0; i--) {
      const d = now.subtract(i, 'day')
      const period = d.year() * 10000 + (d.month() + 1) * 100 + d.date()
      labels.push(d.format('MM-DD'))
      costs.push(byPeriod.get(period) ?? 0)
    }
  }
  return {
    tooltip: { trigger: 'axis' },
    grid: { left: 8, right: 16, top: 36, bottom: 28, containLabel: true },
    xAxis: { type: 'category', data: labels },
    yAxis: { type: 'value', name: '美元', nameGap: 10 },
    series: [{ type: 'bar', data: costs, itemStyle: { color: '#171717' } }],
  }
}

export default function VirtualKeys() {
  const [rows, setRows] = useState<VirtualKey[]>([])
  const [routes, setRoutes] = useState<Route[]>([])
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<VirtualKey | null>(null)
  const [fullKeys, setFullKeys] = useState<Record<number, string>>({})
  const [detail, setDetail] = useState<VirtualKey | null>(null)
  const [spendBucket, setSpendBucket] = useState<'day' | 'month'>('day')
  const [spend, setSpend] = useState<SpendPoint[]>([])
  const [form] = Form.useForm()

  const load = async () => {
    const [vks, rts] = await Promise.all([
      api('GET', '/api/virtual-keys'),
      api('GET', '/api/routes'),
    ])
    setRows(vks)
    setRoutes(rts)
  }
  useEffect(() => { load() }, [])

  const loadSpend = async (id: number, bucket: 'day' | 'month') => {
    const data = await api<SpendResponse>('GET', `/api/virtual-keys/${id}/spend?bucket=${bucket}`)
    setSpend(data.points ?? [])
  }

  const openDetail = (vk: VirtualKey) => {
    setDetail(vk)
    setSpendBucket('day')
    loadSpend(vk.id, 'day').catch((e: any) => message.error(e.message || '加载金额历史失败'))
  }

  const openForm = (vk?: VirtualKey) => {
    setEditing(vk || null)
    if (vk) {
      form.setFieldsValue({
        name: vk.name,
        rph_limit: vk.rph_limit || 0,
        concurrency_limit: vk.concurrency_limit || 0,
        daily_budget: vk.daily_budget || 0,
        monthly_budget: vk.monthly_budget || 0,
        warn_threshold_pct: vk.warn_threshold_pct || 0,
        allowed_routes: vk.allowed_routes || [],
      })
    } else {
      form.resetFields()
    }
    setOpen(true)
  }

  const submit = async () => {
    const vals = await form.validateFields()
    try {
      const payload = {
        name: vals.name,
        rph_limit: vals.rph_limit || 0,
        concurrency_limit: vals.concurrency_limit || 0,
        daily_budget: vals.daily_budget || 0,
        monthly_budget: vals.monthly_budget || 0,
        warn_threshold_pct: vals.warn_threshold_pct || 0,
        allowed_routes: vals.allowed_routes || [],
      }

      if (editing) {
        await api('PUT', `/api/virtual-keys/${editing.id}`, payload)
        message.success('更新成功')
      } else {
        const created = await api('POST', '/api/virtual-keys', payload)
        message.success('创建成功')
        Modal.info({
          title: '虚拟密钥已创建',
          content: (
            <div>
              <p>请复制以下密钥用于客户端调用，后续可随时在列表中复制或查看完整密钥：</p>
              <Typography.Paragraph
                copyable
                code
                style={{ background: '#f5f5f5', padding: 8, marginTop: 8 }}
              >
                {created.key_value}
              </Typography.Paragraph>
              <p style={{ marginTop: 16, marginBottom: 4 }}>
                密钥持有者可从只读门户查看自己的用量、可用模型与请求日志：
              </p>
              <Typography.Paragraph copyable code style={{ background: '#f5f5f5', padding: 8 }}>
                {`${window.location.origin}/portal`}
              </Typography.Paragraph>
            </div>
          ),
        })
      }
      setOpen(false)
      load()
    } catch (e: any) {
      message.error(e.message || '操作失败')
    }
  }

  const del = async (id: number) => {
    try {
      await api('DELETE', `/api/virtual-keys/${id}`)
      message.success('删除成功')
      load()
    } catch (e: any) {
      message.error(e.message || '删除失败')
    }
  }

  const toggleStatus = async (vk: VirtualKey) => {
    try {
      const newStatus = vk.status === 'active' ? 'disabled' : 'active'
      await api('PUT', `/api/virtual-keys/${vk.id}`, { status: newStatus })
      message.success(newStatus === 'active' ? '已启用' : '已禁用')
      load()
    } catch (e: any) {
      message.error(e.message || '操作失败')
    }
  }

  const resetBudget = async (vk: VirtualKey) => {
    try {
      const fresh = await api<VirtualKey>('POST', `/api/virtual-keys/${vk.id}/reset-budget`)
      message.success('已重置今日与本月用量')
      setDetail(fresh)
      load()
    } catch (e: any) {
      message.error(e.message || '重置失败')
    }
  }

  // 列表接口返回的是脱敏值（前 12 位 + ...），复制/查看时按需拉取并缓存明文
  const fetchFullKey = async (id: number): Promise<string> => {
    if (fullKeys[id]) return fullKeys[id]
    const data = await api('GET', `/api/virtual-keys/${id}/reveal-key`)
    setFullKeys(prev => ({ ...prev, [id]: data.key_value }))
    return data.key_value
  }

  const revealKey = async (id: number) => {
    try {
      const kv = await fetchFullKey(id)
      Modal.info({
        title: '完整密钥',
        content: (
          <Typography.Paragraph copyable code>
            {kv}
          </Typography.Paragraph>
        ),
      })
    } catch (e: any) {
      message.error(e.message || '获取失败')
    }
  }

  const cols = [
    { title: 'ID', dataIndex: 'id', width: 60 },
    {
      title: '名称',
      dataIndex: 'name',
      render: (t: string, rec: VirtualKey) => (
        <Typography.Link onClick={() => openDetail(rec)}>{t}</Typography.Link>
      ),
    },
    {
      title: '密钥',
      dataIndex: 'key_value',
      render: (key: string, rec: VirtualKey) => (
        <Space>
          <Typography.Text
            code
            copyable={{
              text: async () => {
                try {
                  return await fetchFullKey(rec.id)
                } catch (e: any) {
                  message.error(e.message || '获取完整密钥失败')
                  throw e
                }
              },
              tooltips: ['复制完整密钥', '已复制完整密钥'],
            }}
          >
            {key}
          </Typography.Text>
          <Tooltip title="查看完整密钥">
            <Button size="small" icon={<EyeOutlined />} onClick={() => revealKey(rec.id)} />
          </Tooltip>
        </Space>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 120,
      render: (s: string, rec: VirtualKey) => (
        <Space>
          <Tag color={s === 'active' ? 'green' : 'default'}>
            {s === 'active' ? '启用' : '禁用'}
          </Tag>
          <Switch size="small" checked={s === 'active'} onChange={() => toggleStatus(rec)} />
        </Space>
      ),
    },
    {
      title: '限额',
      width: 220,
      render: (_: unknown, rec: VirtualKey) => (
        <Space direction="vertical" size={4} style={{ width: '100%' }}>
          <BudgetCell
            label="今日"
            used={rec.daily_used}
            budget={rec.daily_budget}
            level={rec.alert_level ?? 0}
            active={rec.alert_window === 'day'}
          />
          <BudgetCell
            label="本月"
            used={rec.monthly_used}
            budget={rec.monthly_budget}
            level={rec.alert_level ?? 0}
            active={rec.alert_window === 'month'}
          />
        </Space>
      ),
    },
    {
      title: '限流',
      width: 150,
      render: (_: unknown, rec: VirtualKey) => (
        <div style={{ fontSize: 12 }}>
          <div>每小时 {countText(rec.rph_limit, '次')}</div>
          <div>并发 {countText(rec.concurrency_limit, '路')}</div>
        </div>
      ),
    },
    {
      title: '允许路由',
      dataIndex: 'allowed_routes',
      render: (routeNames: string[], rec: VirtualKey) => {
        if (rec.allowed_routes_invalid) {
          return (
            <Tooltip title="白名单存储值无法解析，该密钥的调用会被全部拒绝。请重新编辑并保存以修复。">
              <Tag color="error">配置异常</Tag>
            </Tooltip>
          )
        }
        if (!routeNames || routeNames.length === 0) {
          return <span style={{ color: '#999' }}>全部</span>
        }
        return (
          <Space size={[0, 4]} wrap>
            {routeNames.slice(0, 3).map(n => <Tag key={n}>{n}</Tag>)}
            {routeNames.length > 3 && <Tag>+{routeNames.length - 3}</Tag>}
          </Space>
        )
      },
    },
    {
      title: '操作',
      width: 150,
      render: (_: unknown, rec: VirtualKey) => (
        <Space>
          <Button size="small" onClick={() => openDetail(rec)}>详情</Button>
          <Button size="small" onClick={() => openForm(rec)}>编辑</Button>
          <Popconfirm title="确认删除?" onConfirm={() => del(rec.id)}>
            <Button size="small" danger icon={<DeleteOutlined />} />
          </Popconfirm>
        </Space>
      ),
    },
  ]

  return (
    <div>
      <div style={{ marginBottom: 16, display: 'flex', justifyContent: 'space-between' }}>
        <Typography.Title level={4}>虚拟密钥</Typography.Title>
        <Space>
          <Button icon={<ReloadOutlined />} onClick={load}>刷新</Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={() => openForm()}>
            新建
          </Button>
        </Space>
      </div>

      <Table
        size="small"
        dataSource={rows}
        columns={cols}
        rowKey="id"
        pagination={{ pageSize: 20, showSizeChanger: true }}
      />

      <Modal
        title={editing ? '编辑虚拟密钥' : '新建虚拟密钥'}
        open={open}
        onOk={submit}
        onCancel={() => setOpen(false)}
        width={600}
      >
        <Form form={form} layout="vertical" style={{ marginTop: 16 }}>
          <Form.Item label="名称" name="name" rules={[{ required: true, message: '请输入名称' }]}>
            <Input placeholder="例如: 团队A-生产环境" />
          </Form.Item>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item label="每小时请求数" name="rph_limit" tooltip="一小时内最多放行多少次调用。0 表示不限制。被拒绝的请求不计数。">
                <InputNumber min={0} precision={0} placeholder="0 = 无限制" style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item label="并发上限" name="concurrency_limit" tooltip="同时在处理的请求数。流式请求一直占到结束。0 表示不限制。">
                <InputNumber min={0} precision={0} placeholder="0 = 无限制" style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item label="日限额 (USD)" name="daily_budget" tooltip="每个自然日最多消耗多少美元，过了零点自动重新计算。0 表示不限制。">
                <InputNumber min={0} precision={4} step={0.01} placeholder="0 = 无限制" style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item label="月限额 (USD)" name="monthly_budget" tooltip="每个自然月最多消耗多少美元。0 表示不限制。">
                <InputNumber min={0} precision={4} step={0.01} placeholder="0 = 无限制" style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>

          <Form.Item
            label="预警阈值 (%)"
            name="warn_threshold_pct"
            tooltip="今日或本月用量达到该比例时发送配额预警（在「设置 → 配额告警」里配置通知渠道）。留空或 0 表示继承全局阈值。"
          >
            <InputNumber min={0} max={99} precision={0} placeholder="0 = 继承全局阈值" style={{ width: '100%' }} />
          </Form.Item>

          <Form.Item label="允许的路由" name="allowed_routes">
            <Select
              mode="multiple"
              placeholder="留空则允许全部路由"
              options={routes.map(r => ({ label: r.name, value: r.name }))}
            />
          </Form.Item>
        </Form>
      </Modal>

      <Drawer
        title={detail ? detail.name : '密钥详情'}
        open={detail !== null}
        onClose={() => setDetail(null)}
        width={640}
      >
        {detail && (
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div style={{ fontSize: 13, color: '#666' }}>
              累计调用 {detail.total_requests || 0} 次 · 最近使用 {fmtTime(detail.last_used_at)}
              <div style={{ marginTop: 4 }}>预警阈值 ≥{detail.effective_warn_pct ?? 80}%</div>
            </div>
            <BudgetCell
              label="今日"
              used={detail.daily_used}
              budget={detail.daily_budget}
              level={detail.alert_level ?? 0}
              active={detail.alert_window === 'day'}
            />
            <BudgetCell
              label="本月"
              used={detail.monthly_used}
              budget={detail.monthly_budget}
              level={detail.alert_level ?? 0}
              active={detail.alert_window === 'month'}
            />
            <div style={{ fontSize: 13 }}>
              每小时请求数 {countText(detail.rph_limit, '次')} · 并发上限 {countText(detail.concurrency_limit, '路')}
            </div>
            <div>
              <Popconfirm title="重置今日与本月已用金额？" onConfirm={() => resetBudget(detail)}>
                <Button size="small">重置用量</Button>
              </Popconfirm>
            </div>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Typography.Text strong>金额消耗</Typography.Text>
              <Segmented
                value={spendBucket}
                onChange={(v) => {
                  const bucket = v as 'day' | 'month'
                  setSpendBucket(bucket)
                  loadSpend(detail.id, bucket).catch((e: any) => message.error(e.message || '加载失败'))
                }}
                options={[
                  { label: '按日', value: 'day' },
                  { label: '按月', value: 'month' },
                ]}
              />
            </div>
            <Chart option={spendOption(spendBucket, spend)} height={280} />
            <div style={{ fontSize: 12, color: '#999' }}>
              {spendBucket === 'day' ? '近 30 个自然日' : '近 12 个自然月'}，只计成功且费用已确定的请求。
            </div>
          </Space>
        )}
      </Drawer>
    </div>
  )
}
