import { useEffect, useState } from 'react'
import {
  Button, Form, Input, InputNumber, Modal, Popconfirm, Progress, Select, Space, Table, Tag,
  Tooltip, Typography, message, Switch,
} from 'antd'
import { PlusOutlined, DeleteOutlined, EyeOutlined, ReloadOutlined } from '@ant-design/icons'
import { api } from '../api'
import { formatCost } from '../utils/format'

interface VirtualKey {
  id: number
  key_value: string
  name: string
  status: string
  rpm_limit: number
  total_budget: number
  used_usd: number
  allowed_routes: string[]
  // true=白名单存的是无法解析的值：此时 allowed_routes 为空，但**不是**不限路由
  // （/v1 会拒绝该密钥的全部路由），列表里必须显式提示而不是显示「全部」。
  allowed_routes_invalid?: boolean
  created_at: number
  updated_at: string
  total_requests: number
  last_used_at: number
  // 软配额告警：alert_level 是按当前用量实时推导的档位（0 正常 1 预警 2 超限），
  // notified_level 是已通知到的最高档位，两者可不一致（如已发通知后用户提额）。
  warn_threshold_pct: number
  effective_warn_pct: number
  notified_level: number
  alert_level: number
}

interface Route { id: number; name: string }

// 档位配色：正常蓝、预警橙、超限红
const ALERT_COLORS = ['#0070f3', '#fa8c16', '#ee0000']

export default function VirtualKeys() {
  const [rows, setRows] = useState<VirtualKey[]>([])
  const [routes, setRoutes] = useState<Route[]>([])
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<VirtualKey | null>(null)
  const [fullKeys, setFullKeys] = useState<Record<number, string>>({})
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

  const openForm = (vk?: VirtualKey) => {
    setEditing(vk || null)
    if (vk) {
      form.setFieldsValue({
        name: vk.name,
        rpm_limit: vk.rpm_limit || 0,
        total_budget: vk.total_budget || 0,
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
        rpm_limit: vals.rpm_limit || 0,
        total_budget: vals.total_budget || 0,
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
      render: (t: string) => <Typography.Text strong>{t}</Typography.Text>,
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
            <Button
              size="small"
              icon={<EyeOutlined />}
              onClick={() => revealKey(rec.id)}
            />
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
          <Switch
            size="small"
            checked={s === 'active'}
            onChange={() => toggleStatus(rec)}
          />
        </Space>
      ),
    },
    {
      title: 'RPM 限制',
      dataIndex: 'rpm_limit',
      render: (rpm: number) => (
        rpm > 0 ? <span>{rpm} 请求/分钟</span> : <span style={{ color: '#999' }}>无限制</span>
      ),
    },
    {
      title: '总限额',
      width: 210,
      render: (_: any, rec: VirtualKey) => {
        if (!rec.total_budget || rec.total_budget <= 0) {
          return <span style={{ color: '#999' }}>无限制</span>
        }
        const pct = Math.min(100, (rec.used_usd / rec.total_budget) * 100)
        const level = rec.alert_level ?? 0
        return (
          <Space direction="vertical" size={0} style={{ width: '100%' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <span>{formatCost(rec.total_budget)}</span>
              {level === 2 && <Tag color="red" style={{ marginInlineEnd: 0 }}>已超限</Tag>}
              {level === 1 && <Tag color="orange" style={{ marginInlineEnd: 0 }}>预警</Tag>}
            </div>
            <Progress
              percent={Number(pct.toFixed(1))}
              size="small"
              strokeColor={ALERT_COLORS[level] ?? ALERT_COLORS[0]}
              showInfo={false}
              style={{ marginBottom: 0 }}
            />
            <div style={{ fontSize: 11, color: '#666' }}>
              已用 {formatCost(rec.used_usd)} · 预警 ≥{rec.effective_warn_pct ?? 80}%
            </div>
          </Space>
        )
      },
    },
    {
      title: '使用统计',
      render: (_: any, rec: VirtualKey) => (
        <div style={{ fontSize: 12 }}>
          <div>总请求: {rec.total_requests || 0}</div>
        </div>
      ),
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 160,
      render: (ts: number) => new Date(ts * 1000).toLocaleString('zh-CN', {
        year: 'numeric', 
        month: '2-digit', 
        day: '2-digit', 
        hour: '2-digit', 
        minute: '2-digit' 
      }),
    },
    {
      title: '最近使用',
      dataIndex: 'last_used_at',
      width: 160,
      render: (ts: number) => ts > 0 ? new Date(ts * 1000).toLocaleString('zh-CN', { 
        year: 'numeric', 
        month: '2-digit', 
        day: '2-digit', 
        hour: '2-digit', 
        minute: '2-digit' 
      }) : <span style={{ color: '#999' }}>从未使用</span>,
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
      width: 120,
      render: (_: any, rec: VirtualKey) => (
        <Space>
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
          <Form.Item
            label="名称"
            name="name"
            rules={[{ required: true, message: '请输入名称' }]}
          >
            <Input placeholder="例如: 团队A-生产环境" />
          </Form.Item>

          <Form.Item label="RPM 限制" name="rpm_limit">
            <InputNumber min={0} placeholder="0 = 无限制" style={{ width: '100%' }} />
          </Form.Item>

          <Form.Item label="总限额 (USD)" name="total_budget">
            <InputNumber min={0} precision={4} step={0.01} placeholder="0 = 无限制" style={{ width: '100%' }} />
          </Form.Item>

          <Form.Item
            label="预警阈值 (%)"
            name="warn_threshold_pct"
            tooltip="用量达到该比例时发送配额预警通知（在「设置 → 配额告警」里配置通知渠道）。留空或 0 表示继承全局阈值；用满额度固定按「超限」通知。"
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
    </div>
  )
}
