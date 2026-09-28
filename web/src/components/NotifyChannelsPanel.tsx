import { useEffect, useState } from 'react'
import {
  Alert, Button, Form, Input, Modal, Popconfirm, Select, Space, Switch, Table, Tag, Tooltip, message,
} from 'antd'
import { PlusOutlined, SendOutlined } from '@ant-design/icons'
import { api } from '../api'

type ChannelType = 'webhook' | 'feishu' | 'dingtalk' | 'wecom' | 'slack'

interface NotifyChannel {
  id: number
  name: string
  type: ChannelType
  url: string
  secret: string
  headers: string
  enabled: boolean
  last_status: string
  last_error: string
  last_sent_at: number
}

interface TestResult {
  ok: boolean
  status_code?: number
  latency_ms: number
  error?: string
}

const TYPE_OPTIONS: { value: ChannelType; label: string }[] = [
  { value: 'webhook', label: '通用 Webhook' },
  { value: 'feishu', label: '飞书' },
  { value: 'dingtalk', label: '钉钉' },
  { value: 'wecom', label: '企业微信' },
  { value: 'slack', label: 'Slack' },
]

const typeLabel = (t: string) => TYPE_OPTIONS.find((o) => o.value === t)?.label ?? t

// 只有飞书和钉钉的机器人支持加签；自定义请求头只对通用 Webhook / Slack 有意义。
const supportsSecret = (t: string) => t === 'feishu' || t === 'dingtalk'
const supportsHeaders = (t: string) => t === 'webhook' || t === 'slack'

const URL_HINTS: Record<ChannelType, string> = {
  webhook: '告警以 JSON POST 到这里：{event, level, vk_name, used_usd, budget_usd, pct, message, at}',
  feishu: '飞书群机器人 Webhook 地址（群设置 → 群机器人 → 添加 → 自定义机器人）',
  dingtalk: '钉钉群机器人 Webhook 地址（含 access_token，如 https://oapi.dingtalk.com/robot/send?access_token=xxx）',
  wecom: '企业微信群机器人 Webhook 地址（含 key 参数）',
  slack: 'Slack Incoming Webhook 地址',
}

const fmtTime = (ts: number) =>
  ts > 0
    ? new Date(ts * 1000).toLocaleString('zh-CN', {
        year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
      })
    : '—'

export default function NotifyChannelsPanel() {
  const [channels, setChannels] = useState<NotifyChannel[]>([])
  const [loading, setLoading] = useState(false)
  const [editing, setEditing] = useState<NotifyChannel | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState<number | 'draft' | null>(null)
  const [form] = Form.useForm()
  const type = Form.useWatch('type', form) as ChannelType | undefined

  const load = async () => {
    setLoading(true)
    try {
      setChannels(await api<NotifyChannel[]>('GET', '/api/notify-channels'))
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }
  useEffect(() => { load() }, [])

  const reportResult = (res: TestResult, what: string) => {
    if (res.ok) {
      message.success(`${what}成功，耗时 ${res.latency_ms} ms`)
      return
    }
    Modal.error({
      title: `${what}失败`,
      width: 560,
      content: (
        <pre style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-all', margin: 0, fontSize: 12 }}>
          {res.error || '未知错误'}
        </pre>
      ),
    })
  }

  const openCreate = () => {
    setEditing(null)
    form.resetFields()
    form.setFieldsValue({ type: 'webhook', enabled: true, url: '', name: '', secret: '', headers: '' })
    setModalOpen(true)
  }

  const openEdit = (rec: NotifyChannel) => {
    setEditing(rec)
    form.setFieldsValue({ ...rec })
    setModalOpen(true)
  }

  const submit = async () => {
    const values = await form.validateFields()
    setSaving(true)
    try {
      if (editing) {
        await api('PUT', `/api/notify-channels/${editing.id}`, values)
        message.success('已保存')
      } else {
        await api('POST', '/api/notify-channels', values)
        message.success('已创建')
      }
      setModalOpen(false)
      await load()
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  // 草稿测试：把表单当前值直接发一次样例告警，不必先保存。
  const testDraft = async () => {
    const values = await form.validateFields()
    setTesting('draft')
    try {
      reportResult(await api<TestResult>('POST', '/api/notify-channels/test', values), '发送测试')
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setTesting(null)
    }
  }

  const testSaved = async (rec: NotifyChannel) => {
    setTesting(rec.id)
    try {
      reportResult(await api<TestResult>('POST', `/api/notify-channels/${rec.id}/test`), '发送测试')
      await load() // 刷新「最近结果」
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setTesting(null)
    }
  }

  const toggle = async (rec: NotifyChannel, enabled: boolean) => {
    try {
      await api('PUT', `/api/notify-channels/${rec.id}`, { enabled })
      await load()
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const remove = async (rec: NotifyChannel) => {
    try {
      await api('DELETE', `/api/notify-channels/${rec.id}`)
      message.success('已删除')
      await load()
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const columns = [
    { title: '名称', dataIndex: 'name' },
    {
      title: '类型',
      dataIndex: 'type',
      width: 120,
      render: (t: string) => <Tag>{typeLabel(t)}</Tag>,
    },
    {
      title: '启用',
      dataIndex: 'enabled',
      width: 90,
      render: (v: boolean, rec: NotifyChannel) => (
        <Switch size="small" checked={v} onChange={(next) => toggle(rec, next)} />
      ),
    },
    {
      title: '最近发送',
      width: 220,
      render: (_: unknown, rec: NotifyChannel) => {
        if (!rec.last_status) return <span style={{ color: '#999' }}>未发送过</span>
        const ok = rec.last_status === 'ok'
        const tag = <Tag color={ok ? 'green' : 'red'}>{ok ? '成功' : '失败'}</Tag>
        return (
          <Space direction="vertical" size={0}>
            {ok ? tag : <Tooltip title={rec.last_error}>{tag}</Tooltip>}
            <span style={{ fontSize: 11, color: '#666' }}>{fmtTime(rec.last_sent_at)}</span>
          </Space>
        )
      },
    },
    {
      title: '操作',
      width: 190,
      render: (_: unknown, rec: NotifyChannel) => (
        <Space>
          <Button size="small" loading={testing === rec.id} onClick={() => testSaved(rec)}>测试</Button>
          <Button size="small" onClick={() => openEdit(rec)}>编辑</Button>
          <Popconfirm title="删除该渠道？" onConfirm={() => remove(rec)} okText="删除" cancelText="取消">
            <Button size="small" danger>删除</Button>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 8 }}>
        <div style={{ fontSize: 15, fontWeight: 500, color: '#171717' }}>通知渠道</div>
        <Button icon={<PlusOutlined />} onClick={openCreate}>新增渠道</Button>
      </div>
      <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px', marginBottom: 12 }}>
        用量跨过阈值时向全部启用的渠道发送告警。未配置渠道时不会外发任何通知（仪表盘与虚拟密钥列表仍会显示预警状态）。
      </div>
      <Table
        rowKey="id"
        size="small"
        loading={loading}
        columns={columns}
        dataSource={channels}
        pagination={false}
        locale={{ emptyText: '还没有通知渠道' }}
      />

      <Modal
        open={modalOpen}
        title={editing ? '编辑通知渠道' : '新增通知渠道'}
        onCancel={() => setModalOpen(false)}
        width={620}
        footer={[
          <Button key="test" icon={<SendOutlined />} loading={testing === 'draft'} onClick={testDraft}>
            发送测试
          </Button>,
          <Button key="cancel" onClick={() => setModalOpen(false)}>取消</Button>,
          <Button key="ok" type="primary" loading={saving} onClick={submit}>保存</Button>,
        ]}
      >
        <Form form={form} layout="vertical" style={{ marginTop: 16 }}>
          <Form.Item label="名称" name="name" rules={[{ required: true, message: '请输入名称' }]}>
            <Input placeholder="如 运维群" />
          </Form.Item>
          <Form.Item label="类型" name="type" rules={[{ required: true }]}>
            <Select options={TYPE_OPTIONS} />
          </Form.Item>
          <Form.Item
            label="Webhook 地址"
            name="url"
            rules={[
              { required: true, message: '请输入 Webhook 地址' },
              { pattern: /^https?:\/\/.+/i, message: '必须是 http:// 或 https:// 开头的完整地址' },
            ]}
          >
            <Input placeholder="https://..." />
          </Form.Item>
          <div style={{ color: '#8f8f8f', fontSize: 12, marginTop: -16, marginBottom: 16 }}>
            {URL_HINTS[(type ?? 'webhook') as ChannelType]}
          </div>

          {supportsSecret(type ?? '') && (
            <Form.Item label="加签密钥（可选）" name="secret">
              <Input.Password placeholder="机器人安全设置里的签名密钥，留空表示未开启加签" />
            </Form.Item>
          )}
          {supportsHeaders(type ?? '') && (
            <Form.Item
              label="自定义请求头（可选）"
              name="headers"
              rules={[{
                validator: (_r, v: string) => {
                  if (!v || !v.trim()) return Promise.resolve()
                  try {
                    const parsed = JSON.parse(v)
                    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) return Promise.resolve()
                    return Promise.reject(new Error('必须是 JSON 对象，如 {"Authorization":"Bearer xxx"}'))
                  } catch {
                    return Promise.reject(new Error('不是合法 JSON'))
                  }
                },
              }]}
            >
              <Input.TextArea rows={2} placeholder={'{"Authorization":"Bearer xxx"}'} />
            </Form.Item>
          )}
          <Form.Item label="启用" name="enabled" valuePropName="checked">
            <Switch />
          </Form.Item>
          <Alert
            type="info"
            showIcon
            message="「发送测试」会立刻向该地址发一条样例告警，用于确认地址与加签是否正确；测试结果也会记入渠道的「最近发送」。"
          />
        </Form>
      </Modal>
    </div>
  )
}
