import { useEffect, useState } from 'react'
import {
  Alert, Button, Drawer, Form, Input, InputNumber, Modal, Popconfirm, Select, Space, Table, Tag, Tooltip, Typography, message,
} from 'antd'
import { PlusOutlined, ReloadOutlined, ToolOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { api } from '../api'
import StatusTag from '../components/StatusTag'

interface MCPTool {
  name: string
  description?: string
  inputSchema?: Record<string, unknown>
}

interface MCPBackend {
  id: number
  name: string
  target_url: string
  api_key: string
  timeout_ms: number
  status: string
  remark: string
  tools: MCPTool[]
  tool_count: number
  tools_synced_at: number
  created_at: number
  updated_at: number
}

interface ProbeResult {
  ok: boolean
  server_info?: { name?: string; version?: string; [k: string]: unknown }
  protocol_version?: string
  tools: MCPTool[]
  latency_ms: number
  error?: string
}

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

export default function McpBackendsPage() {
  const [rows, setRows] = useState<MCPBackend[]>([])
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<MCPBackend | null>(null)
  const [form] = Form.useForm()
  const [probing, setProbing] = useState(false)
  const [probe, setProbe] = useState<ProbeResult | null>(null)
  const [probeValid, setProbeValid] = useState(false)
  const [saving, setSaving] = useState(false)
  const [toolsOf, setToolsOf] = useState<MCPBackend | null>(null)
  const [refreshingId, setRefreshingId] = useState<number | null>(null)

  const load = async () => {
    try {
      const data = await api<MCPBackend[]>('GET', '/api/mcp-backends')
      setRows(data)
      setToolsOf((cur) => (cur ? data.find((b) => b.id === cur.id) ?? cur : cur))
    } catch (e: unknown) {
      message.error(errText(e))
    }
  }

  useEffect(() => { load() }, [])

  const resetProbe = (valid: boolean) => {
    setProbe(null)
    setProbeValid(valid)
  }

  const openForm = (b?: MCPBackend) => {
    setEditing(b ?? null)
    form.resetFields()
    if (b) {
      form.setFieldsValue({
        name: b.name,
        target_url: b.target_url,
        api_key: b.api_key,
        timeout_ms: b.timeout_ms,
        status: b.status,
        remark: b.remark,
      })
      resetProbe(true)
    } else {
      resetProbe(false)
    }
    setOpen(true)
  }

  const testConnection = async () => {
    try {
      await form.validateFields(['target_url', 'timeout_ms'])
    } catch {
      return
    }
    const values = form.getFieldsValue()
    setProbing(true)
    try {
      const res = await api<ProbeResult>('POST', '/api/mcp-backends/probe', {
        target_url: values.target_url,
        api_key: values.api_key ?? '',
        timeout_ms: values.timeout_ms,
      })
      setProbe(res)
      setProbeValid(res.ok)
      if (res.ok) {
        message.success(`已连通，发现 ${res.tools?.length ?? 0} 个工具（${res.latency_ms}ms）`)
      } else {
        message.error(res.error || '连接失败')
      }
    } catch (e: unknown) {
      setProbe({ ok: false, tools: [], latency_ms: 0, error: errText(e) })
      setProbeValid(false)
      message.error(errText(e))
    } finally {
      setProbing(false)
    }
  }

  const submit = async () => {
    const values = await form.validateFields()
    if (!probeValid) {
      message.warning('请先测试连接，确认能解析出 MCP 工具后再保存')
      return
    }
    setSaving(true)
    try {
      if (editing) {
        await api('PUT', `/api/mcp-backends/${editing.id}`, values)
      } else {
        await api('POST', '/api/mcp-backends', values)
      }
      message.success('已保存')
      setOpen(false)
      load()
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setSaving(false)
    }
  }

  const deleteBackend = async (id: number) => {
    try {
      await api('DELETE', `/api/mcp-backends/${id}`)
      message.success('已删除')
      if (toolsOf?.id === id) setToolsOf(null)
      load()
    } catch (e: unknown) {
      message.error(errText(e))
    }
  }

  const refreshTools = async (b: MCPBackend) => {
    setRefreshingId(b.id)
    try {
      const res = await api<ProbeResult>('POST', `/api/mcp-backends/${b.id}/probe`)
      if (!res.ok) {
        message.error(res.error || '刷新工具失败')
        return
      }
      message.success(`已刷新，${res.tools?.length ?? 0} 个工具`)
      await load()
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setRefreshingId(null)
    }
  }

  const renderTools = (tools: MCPTool[] | undefined) => {
    const list = tools ?? []
    if (list.length === 0) {
      return <Typography.Text type="secondary">已连通，该 Server 未声明工具</Typography.Text>
    }
    return (
      <div>
        {list.map((t) => (
          <Tooltip key={t.name} title={t.description || t.name}>
            <Tag style={{ marginBottom: 4 }}>{t.name}</Tag>
          </Tooltip>
        ))}
      </div>
    )
  }

  return (
    <div>
      <div style={{ marginBottom: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
        <h2 style={{ margin: 0 }}>MCP</h2>
        <Button type="primary" icon={<PlusOutlined />} onClick={() => openForm()}>新增 MCP</Button>
      </div>

      <Table<MCPBackend> rowKey="id" dataSource={rows} pagination={{ pageSize: 20 }}>
        <Table.Column title="ID" dataIndex="id" width={60} />
        <Table.Column title="名称" dataIndex="name" render={(v) => <code>{v}</code>} />
        <Table.Column title="目标 URL" dataIndex="target_url" ellipsis />
        <Table.Column title="工具" dataIndex="tool_count" width={90} render={(n: number, b: MCPBackend) => (
          <Button type="link" size="small" style={{ padding: 0 }} onClick={() => setToolsOf(b)}>
            {n ?? 0}
          </Button>
        )} />
        <Table.Column title="超时(ms)" dataIndex="timeout_ms" width={100} />
        <Table.Column title="状态" dataIndex="status" width={80} render={(v) => (
          v === 'active' ? <StatusTag tone="ok">启用</StatusTag> : <StatusTag tone="mute">禁用</StatusTag>
        )} />
        <Table.Column title="备注" dataIndex="remark" ellipsis />
        <Table.Column title="操作" width={220} render={(_, b: MCPBackend) => (
          <Space>
            <Button size="small" icon={<ToolOutlined />} onClick={() => setToolsOf(b)}>工具</Button>
            <Button size="small" onClick={() => openForm(b)}>编辑</Button>
            <Popconfirm title="确认删除该后端？" onConfirm={() => deleteBackend(b.id)}>
              <Button size="small" danger>删除</Button>
            </Popconfirm>
          </Space>
        )} />
      </Table>

      <Modal
        title={editing ? '编辑 MCP' : '新增 MCP'}
        open={open}
        onOk={submit}
        onCancel={() => setOpen(false)}
        destroyOnHidden
        width={640}
        okButtonProps={{ disabled: !probeValid, loading: saving }}
        okText={probeValid ? '保存' : '请先测试连接'}
      >
        <Form
          form={form}
          layout="vertical"
          style={{ marginTop: 16 }}
          onValuesChange={(changed) => {
            if ('target_url' in changed || 'api_key' in changed) {
              resetProbe(false)
            }
          }}
        >
          <Form.Item
            name="name"
            label="名称"
            rules={[{ required: true, message: '请输入名称' }]}
            extra="唯一标识，不能包含双下划线(__)"
          >
            <Input placeholder="如 filesystem" />
          </Form.Item>
          <Form.Item
            name="target_url"
            label="目标 URL"
            rules={[{ required: true, message: '请输入目标 URL' }]}
            extra="MCP Server 的 Streamable HTTP 端点（POST JSON-RPC）"
          >
            <Input placeholder="https://mcp-server.example.com/mcp" />
          </Form.Item>
          <Form.Item
            name="api_key"
            label="API Key"
            extra="如果后端需要鉴权，填写 Bearer token"
          >
            <Input.Password placeholder="可选" />
          </Form.Item>
          <Form.Item
            name="timeout_ms"
            label="超时(毫秒)"
            initialValue={30000}
            rules={[{ required: true, message: '请输入超时时间' }]}
          >
            <InputNumber min={1000} max={300000} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="status" label="状态" initialValue="active">
            <Select options={[
              { value: 'active', label: '启用' },
              { value: 'disabled', label: '禁用' },
            ]} />
          </Form.Item>
          <Form.Item name="remark" label="备注">
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item>
            <Button icon={<ToolOutlined />} loading={probing} onClick={testConnection}>
              测试连接
            </Button>
          </Form.Item>
        </Form>
        {probe && (
          probe.ok ? (
            <Alert
              type="success"
              showIcon
              message={`已连通${probe.server_info?.name ? `：${probe.server_info.name}` : ''}（${probe.latency_ms}ms）`}
              description={renderTools(probe.tools)}
            />
          ) : (
            <Alert type="error" showIcon message="连接失败" description={probe.error || '无法解析 MCP 工具'} />
          )
        )}
      </Modal>

      <Drawer
        title={toolsOf ? `${toolsOf.name} 的工具` : '工具'}
        open={!!toolsOf}
        onClose={() => setToolsOf(null)}
        width={520}
        extra={toolsOf && (
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={refreshingId === toolsOf.id}
            onClick={() => refreshTools(toolsOf)}
          >
            刷新
          </Button>
        )}
      >
        {toolsOf && (
          <Space direction="vertical" style={{ width: '100%' }} size="middle">
            <Typography.Text type="secondary">
              {toolsOf.tools_synced_at
                ? `上次同步 ${dayjs(toolsOf.tools_synced_at * 1000).format('YYYY-MM-DD HH:mm:ss')}`
                : '尚未同步，点刷新探测工具列表'}
            </Typography.Text>
            {(toolsOf.tools ?? []).length === 0 ? (
              <Typography.Text type="secondary">暂无工具</Typography.Text>
            ) : (toolsOf.tools ?? []).map((t) => (
              <div key={t.name} style={{ borderBottom: '1px solid #f0f0f0', paddingBottom: 12 }}>
                <Typography.Text code>{t.name}</Typography.Text>
                {t.description && (
                  <Typography.Paragraph type="secondary" style={{ margin: '4px 0 0' }}>
                    {t.description}
                  </Typography.Paragraph>
                )}
                {t.inputSchema && Object.keys(t.inputSchema).length > 0 && (
                  <pre style={{ marginTop: 8, fontSize: 12, background: '#fafafa', padding: 8, overflow: 'auto' }}>
                    {JSON.stringify(t.inputSchema, null, 2)}
                  </pre>
                )}
              </div>
            ))}
          </Space>
        )}
      </Drawer>
    </div>
  )
}
