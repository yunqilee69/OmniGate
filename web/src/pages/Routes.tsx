import { useEffect, useMemo, useState } from 'react'
import {
  Button, Checkbox, Form, Input, InputNumber, Modal, Popconfirm, Progress, Select, Space, Table, Tag,
  Tabs, Tooltip, Typography, message,
} from 'antd'
import { PlusOutlined, DeleteOutlined, CodeOutlined } from '@ant-design/icons'
import { api } from '../api'
import StatusTag from '../components/StatusTag'
import {
  ENDPOINT_META, ENDPOINT_ORDER, FAMILY_KEYS,
  endpointFamily, familyDefaultEndpoint, familyLabel,
} from '../constants/endpoints'

interface Target {
  id: number
  model_id: number
  model_name: string
  provider_name: string
  weight: number
}

interface McpTool {
  name: string
  description?: string
}

interface McpTarget {
  id: number
  mcp_backend_id: number
  backend_name: string
  target_url: string
  status: string
  exposed_tools: string[]
  exposed_all: boolean
}

interface Route {
  id: number
  name: string
  endpoint: string
  fallback_model_id: number
  remark: string
  targets: Target[]
  mcp_targets: McpTarget[]
}

interface Model { id: number; name: string; provider_id: number; protocol: string; type: string }
interface Provider { id: number; name: string }
interface MCPBackend {
  id: number
  name: string
  target_url: string
  status: string
  tools?: McpTool[]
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
const errorMessage = (e: unknown) => (e instanceof Error ? e.message : String(e))

const healthById = (health: HealthModel[], id: number) => health.find((m) => m.id === id)

const hasBannedKeys = (h?: HealthModel) =>
  !!h?.key_stats && (h.key_stats.disabled > 0 || h.key_stats.cooldown > 0)

const targetStatusTag = (h?: HealthModel) => {
  if (!h) return <StatusTag tone="mute">未知</StatusTag>
  if (h.status === 'active') {
    if (hasBannedKeys(h)) return <StatusTag tone="warn">部分禁用</StatusTag>
    return <StatusTag tone="ok">正常</StatusTag>
  }
  if (h.status === 'cooldown') {
    const remain = h.cooldown_until - Math.floor(Date.now() / 1000)
    return (
      <Tooltip title={h.disable_reason || '全部密钥冷却中'}>
        <StatusTag tone="warn">限流冷却{remain > 0 ? ` ${remain}s` : ''}</StatusTag>
      </Tooltip>
    )
  }
  if (h.status === 'no_key') {
    const unbound = !h.key_stats || h.key_stats.total === 0
    return (
      <Tooltip title={h.disable_reason || (unbound ? '未绑定密钥' : '无活跃密钥')}>
        <StatusTag tone={unbound ? 'mute' : 'error'}>{unbound ? '未绑定' : '不可用'}</StatusTag>
      </Tooltip>
    )
  }
  return <Tooltip title={h.disable_reason}><StatusTag tone="error">不可用</StatusTag></Tooltip>
}

const modelNeedsUnban = (h?: HealthModel) => {
  if (!h) return false
  if (h.status === 'disabled' || h.status === 'cooldown') return true
  if (h.status === 'no_key' && (h.key_stats?.total ?? 0) > 0) return true
  return hasBannedKeys(h)
}

const routeHealthSummary = (r: Route, health: HealthModel[]) => {
  if (r.endpoint === 'mcp') {
    const disabled = (r.mcp_targets ?? []).filter((t) => t.status !== 'active').length
    return { cooldown: 0, disabled, partial: 0, total: r.mcp_targets?.length || 0 }
  }
  let cooldown = 0
  let disabled = 0
  let partial = 0
  for (const t of r.targets ?? []) {
    const h = healthById(health, t.model_id)
    const st = h?.status
    if (st === 'cooldown') cooldown++
    else if (st && st !== 'active') disabled++
    else if (hasBannedKeys(h)) partial++
  }
  return { cooldown, disabled, partial, total: r.targets?.length || 0 }
}

const keyStatsText = (h?: HealthModel) => {
  if (!h?.key_stats || h.key_stats.total === 0) {
    return <span style={{ color: '#8f8f8f' }}>无密钥</span>
  }
  const { total, active, cooldown, disabled } = h.key_stats
  return (
    <span style={{ fontSize: 12 }}>
      {active > 0 && <span style={{ color: '#52c41a', marginRight: 8 }}>正常 {active}</span>}
      {cooldown > 0 && <span style={{ color: '#faad14', marginRight: 8 }}>限流 {cooldown}</span>}
      {disabled > 0 && <span style={{ color: '#cf1322', marginRight: 8 }}>禁用 {disabled}</span>}
      <span style={{ color: '#8f8f8f' }}>共 {total}</span>
    </span>
  )
}


export default function RoutesPage() {
  const [rows, setRows] = useState<Route[]>([])
  const [models, setModels] = useState<Model[]>([])
  const [providers, setProviders] = useState<Provider[]>([])
  const [mcpBackends, setMcpBackends] = useState<MCPBackend[]>([])
  const [health, setHealth] = useState<HealthModel[]>([])
  const [toggling, setToggling] = useState<number | null>(null)
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<Route | null>(null)
  const [exampleRoute, setExampleRoute] = useState<Route | null>(null)
  const [tab, setTab] = useState('chat')
  const [form] = Form.useForm()

  const load = async () => {
    try {
      const [rs, ms, ps, mbs, h] = await Promise.all([
        api('GET', '/api/routes'),
        api('GET', '/api/models'),
        api('GET', '/api/providers'),
        api('GET', '/api/mcp-backends'),
        api('GET', '/api/health'),
      ])
      setRows(rs)
      setModels(ms)
      setProviders(ps)
      setMcpBackends(mbs)
      setHealth(h.models ?? [])
    } catch (e) {
      message.error(errorMessage(e))
    }
  }
  useEffect(() => { load() }, [])
  useEffect(() => {
    const t = setInterval(async () => {
      try {
        const h = await api('GET', '/api/health')
        setHealth(h.models ?? [])
      } catch {
        /* 轮询失败不打断页面 */
      }
    }, 10000)
    return () => clearInterval(t)
  }, [])

  const toggleModel = async (modelId: number, enable: boolean) => {
    setToggling(modelId)
    try {
      await api('POST', `/api/models/${modelId}/${enable ? 'enable' : 'disable'}`)
      message.success(enable ? '已解禁' : '已禁用')
      const h = await api('GET', '/api/health')
      setHealth(h.models ?? [])
    } catch (e) {
      message.error(errorMessage(e))
    } finally {
      setToggling(null)
    }
  }

  const openForm = (r?: Route, family?: string) => {
    setEditing(r ?? null)
    form.resetFields()
    if (r) {
      form.setFieldsValue({
        name: r.name,
        endpoint: r.endpoint,
        fallback_model_id: r.fallback_model_id || 0,
        remark: r.remark,
        targets: r.targets?.map((t) => ({ model_id: t.model_id, weight: t.weight })) || [],
        mcp_targets: r.mcp_targets?.map((t) => ({
          mcp_backend_id: t.mcp_backend_id,
          exposed_all: t.exposed_all !== false,
          exposed_tools: t.exposed_all ? undefined : (t.exposed_tools ?? []),
        })) || [],
      })
    } else if (family) {
      form.setFieldsValue({ endpoint: familyDefaultEndpoint(family), fallback_model_id: 0 })
    }
    setOpen(true)
  }

  const submit = async () => {
    const values = await form.validateFields()
    const endpoint = values.endpoint || 'completions'
    const payload: Record<string, unknown> = {
      name: values.name,
      endpoint: values.endpoint,
      fallback_model_id: endpoint === 'mcp' ? 0 : Number(values.fallback_model_id || 0),
      remark: values.remark,
    }
    if (endpoint === 'mcp') {
      payload.mcp_targets = (values.mcp_targets ?? []).map((t: { mcp_backend_id: number; exposed_all?: boolean; exposed_tools?: string[] }) => ({
        mcp_backend_id: Number(t.mcp_backend_id),
        exposed_tools: t.exposed_all === false ? (t.exposed_tools ?? []) : null,
      }))
    } else {
      payload.targets = (values.targets ?? []).map((t: { model_id: number; weight: number }) => ({
        model_id: Number(t.model_id),
        weight: Number(t.weight),
      }))
    }
    try {
      if (editing) {
        await api('PUT', `/api/routes/${editing.id}`, payload)
      } else {
        await api('POST', '/api/routes', payload)
      }
      message.success('已保存（即时生效）')
      setOpen(false)
      load()
    } catch (e) {
      message.error(errorMessage(e))
    }
  }

  const modelName = (id: number) => {
    const m = models.find((x) => x.id === id)
    if (!m) return `#${id}`
    const p = providers.find((x) => x.id === m.provider_id)
    return `${p?.name ?? ''} / ${m.name}`
  }

  const targetPercent = (t: Target, all: Target[]) => {
    const sum = all.reduce((s, x) => s + x.weight, 0)
    return sum > 0 ? Math.round((t.weight / sum) * 1000) / 10 : 0
  }

  // 按家族分组：对话合 completions/messages/responses，其余一对一
  const grouped = useMemo(() => {
    const g: Record<string, Route[]> = {}
    for (const r of rows) {
      const k = endpointFamily(r.endpoint || 'completions')
      if (!g[k]) g[k] = []
      g[k].push(r)
    }
    return g
  }, [rows])

  const tabKeys = useMemo(() => {
    const unknown = Object.keys(grouped).filter((k) => !FAMILY_KEYS.includes(k)).sort()
    return [...FAMILY_KEYS, ...unknown]
  }, [grouped])

  const activeKey = tabKeys.includes(tab) ? tab : FAMILY_KEYS[0]

  const renderTable = (key: string, list: Route[]) => (
    <Table<Route> rowKey="id" dataSource={list} rowClassName={(r) => routeHealthSummary(r, health).disabled > 0 ? 'log-row-error' : ''} expandable={{
      expandedRowRender: (r) => {
        if (r.endpoint === 'mcp') {
          return (
            <Table<McpTarget> rowKey="id" dataSource={r.mcp_targets} pagination={false} size="small">
              <Table.Column title="MCP" dataIndex="backend_name" />
              <Table.Column title="目标 URL" dataIndex="target_url" ellipsis />
              <Table.Column title="暴露工具" render={(_, t: McpTarget) => (
                t.exposed_all
                  ? <Typography.Text type="secondary">全部</Typography.Text>
                  : (t.exposed_tools ?? []).length === 0
                    ? <Typography.Text type="secondary">无</Typography.Text>
                    : (t.exposed_tools ?? []).map((name) => <Tag key={name}>{name}</Tag>)
              )} />
              <Table.Column title="状态" dataIndex="status" width={80} render={(v) => (
                <span style={{ color: v === 'active' ? '#52c41a' : '#999' }}>{v === 'active' ? '启用' : '禁用'}</span>
              )} />
            </Table>
          )
        }
        return (
          <Table<Target>
            rowKey="id"
            dataSource={r.targets}
            pagination={false}
            size="small"
            rowClassName={(t) => {
              const st = healthById(health, t.model_id)?.status
              return st && st !== 'active' && st !== 'cooldown' ? 'log-row-error' : ''
            }}
          >
            <Table.Column title="目标模型" render={(_, t: Target) => `${t.provider_name} / ${t.model_name}`} />
            <Table.Column title="权重" dataIndex="weight" width={80} />
            <Table.Column title="流量占比" width={180} render={(_, t: Target) => (
              <Progress percent={targetPercent(t, r.targets)} size="small" />
            )} />
            <Table.Column title="密钥" width={180} render={(_, t: Target) => keyStatsText(healthById(health, t.model_id))} />
            <Table.Column title="状态" width={120} render={(_, t: Target) => targetStatusTag(healthById(health, t.model_id))} />
            <Table.Column
              title="操作"
              width={90}
              render={(_, t: Target) => {
                const h = healthById(health, t.model_id)
                if (!h || (h.status === 'no_key' && (h.key_stats?.total ?? 0) === 0)) {
                  return <span style={{ color: '#8f8f8f' }}>-</span>
                }
                if (modelNeedsUnban(h)) {
                  return (
                    <Button
                      size="small"
                      type="primary"
                      danger
                      ghost
                      loading={toggling === t.model_id}
                      onClick={() => toggleModel(t.model_id, true)}
                    >
                      解禁
                    </Button>
                  )
                }
                return (
                  <Popconfirm title="禁用后该模型将不再被路由选中，确认？" onConfirm={() => toggleModel(t.model_id, false)}>
                    <Button size="small" loading={toggling === t.model_id}>禁用</Button>
                  </Popconfirm>
                )
              }}
            />
            {r.fallback_model_id ? (
              <Table.Column title="兜底模型" width={220} render={() => modelName(r.fallback_model_id)} />
            ) : null}
          </Table>
        )
      },
    }} locale={{ emptyText: (
      <Typography.Text type="secondary">
        暂无{familyLabel(key)}路由，点击右上角「新增路由」创建
      </Typography.Text>
    ) }}>
      <Table.Column title="ID" dataIndex="id" width={60} />
      <Table.Column title="模型别名" dataIndex="name" render={(v) => <code>{v}</code>} />
      {key === 'chat' ? (
        <Table.Column title="端点" dataIndex="endpoint" width={120} render={(v: string) => v || 'completions'} />
      ) : null}
      <Table.Column title="映射路径" render={(_, r: Route) => <code>{routePath(r)}</code>} width={200} />
      <Table.Column title="目标数" render={(_, r: Route) => r.endpoint === 'mcp' ? r.mcp_targets?.length || 0 : r.targets?.length || 0} width={80} />
      <Table.Column title="健康" width={150} render={(_, r: Route) => {
        const { cooldown, disabled, partial, total } = routeHealthSummary(r, health)
        if (total === 0) return <span style={{ color: '#8f8f8f' }}>-</span>
        if (disabled === 0 && cooldown === 0 && partial === 0) return <StatusTag tone="ok">正常</StatusTag>
        const parts: string[] = []
        if (disabled > 0) parts.push(`${disabled} 不可用`)
        if (cooldown > 0) parts.push(`${cooldown} 冷却`)
        if (partial > 0) parts.push(`${partial} 部分`)
        return (
          <Tooltip title={r.endpoint === 'mcp' ? '展开查看目标状态' : '展开查看目标并解禁'}>
            <StatusTag tone={disabled > 0 ? 'error' : 'warn'}>{parts.join(' · ')}</StatusTag>
          </Tooltip>
        )
      }} />
      <Table.Column title="备注" dataIndex="remark" ellipsis />
      <Table.Column title="操作" width={230} render={(_, r: Route) => (
        <Space>
          <Tooltip title="获取请求命令，改模型名即可直接调用">
            <Button size="small" icon={<CodeOutlined />} onClick={() => setExampleRoute(r)}>请求示例</Button>
          </Tooltip>
          <Button size="small" onClick={() => openForm(r)}>编辑</Button>
          <Popconfirm title="确认删除该路由？" onConfirm={async () => {
            try { await api('DELETE', `/api/routes/${r.id}`); load() } catch (e) { message.error(errorMessage(e)) }
          }}>
            <Button size="small" danger>删除</Button>
          </Popconfirm>
        </Space>
      )} />
    </Table>
  )

  return (
    <div>
      <Tabs
        activeKey={activeKey}
        onChange={setTab}
        items={tabKeys.map((k) => ({
          key: k,
          label: familyLabel(k),
          children: renderTable(k, grouped[k] ?? []),
        }))}
        tabBarExtraContent={{
          right: (
            <Button type="primary" icon={<PlusOutlined />} onClick={() => openForm(undefined, activeKey)}>新增路由</Button>
          ),
        }}
      />

      <RequestExample route={exampleRoute} onClose={() => setExampleRoute(null)} />

      <Modal title={editing ? '编辑路由' : '新增路由'} open={open} onOk={submit} onCancel={() => setOpen(false)} destroyOnHidden width={720}>
        <Form form={form} layout="vertical">
          <Form.Item name="name" label="模型别名（客户端 model 参数填写）" rules={[{ required: true }]}>
            <Input placeholder="如 glm" />
          </Form.Item>
          <Form.Item
            name="endpoint"
            label="端点类型"
            initialValue="completions"
            rules={[{ required: true }]}
            extra="决定代理路径与协议：对话走 completions/messages/responses，向量/重排/生图/语音/视频走专用模型，MCP 走工具聚合"
          >
            <Select
              options={ENDPOINT_ORDER.map((k) => ({
                value: k,
                label: `${familyLabel(endpointFamily(k))} · ${k} — ${ENDPOINT_META[k].path}${ENDPOINT_META[k].hint ? `（${ENDPOINT_META[k].hint}）` : ''}`,
              }))}
            />
          </Form.Item>
          <Form.Item noStyle shouldUpdate={(prev, cur) => prev.endpoint !== cur.endpoint || prev.fallback_model_id !== cur.fallback_model_id}>
            {({ getFieldValue }) => {
              const ep = getFieldValue('endpoint') || 'completions'
              if (ep === 'mcp') return null
              // 与后端 validateFallbackModel 同口径：协议匹配端点 + 类型匹配端点家族。
              const requiredProtocol = ep === 'messages' ? 'messages' : ep === 'responses' ? 'responses' : 'completions'
              const fbModels = models.filter((m) => {
                if (m.protocol !== requiredProtocol) return false
                if (ep === 'embedding') return m.type === 'embedding'
                if (ep === 'rerank') return m.type === 'rerank'
                if (ep === 'image') return m.type === 'image'
                if (ep === 'tts') return m.type === 'tts'
                if (ep === 'stt') return m.type === 'stt'
                if (ep === 'video') return m.type === 'video'
                return m.type === 'chat'
              })
              const fbOptions = fbModels.map((m) => ({ value: m.id, label: modelName(m.id) }))
              // 已配置的模型可能因禁用/协议变更不再匹配，补进选项保证回显名称而非裸 ID。
              const current = getFieldValue('fallback_model_id')
              if (current && current !== 0 && !fbOptions.some((o) => o.value === current)) {
                const m = models.find((x) => x.id === current)
                if (m) fbOptions.unshift({ value: m.id, label: modelName(m.id) })
              }
              return (
                <Form.Item
                  name="fallback_model_id"
                  initialValue={0}
                  label="兜底模型"
                  extra="该路由所有目标模型与密钥都不可用时，自动使用此模型（单次尝试，不重试）"
                >
                  <Select
                    showSearch
                    optionFilterProp="label"
                    filterOption={(input, option) => (option?.label ?? '').toLowerCase().includes(input.toLowerCase())}
                    options={[{ value: 0, label: '不启用' }, ...fbOptions]}
                  />
                </Form.Item>
              )
            }}
          </Form.Item>
          <Form.Item noStyle shouldUpdate={(prev, cur) => prev.endpoint !== cur.endpoint || prev.mcp_targets !== cur.mcp_targets}>
            {({ getFieldValue }) => {
              const endpoint = getFieldValue('endpoint') || 'completions'
              if (endpoint === 'mcp') {
                const activeBackends = mcpBackends.filter((b) => b.status === 'active')
                return (
                  <Form.Item label="MCP" extra="每个后端可勾选对外暴露的工具；不勾选「暴露全部」时，未选中的工具不会出现在 /v1/mcp 的 tools/list 里">
                    <Form.List name="mcp_targets">
                      {(fields, { add, remove }) => (
                        <>
                          {fields.map((field) => {
                            const backendID = getFieldValue(['mcp_targets', field.name, 'mcp_backend_id']) as number | undefined
                            const backend = mcpBackends.find((b) => b.id === backendID)
                            const tools = backend?.tools ?? []
                            const exposeAll = getFieldValue(['mcp_targets', field.name, 'exposed_all']) !== false
                            return (
                              <div key={field.key} style={{ marginBottom: 12, padding: 12, border: '1px solid #f0f0f0', borderRadius: 8 }}>
                                <Space align="baseline" style={{ display: 'flex', marginBottom: 8 }}>
                                  <Form.Item name={[field.name, 'mcp_backend_id']} rules={[{ required: true, message: '选择后端' }]} noStyle>
                                    <Select
                                      placeholder="选择 MCP"
                                      style={{ width: 480 }}
                                      options={activeBackends.map((b) => ({
                                        value: b.id,
                                        label: `${b.name} — ${b.target_url}`,
                                      }))}
                                      showSearch
                                      optionFilterProp="label"
                                      onChange={() => {
                                        form.setFieldValue(['mcp_targets', field.name, 'exposed_all'], true)
                                        form.setFieldValue(['mcp_targets', field.name, 'exposed_tools'], undefined)
                                      }}
                                    />
                                  </Form.Item>
                                  <DeleteOutlined onClick={() => remove(field.name)} />
                                </Space>
                                <Form.Item name={[field.name, 'exposed_all']} valuePropName="checked" initialValue={true} style={{ marginBottom: 8 }}>
                                  <Checkbox>暴露全部工具（含后续新增）</Checkbox>
                                </Form.Item>
                                {!exposeAll && (
                                  <Form.Item
                                    name={[field.name, 'exposed_tools']}
                                    rules={[{ required: true, type: 'array', min: 1, message: '至少选择一个工具' }]}
                                    extra={tools.length === 0 ? '该 MCP 尚未同步到工具，请先到 MCP 页刷新' : undefined}
                                    style={{ marginBottom: 0 }}
                                  >
                                    <Select
                                      mode="multiple"
                                      placeholder="选择要暴露的工具"
                                      options={tools.map((t) => ({
                                        value: t.name,
                                        label: t.description ? `${t.name} — ${t.description}` : t.name,
                                      }))}
                                      disabled={tools.length === 0}
                                    />
                                  </Form.Item>
                                )}
                              </div>
                            )
                          })}
                          <Button
                            type="dashed"
                            block
                            icon={<PlusOutlined />}
                            onClick={() => add({ exposed_all: true })}
                            disabled={activeBackends.length === 0}
                          >
                            添加 MCP{activeBackends.length === 0 ? '（无可用后端，请先在 MCP 页面创建）' : ''}
                          </Button>
                        </>
                      )}
                    </Form.List>
                  </Form.Item>
                )
              }
              return (
                <Form.Item label="目标模型与权重">
                  <Form.List name="targets">
                    {(fields, { add, remove }) => (
                      <Form.Item noStyle shouldUpdate={(prev, cur) => prev.endpoint !== cur.endpoint || prev.targets !== cur.targets}>
                        {({ getFieldValue }) => {
                          const endpoint = getFieldValue('endpoint') || 'completions'
                          const requiredProtocol = endpoint === 'messages' ? 'messages' : endpoint === 'responses' ? 'responses' : 'completions'
                          const targets = getFieldValue('targets') || []
                          const selectedModelIds = new Set(targets.map((t: any) => t?.model_id).filter(Boolean))
                          const filteredModels = models.filter((m) => {
                            if (m.protocol !== requiredProtocol) return false
                            if (endpoint === 'embedding') return m.type === 'embedding'
                            if (endpoint === 'rerank') return m.type === 'rerank'
                            if (endpoint === 'image') return m.type === 'image'
                            if (endpoint === 'tts') return m.type === 'tts'
                            if (endpoint === 'stt') return m.type === 'stt'
                            if (endpoint === 'video') return m.type === 'video'
                            return m.type === 'chat'
                          })
                          
                          return (
                            <>
                              {fields.map((field) => {
                                const currentModelId = getFieldValue(['targets', field.name, 'model_id'])
                                const availableForThisField = filteredModels.filter(
                                  (m) => m.id === currentModelId || !selectedModelIds.has(m.id)
                                )
                                
                                return (
                                  <Space key={field.key} align="baseline" style={{ display: 'flex', marginBottom: 8 }}>
                                    <Form.Item name={[field.name, 'model_id']} rules={[{ required: true, message: '选择模型' }]} noStyle>
                                      <Select
                                        placeholder="选择目标模型"
                                        style={{ width: 320 }}
                                        options={availableForThisField.map((m) => ({ value: m.id, label: modelName(m.id) }))}
                                        showSearch
                                        optionFilterProp="label"
                                      />
                                    </Form.Item>
                                    <Form.Item name={[field.name, 'weight']} initialValue={1} noStyle>
                                      <InputNumber min={1} placeholder="权重" style={{ width: 110 }} />
                                    </Form.Item>
                                    <DeleteOutlined onClick={() => remove(field.name)} />
                                  </Space>
                                )
                              })}
                              <Button 
                                type="dashed" 
                                block 
                                icon={<PlusOutlined />} 
                                onClick={() => add({ weight: 1 })}
                                disabled={filteredModels.length === 0 || selectedModelIds.size >= filteredModels.length}
                              >
                                添加目标模型{filteredModels.length === 0 ? `（无可用的 ${requiredProtocol} 协议模型）` : selectedModelIds.size >= filteredModels.length ? '（所有模型已选择）' : ''}
                              </Button>
                            </>
                          )
                        }}
                      </Form.Item>
                    )}
                  </Form.List>
                </Form.Item>
              )
            }}
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}

function endpointPath(ep: string): string {
  return ENDPOINT_META[ep]?.path ?? ENDPOINT_META.completions.path
}

// 路由 → 实际代理路径（mcp 路径含 {route_name} 占位，用别名替换）
function routePath(route: { name: string; endpoint?: string }): string {
  return endpointPath(route.endpoint || 'completions').replace('{route_name}', route.name)
}

const VK_KEY = 'vk-你的虚拟密钥'

// 按端点生成示例请求体行（bash 多行美观格式）
function curlBodyLines(model: string, endpoint: string, stream: boolean): string[] {
  const streamLine = stream ? [`    "stream": true,`] : []
  if (endpoint === 'messages') {
    return [
      `    "model": "${model}",`,
      `    "max_tokens": 1024,`,
      ...streamLine,
      `    "messages": [{"role": "user", "content": "你好"}]`,
    ]
  }
  if (endpoint === 'responses') {
    return [
      `    "model": "${model}",`,
      ...streamLine,
      `    "input": "你好"`,
    ]
  }
  if (endpoint === 'tts') {
    return [
      `    "model": "${model}",`,
      `    "input": "你好",`,
      `    "voice": "alloy"`,
    ]
  }
  return [
    `    "model": "${model}",`,
    ...streamLine,
    `    "messages": [{"role": "user", "content": "你好"}]`,
  ]
}

function curlBodyJson(model: string, endpoint: string, stream: boolean): string {
  const body: Record<string, unknown> = { model }
  if (stream) body.stream = true
  if (endpoint === 'messages') {
    body.max_tokens = 1024
    body.messages = [{ role: 'user', content: '你好' }]
  } else if (endpoint === 'responses') {
    body.input = '你好'
  } else if (endpoint === 'tts') {
    body.input = '你好'
    body.voice = 'alloy'
    delete body.stream
  } else {
    body.messages = [{ role: 'user', content: '你好' }]
  }
  return JSON.stringify(body).replace(/"/g, '\\"')
}

function buildCurl(base: string, model: string, endpoint: string, stream = false): string {
  const path = endpointPath(endpoint)
  if (endpoint === 'stt') {
    return [
      `curl ${base}${path} \\`,
      `  -H 'Authorization: Bearer ${VK_KEY}' \\`,
      `  -F 'model=${model}' \\`,
      `  -F 'file=@audio.wav'`,
    ].join('\n')
  }
  if (endpoint === 'video') {
    return [
      `# 1) 提交任务`,
      `curl ${base}${path} \\`,
      `  -H 'Content-Type: application/json' \\`,
      `  -H 'Authorization: Bearer ${VK_KEY}' \\`,
      `  -d '{"model":"${model}","prompt":"一只猫骑摩托车","size":"1280x720","seconds":"8"}'`,
      ``,
      `# 2) 轮询状态（用返回的 id 替换 <VIDEO_ID>），直到 status=completed`,
      `curl ${base}/v1/videos/<VIDEO_ID> -H 'Authorization: Bearer ${VK_KEY}'`,
      ``,
      `# 3) 下载成片`,
      `curl ${base}/v1/videos/<VIDEO_ID>/content -H 'Authorization: Bearer ${VK_KEY}' --output out.mp4`,
    ].join('\n')
  }
  const lines = [
    `curl ${stream ? '-N ' : ''}${base}${path} \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -H 'Authorization: Bearer ${VK_KEY}' \\`,
  ]
  if (endpoint === 'messages') lines.push(`  -H 'anthropic-version: 2023-06-01' \\`)
  if (endpoint === 'tts') {
    lines.push(`  --output out.mp3 \\`)
  }
  lines.push(`  -d '{`, ...curlBodyLines(model, endpoint, stream), `  }'`)
  return lines.join('\n')
}

function buildCurlCmd(base: string, model: string, endpoint: string, stream = false): string {
  const path = endpointPath(endpoint)
  if (endpoint === 'stt') {
    return [
      `rem 中文内容需 UTF-8 编码：先执行 chcp 65001`,
      `curl ${base}${path} ^`,
      `  -H "Authorization: Bearer ${VK_KEY}" ^`,
      `  -F "model=${model}" ^`,
      `  -F "file=@audio.wav"`,
    ].join('\n')
  }
  if (endpoint === 'video') {
    return [
      `rem 中文内容需 UTF-8 编码：先执行 chcp 65001`,
      `rem 1) 提交任务`,
      `curl ${base}${path} ^`,
      `  -H "Content-Type: application/json" ^`,
      `  -H "Authorization: Bearer ${VK_KEY}" ^`,
      `  -d "{\\"model\\":\\"${model}\\",\\"prompt\\":\\"a cat riding a motorcycle\\",\\"size\\":\\"1280x720\\",\\"seconds\\":\\"8\\"}"`,
      ``,
      `rem 2) 轮询状态（用返回的 id 替换 <VIDEO_ID>），直到 status=completed`,
      `curl ${base}/v1/videos/<VIDEO_ID> -H "Authorization: Bearer ${VK_KEY}"`,
      ``,
      `rem 3) 下载成片`,
      `curl ${base}/v1/videos/<VIDEO_ID>/content -H "Authorization: Bearer ${VK_KEY}" --output out.mp4`,
    ].join('\n')
  }
  const lines = [
    `rem 中文内容需 UTF-8 编码：先执行 chcp 65001`,
    `curl ${stream ? '-N ' : ''}${base}${path} ^`,
    `  -H "Content-Type: application/json" ^`,
    `  -H "Authorization: Bearer ${VK_KEY}" ^`,
  ]
  if (endpoint === 'messages') lines.push(`  -H "anthropic-version: 2023-06-01" ^`)
  if (endpoint === 'tts') {
    lines.push(`  --output out.mp3 ^`)
  }
  lines.push(`  -d "${curlBodyJson(model, endpoint, stream)}"`)
  return lines.join('\n')
}

function buildPython(base: string, model: string, endpoint: string): string {
  if (endpoint === 'messages') {
    return [
      `from anthropic import Anthropic`,
      ``,
      `# auth_token 生成 Authorization: Bearer 头，供网关虚拟密钥鉴权`,
      `client = Anthropic(base_url="${base}/v1", auth_token="${VK_KEY}")`,
      ``,
      `resp = client.messages.create(`,
      `    model="${model}",`,
      `    max_tokens=1024,`,
      `    messages=[{"role": "user", "content": "你好"}],`,
      `)`,
      `print(resp.content[0].text)`,
    ].join('\n')
  }
  if (endpoint === 'responses') {
    return [
      `from openai import OpenAI`,
      ``,
      `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
      ``,
      `resp = client.responses.create(`,
      `    model="${model}",`,
      `    input="你好",`,
      `)`,
      `print(resp.output_text)`,
    ].join('\n')
  }
  if (endpoint === 'tts') {
    return [
      `from openai import OpenAI`,
      ``,
      `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
      ``,
      `resp = client.audio.speech.create(`,
      `    model="${model}",`,
      `    voice="alloy",`,
      `    input="你好",`,
      `)`,
      `resp.write_to_file("out.mp3")`,
    ].join('\n')
  }
  if (endpoint === 'stt') {
    return [
      `from openai import OpenAI`,
      ``,
      `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
      ``,
      `with open("audio.wav", "rb") as f:`,
      `    resp = client.audio.transcriptions.create(`,
      `        model="${model}",`,
      `        file=f,`,
      `    )`,
      `print(resp.text)`,
    ].join('\n')
  }
  if (endpoint === 'video') {
    return [
      `import time`,
      ``,
      `from openai import OpenAI`,
      ``,
      `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
      ``,
      `# 1) 提交任务（异步）`,
      `video = client.videos.create(model="${model}", prompt="一只猫骑摩托车", size="1280x720", seconds="8")`,
      ``,
      `# 2) 轮询直到完成`,
      `while video.status in ("queued", "in_progress"):`,
      `    time.sleep(10)`,
      `    video = client.videos.retrieve(video.id)`,
      ``,
      `# 3) 下载成片`,
      `content = client.videos.download_content(video.id)`,
      `open("out.mp4", "wb").write(content.read())`,
    ].join('\n')
  }
  return [
    `from openai import OpenAI`,
    ``,
    `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
    ``,
    `resp = client.chat.completions.create(`,
    `    model="${model}",`,
    `    messages=[{"role": "user", "content": "你好"}],`,
    `)`,
    `print(resp.choices[0].message.content)`,
  ].join('\n')
}

function CodeBlock({ code }: { code: string }) {
  return (
    <div style={{ position: 'relative' }}>
      <Button
        size="small"
        style={{ position: 'absolute', top: 8, right: 8, zIndex: 1 }}
        onClick={async () => {
          try {
            await navigator.clipboard.writeText(code)
            message.success('已复制')
          } catch {
            message.error('复制失败，请手动选择复制')
          }
        }}
      >
        复制
      </Button>
      <pre
        className="mono"
        style={{
          margin: 0,
          background: '#ffffff',
          border: '1px solid #ebebeb',
          borderRadius: 12,
          padding: 16,
          paddingRight: 72,
          overflow: 'auto',
          fontSize: 12,
          lineHeight: '20px',
          color: '#171717',
        }}
      >
        {code}
      </pre>
    </div>
  )
}

function RequestExample({ route, onClose }: { route: Route | null; onClose: () => void }) {
  if (!route) return null
  const base = window.location.origin
  const ep = route.endpoint || 'completions'
  const epPath = routePath(route)
  return (
    <Modal
      title={`请求示例 — ${route.name}`}
      open={!!route}
      onCancel={onClose}
      footer={null}
      width={640}
      destroyOnHidden
    >
      <div style={{ marginBottom: 16 }}>
        <div className="eyebrow" style={{ marginBottom: 4 }}>endpoint</div>
        <Typography.Paragraph copyable={{ text: `${base}${epPath}` }} style={{ marginBottom: 0 }}>
          <code>{base}{epPath}</code>
        </Typography.Paragraph>
        <div className="meta-text" style={{ marginTop: 4 }}>
          代理面通过虚拟密钥鉴权：把 vk-你的虚拟密钥 替换为「虚拟密钥」页创建的 key；model 填模型别名
        </div>
      </div>
      <Tabs
        items={[
          { key: 'curl', label: 'curl', children: <CodeBlock code={buildCurl(base, route.name, ep)} /> },
          { key: 'curl-win', label: 'curl (Windows)', children: <CodeBlock code={buildCurlCmd(base, route.name, ep)} /> },
          ...(ep === 'stt' || ep === 'video' ? [] : [
            { key: 'curl-stream', label: 'curl 流式', children: <CodeBlock code={buildCurl(base, route.name, ep, true)} /> },
            { key: 'curl-stream-win', label: 'curl 流式 (Windows)', children: <CodeBlock code={buildCurlCmd(base, route.name, ep, true)} /> },
          ]),
          { key: 'python', label: 'Python SDK', children: <CodeBlock code={buildPython(base, route.name, ep)} /> },
        ]}
      />
    </Modal>
  )
}
