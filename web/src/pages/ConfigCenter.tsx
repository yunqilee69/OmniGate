import { useEffect, useRef, useState } from 'react'
import {
  Button, Card, Checkbox, Dropdown, Empty, Form, Input, InputNumber, Modal, Popconfirm, Radio, Select,
  Space, Spin, Table, Tabs, Tag, Tooltip, message,
} from 'antd'
import { 
  PlusOutlined, CloudServerOutlined, EyeOutlined, EyeInvisibleOutlined, 
  InfoCircleOutlined, ApiOutlined, DownloadOutlined, UploadOutlined, 
  DeleteOutlined, MoreOutlined 
} from '@ant-design/icons'
import dayjs from 'dayjs'
import { api } from '../api'
import StatusTag from '../components/StatusTag'
import ModelTestModal, { type TestTarget } from '../components/ModelTestModal'
import BanManagerModal from '../components/BanManagerModal'

interface Provider {
  id: number
  name: string
  base_url: string
  protocol: string
  proxy_url: string
  timeout_ms: number
  remark: string
  header_profile: string
}

interface Key {
  id: number
  provider_id: number
  key_value: string
  key_value_plain?: string
  name: string
  status: 'active' | 'cooldown' | 'disabled'
  cooldown_until: number
  rate_limited_count: number
  disable_reason: string
  last_used_at: number
  last_error: string
}

interface KeyBinding {
  key_id: number
  weight: number
}

interface Model {
  id: number
  provider_id: number
  name: string
  type: string
  protocol: string
  api_path: string
  body_override: string
  input_price: number
  cached_price: number
  output_price: number
  per_call_price: number
  billing_mode: string
  price_currency: string
  status: string
  fail_count: number
  cooldown_until: number
  disable_reason: string
  last_error: string
  key_ids: number[]
  key_bindings?: KeyBinding[]
  banned_keys: Record<number, string>
}

const protocolOptions = [
  { value: 'completions', label: 'OpenAI Chat Completions' },
  { value: 'responses', label: 'OpenAI Responses' },
  { value: 'messages', label: 'Anthropic Messages' },
]

const modelTypeOptions = [
  { value: 'chat', label: '语言模型' },
  { value: 'embedding', label: '向量模型' },
  { value: 'rerank', label: '重排模型' },
  { value: 'image', label: '生图模型' },
  { value: 'tts', label: '语音合成' },
  { value: 'stt', label: '语音识别' },
  { value: 'video', label: '视频生成' },
]

const proxyURLLabel = (
  <Space size={4}>
    代理 URL
    <Tooltip
      title={(
        <div style={{ maxWidth: 320 }}>
          <div>需要认证时，格式为：</div>
          <code>http://用户名:密码@代理地址:端口</code>
          <div style={{ marginTop: 6 }}>用户名和密码中的特殊字符请分别进行 URL 编码，例如：</div>
          <code>@ → %40　: → %3A　/ → %2F　# → %23</code>
          <div style={{ marginTop: 6 }}>例如密码为 p@ss:word，应填写：</div>
          <code>http://user:p%40ss%3Aword@127.0.0.1:7890</code>
        </div>
      )}
    >
      <InfoCircleOutlined tabIndex={0} aria-label="代理 URL 配置说明" />
    </Tooltip>
  </Space>
)

const modelTypeTag = (t: string) => {
  if (t === 'embedding') return <Tag color="geekblue">embedding</Tag>
  if (t === 'rerank') return <Tag color="purple">rerank</Tag>
  if (t === 'image') return <Tag color="orange">image</Tag>
  if (t === 'tts') return <Tag color="cyan">tts</Tag>
  if (t === 'stt') return <Tag color="blue">stt</Tag>
  if (t === 'video') return <Tag color="volcano">video</Tag>
  return <Tag>chat</Tag>
}

const modelStatusTag = (m: Model) => {
  const ids = m.key_ids ?? []
  const banned = m.banned_keys ?? {}
  if (ids.length === 0) return <StatusTag tone="mute">未绑定</StatusTag>
  const bannedCount = ids.filter((id) => banned[id]).length
  if (bannedCount === 0) return <StatusTag tone="ok">正常</StatusTag>
  if (modelAllBanned(m)) return <Tooltip title="全部密钥组合已禁用"><StatusTag tone="error">已禁用</StatusTag></Tooltip>
  return <StatusTag tone="warn">部分禁用</StatusTag>
}

const modelAllBanned = (m: Model) => {
  const ids = m.key_ids ?? []
  const banned = m.banned_keys ?? {}
  return ids.length > 0 && ids.every((id) => banned[id])
}

// ---------- 上游请求头设置（Header Profile） ----------

const RESERVED_HEADER_KEYS = ['authorization', 'x-api-key', 'host', 'content-length', 'content-type', 'accept-encoding']

interface HeaderProfileKV {
  k: string
  v: string
}

interface HeaderProfileRow {
  name: string
  headers: HeaderProfileKV[]
}

// toProfileRows 把 JSON 文本/已解码数组统一转为表单行（headers 用 KV 对，便于 Form.List 编辑）。
function toProfileRows(v: unknown): HeaderProfileRow[] {
  let arr: unknown = v
  if (typeof v === 'string') {
    const s = v.trim()
    if (!s) return []
    try { arr = JSON.parse(s) } catch { return [] }
  }
  if (!Array.isArray(arr)) return []
  return arr.map((item): HeaderProfileRow => {
    const g = (item && typeof item === 'object') ? item as Record<string, unknown> : {}
    const rawHeaders = (g.headers && typeof g.headers === 'object') ? g.headers as Record<string, unknown> : {}
    return {
      name: typeof g.name === 'string' ? g.name : '',
      headers: Object.entries(rawHeaders).map(([k, val]) => ({ k, v: typeof val === 'string' ? val : String(val ?? '') })),
    }
  })
}

// toKVRows 把提供商 header_profile 的 JSON 对象文本/已解码对象转为表单 KV 行。
function toKVRows(v: unknown): HeaderProfileKV[] {
  let obj: unknown = v
  if (typeof v === 'string') {
    const s = v.trim()
    if (!s) return []
    try { obj = JSON.parse(s) } catch { return [] }
  }
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return []
  return Object.entries(obj as Record<string, unknown>).map(([k, val]) => ({ k, v: typeof val === 'string' ? val : String(val ?? '') }))
}

// stringifyHeaderProfile 提交前把表单 KV 行还原为 header_profile 的 JSON 对象文本（无有效行 → ''）。
function stringifyHeaderProfile(rows?: HeaderProfileKV[]): string {
  const headers = Object.fromEntries(
    (rows || []).filter((kv) => kv && kv.k.trim() !== '').map((kv) => [kv.k.trim(), kv.v ?? ''])
  )
  return Object.keys(headers).length === 0 ? '' : JSON.stringify(headers)
}

// HeaderPresetsTab 配置中心顶层「请求头模板」Tab：全局模板库管理，保存写入运行时设置 header_profile_presets。
// 模板供提供商编辑弹窗一键插入；复制后模板与提供商各自独立，互不影响。
function HeaderPresetsTab() {
  const [presets, setPresets] = useState<HeaderProfileRow[] | null>(null)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    api<Record<string, unknown>>('GET', '/api/settings')
      .then((s) => setPresets(toProfileRows(s?.header_profile_presets ?? [])))
      .catch((e: unknown) => {
        message.error(e instanceof Error ? e.message : String(e))
        setPresets([])
      })
  }, [])

  const patch = (i: number, next: HeaderProfileRow) => setPresets((rs) => (rs ?? []).map((r, j) => (j === i ? next : r)))

  const save = async () => {
    const clean = (presets ?? []).filter((r) => r.name.trim() !== '')
    setSaving(true)
    try {
      await api('PUT', '/api/settings', {
        header_profile_presets: clean.map((r) => ({
          name: r.name.trim(),
          headers: Object.fromEntries(r.headers.filter((kv) => kv.k.trim() !== '').map((kv) => [kv.k.trim(), kv.v ?? ''])),
        })),
      })
      setPresets(clean)
      message.success('模板已保存')
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Card
      title="请求头模板"
      size="small"
      extra={
        <Button type="primary" size="small" loading={saving} disabled={presets === null} onClick={save}>保存</Button>
      }
    >
      <div style={{ color: '#8f8f8f', fontSize: 12, marginBottom: 12 }}>
        全局共享的请求头设置模板，可在提供商编辑弹窗「请求头设置 → 从模板插入」一键填入；
        保留头（authorization/x-api-key/host/content-length/content-type/accept-encoding）不允许出现在模板中。
      </div>
      <div style={{ maxWidth: 760 }}>
        {presets === null ? (
          <Spin />
        ) : (
          <>
            {presets.map((g, i) => (
              <div key={i} style={{ border: '1px solid #f0f0f0', borderRadius: 6, padding: '8px 12px', marginBottom: 8 }}>
                <Space style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 8 }}>
                  <Input
                    value={g.name}
                    placeholder="模板名，如 claude-code"
                    style={{ width: 220 }}
                    onChange={(e) => patch(i, { ...g, name: e.target.value })}
                  />
                  <DeleteOutlined style={{ color: '#ee0000' }} onClick={() => setPresets((rs) => (rs ?? []).filter((_, j) => j !== i))} />
                </Space>
                {g.headers.map((kv, j) => (
                  <div key={j} style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginBottom: 4 }}>
                    <Input
                      value={kv.k}
                      placeholder="Header 名"
                      style={{ width: 170, flex: '0 0 auto' }}
                      status={RESERVED_HEADER_KEYS.includes(kv.k.trim().toLowerCase()) ? 'error' : undefined}
                      onChange={(e) => patch(i, { ...g, headers: g.headers.map((x, m) => (m === j ? { ...x, k: e.target.value } : x)) })}
                    />
                    <Input
                      value={kv.v}
                      placeholder="值"
                      style={{ flex: 1, minWidth: 0 }}
                      onChange={(e) => patch(i, { ...g, headers: g.headers.map((x, m) => (m === j ? { ...x, v: e.target.value } : x)) })}
                    />
                    <DeleteOutlined style={{ flex: '0 0 auto' }} onClick={() => patch(i, { ...g, headers: g.headers.filter((_, m) => m !== j) })} />
                  </div>
                ))}
                <Button size="small" type="dashed" icon={<PlusOutlined />} onClick={() => patch(i, { ...g, headers: [...g.headers, { k: '', v: '' }] })}>
                  加请求头
                </Button>
              </div>
            ))}
            <Button type="dashed" block icon={<PlusOutlined />} onClick={() => setPresets((rs) => [...(rs ?? []), { name: '', headers: [{ k: '', v: '' }] }])}>
              添加模板
            </Button>
          </>
        )}
      </div>
    </Card>
  )
}

// HeaderProfilesSection 提供商表单共用区块：请求头设置 KV 编辑 + 模板插入。
// 表单字段 header_profile 持有 KV 行数组，提交时由调用方 stringifyHeaderProfile 还原为 JSON 对象文本。
function HeaderProfilesSection() {
  const form = Form.useFormInstance()
  const [presets, setPresets] = useState<HeaderProfileRow[]>([])
  const [presetName, setPresetName] = useState<string>()

  useEffect(() => {
    api<Record<string, unknown>>('GET', '/api/settings')
      .then((s) => setPresets(toProfileRows(s?.header_profile_presets ?? [])))
      .catch(() => {})
  }, [])

  const insertPreset = () => {
    const g = presets.find((x) => x.name === presetName)
    if (!g) return
    const rows: HeaderProfileKV[] = form.getFieldValue('header_profile') || []
    form.setFieldsValue({ header_profile: [...rows, ...g.headers.map((kv) => ({ ...kv }))] })
    setPresetName(undefined)
  }

  return (
    <>
      <Form.Item label="请求头设置" extra="调用上游时覆盖的请求头（如 User-Agent、X-Title）；留空则透传客户端原有请求头" style={{ marginBottom: 8 }}>
        <Space wrap>
          <Select
            placeholder="从模板插入"
            style={{ minWidth: 180 }}
            allowClear
            value={presetName}
            onChange={setPresetName}
            options={presets.map((g) => ({ value: g.name, label: g.name }))}
            notFoundContent="暂无模板"
          />
          <Button disabled={!presetName} onClick={insertPreset}>插入</Button>
        </Space>
      </Form.Item>
      <Form.List name="header_profile">
        {(fields, { add, remove }) => (
          <>
            {fields.map((field) => (
              <div key={field.key} style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginBottom: 4 }}>
                <Form.Item
                  name={[field.name, 'k']}
                  noStyle
                  rules={[
                    {
                      // 空 key 行（误加未填）视为占位，提交时由 stringifyHeaderProfile 丢弃；保留头行内拦截。
                      validator: (_: unknown, v: string) => {
                        const kl = (v || '').trim().toLowerCase()
                        if (kl && RESERVED_HEADER_KEYS.includes(kl)) {
                          return Promise.reject(new Error(`header key "${kl}" is reserved and cannot be overridden`))
                        }
                        return Promise.resolve()
                      },
                    },
                  ]}
                >
                  <Input placeholder="Header 名，如 User-Agent" style={{ width: 170, flex: '0 0 auto' }} />
                </Form.Item>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <Form.Item name={[field.name, 'v']} noStyle>
                    <Input placeholder="值" />
                  </Form.Item>
                </div>
                <DeleteOutlined style={{ color: '#ee0000', flex: '0 0 auto' }} onClick={() => remove(field.name)} />
              </div>
            ))}
            <Button size="small" type="dashed" icon={<PlusOutlined />} onClick={() => add({ k: '', v: '' })}>
              加请求头
            </Button>
          </>
        )}
      </Form.List>
    </>
  )
}

export default function ConfigCenter() {
  const [providers, setProviders] = useState<Provider[]>([])
  const [keys, setKeys] = useState<Key[]>([])
  const [models, setModels] = useState<Model[]>([])
  const [selected, setSelected] = useState<number | null>(null)
  const [loading, setLoading] = useState(false)
  const [selectedProviders, setSelectedProviders] = useState<number[]>([])
  const [importing, setImporting] = useState(false)

  const load = async (prefer?: number) => {
    setLoading(true)
    try {
      const [ps, ks, ms] = await Promise.all([
        api<Provider[]>('GET', '/api/providers'), api<Key[]>('GET', '/api/keys'), api<Model[]>('GET', '/api/models'),
      ])
      setProviders(ps)
      setKeys(ks)
      setModels(ms)
      const cur = prefer ?? selected
      setSelected(cur && ps.some((p) => p.id === cur) ? cur : (ps[0]?.id ?? null))
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }
  useEffect(() => { load() }, [])

  const handleExport = async () => {
    try {
      const config = await api('GET', '/api/providers/export')
      const blob = new Blob([JSON.stringify(config, null, 2)], { type: 'application/json' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `omnigate-config-${new Date().toISOString().split('T')[0]}.json`
      a.click()
      URL.revokeObjectURL(url)
      message.success('配置已导出')
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const handleImport = () => {
    const input = document.createElement('input')
    input.type = 'file'
    input.accept = '.json'
    input.onchange = async (e) => {
      const file = (e.target as HTMLInputElement).files?.[0]
      if (!file) return
      setImporting(true)
      try {
        const text = await file.text()
        const config = JSON.parse(text)
        const result = await api<{ imported: number; skipped: number; errors: string[] }>('POST', '/api/providers/import', config)
        if (result.errors.length > 0) {
          message.warning(`导入完成：成功 ${result.imported} 个，跳过 ${result.skipped} 个，失败 ${result.errors.length} 个`)
        } else {
          message.success(`导入成功：${result.imported} 个提供商，跳过 ${result.skipped} 个已存在`)
        }
        load()
      } catch (e: unknown) {
        message.error('导入失败：' + (e instanceof Error ? e.message : String(e)))
      } finally {
        setImporting(false)
      }
    }
    input.click()
  }

  const handleBatchDelete = async () => {
    if (selectedProviders.length === 0) {
      message.warning('请先选择要删除的提供商')
      return
    }
    try {
      await Promise.all(selectedProviders.map(id => api('DELETE', `/api/providers/${id}`)))
      message.success(`已删除 ${selectedProviders.length} 个提供商`)
      setSelectedProviders([])
      load()
    } catch (e: unknown) {
      message.error('批量删除失败：' + (e instanceof Error ? e.message : String(e)))
    }
  }

  const provider = providers.find((p) => p.id === selected) ?? null
  const providerKeys = keys.filter((k) => k.provider_id === selected)
  const providerModels = models.filter((m) => m.provider_id === selected)

  return (
    <Tabs
      defaultActiveKey="providers"
      items={[
        {
          key: 'providers',
          label: '提供商',
          children: (
            <div style={{ display: 'flex', gap: 16, alignItems: 'flex-start' }}>
      <div style={{ width: 280, flexShrink: 0 }}>
        <Card
          title="提供商"
          size="small"
          extra={
            <Space size={4}>
              <Dropdown
                menu={{
                  items: [
                    { key: 'export', label: '导出配置', icon: <DownloadOutlined /> },
                    { key: 'import', label: '导入配置', icon: <UploadOutlined />, disabled: importing },
                    { key: 'divider', type: 'divider' },
                    { key: 'batch-delete', label: '批量删除', icon: <DeleteOutlined />, danger: true, disabled: selectedProviders.length === 0 },
                  ],
                  onClick: ({ key }) => {
                    if (key === 'export') handleExport()
                    else if (key === 'import') handleImport()
                    else if (key === 'batch-delete') {
                      Modal.confirm({
                        title: '确认批量删除',
                        content: `将删除 ${selectedProviders.length} 个提供商及其关联的密钥和模型，此操作不可恢复。`,
                        okText: '确认删除',
                        okType: 'danger',
                        onOk: handleBatchDelete,
                      })
                    }
                  }
                }}
              >
                <Button size="small" icon={<MoreOutlined />} />
              </Dropdown>
              <ProviderFormButton providers={providers} onSaved={() => load()} />
            </Space>
          }
        >
          {loading && providers.length === 0 ? <Spin /> : providers.length === 0 ? (
            <Empty description="暂无提供商" image={Empty.PRESENTED_IMAGE_SIMPLE} />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {providers.map((p) => (
                <ProviderCardItem
                  key={p.id}
                  p={p}
                  active={p.id === selected}
                  modelCount={models.filter((m) => m.provider_id === p.id).length}
                  keyCount={keys.filter((k) => k.provider_id === p.id).length}
                  onClick={() => setSelected(p.id)}
                  onSaved={() => load(p.id)}
                  onDeleted={() => load(providers.find((x) => x.id !== p.id)?.id)}
                  selected={selectedProviders.includes(p.id)}
                  onSelect={(checked) => {
                    if (checked) {
                      setSelectedProviders([...selectedProviders, p.id])
                    } else {
                      setSelectedProviders(selectedProviders.filter(id => id !== p.id))
                    }
                  }}
                />
              ))}
            </div>
          )}
        </Card>
      </div>
      <div style={{ flex: 1, minWidth: 0 }}>
        {provider ? (
          <Tabs
            defaultActiveKey="models"
            items={[
              {
                key: 'models',
                label: `模型（${providerModels.length}）`,
                children: (
                  <ModelsTab
                    provider={provider}
                    keys={providerKeys}
                    models={providerModels}
                    onSaved={() => load(provider.id)}
                  />
                ),
              },
              {
                key: 'keys',
                label: `密钥（${providerKeys.length}）`,
                children: <KeysTab provider={provider} keys={providerKeys} onSaved={() => load(provider.id)} />,
              },
            ]}
          />
        ) : (
          <Card><Empty description="左侧选择或新增一个提供商" /></Card>
        )}
      </div>
            </div>
          ),
        },
        { key: 'presets', label: '请求头模板', children: <HeaderPresetsTab /> },
      ]}
    />
  )
}

function ProviderCardItem({ p, active, modelCount, keyCount, onClick, onSaved, onDeleted, selected, onSelect }: {
  p: Provider
  active: boolean
  modelCount: number
  keyCount: number
  onClick: () => void
  onSaved: () => void
  onDeleted: () => void
  selected: boolean
  onSelect: (checked: boolean) => void
}) {
  // destroyOnClose 下在挂载前 setFieldsValue 不可靠：改为 editing 状态 + Form key/initialValues，
 // 每次打开按当前 p 重建表单，保证 header_profile 等 KV 行可靠回显。
  const [editing, setEditing] = useState<Provider | null>(null)
  const [form] = Form.useForm()

  const submit = async () => {
    if (!editing) return
    const values = await form.validateFields().catch(() => null)
    if (!values) {
      message.warning('请完善表单后再保存')
      return
    }
    try {
      const payload = {
        ...values,
        header_profile: stringifyHeaderProfile(values.header_profile),
      }
      await api('PUT', `/api/providers/${editing.id}`, payload)
      message.success('已保存')
      setEditing(null)
      onSaved()
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <Card
      size="small"
      hoverable
      onClick={onClick}
      style={active ? { borderColor: '#171717', background: '#fafafa' } : undefined}
    >
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
        <Space>
          <Checkbox 
            checked={selected} 
            onClick={(e) => e.stopPropagation()} 
            onChange={(e) => onSelect(e.target.checked)}
          />
          <CloudServerOutlined />
          <b>{p.name}</b>
        </Space>
        <Space onClick={(e) => e.stopPropagation()}>
          <a onClick={() => setEditing(p)}>编辑</a>
          <Popconfirm
            title="删除将级联清理密钥/模型，确认？"
            onConfirm={async () => {
              try { 
                await api('DELETE', `/api/providers/${p.id}`)
                message.success('已删除')
                onDeleted() 
              } catch (e: unknown) { 
                message.error(e instanceof Error ? e.message : String(e))
              }
            }}
          >
            <a style={{ color: '#ee0000' }}>删除</a>
          </Popconfirm>
        </Space>
      </div>
      <div style={{ color: '#8f8f8f', fontSize: 12, marginTop: 4 }}>
        <div style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.base_url}</div>
        <div style={{ marginTop: 2 }}>
          {modelCount} 模型 · {keyCount} 密钥
          {p.proxy_url ? <Tag style={{ marginLeft: 8 }}>代理</Tag> : null}
          {p.header_profile ? <Tag style={{ marginLeft: 8 }}>请求头设置</Tag> : null}
        </div>
      </div>

      <Modal title={`编辑提供商 ${p.name}`} open={!!editing} onOk={submit} onCancel={() => setEditing(null)} destroyOnClose>
        {editing && (
          <Form
            key={editing.id}
            form={form}
            layout="vertical"
            initialValues={{ ...editing, header_profile: toKVRows(editing.header_profile) }}
          >
            <Form.Item name="name" label="名称" rules={[{ required: true }]}><Input /></Form.Item>
            <Form.Item
              name="base_url"
              label="Base URL"
              rules={[
                { required: true, message: '请输入 Base URL' },
                { pattern: /^https?:\/\/.+/, message: '必须以 http:// 或 https:// 开头' },
              ]}
            >
              <Input />
            </Form.Item>
          <Form.Item
            name="proxy_url"
            label={proxyURLLabel}
            extra="可选，支持 http://、https:// 或 socks5://，账号密码直接写在 URL 中"
            rules={[{ pattern: /^(https?|socks5):\/\/\S+$/, message: '请输入有效的代理 URL' }]}
          >
            <Input placeholder="http://user:pass@127.0.0.1:7890" />
          </Form.Item>
          <Form.Item name="timeout_ms" label="首字响应超时(ms)"><InputNumber min={1000} style={{ width: '100%' }} /></Form.Item>
          <Form.Item name="remark" label="备注"><Input /></Form.Item>
            <HeaderProfilesSection />
        </Form>
        )}
      </Modal>
    </Card>
  )
}

function ProviderFormButton({ providers, onSaved }: { providers: Provider[]; onSaved: () => void }) {
  const [open, setOpen] = useState(false)
  const [form] = Form.useForm()

  const submit = async () => {
    const values = await form.validateFields().catch(() => null)
    if (!values) {
      message.warning('请完善表单后再保存')
      return
    }
    try {
      const payload = {
        ...values,
        header_profile: stringifyHeaderProfile(values.header_profile),
      }
      const created = await api<Provider>('POST', '/api/providers', payload)
      message.success('已创建')
      setOpen(false)
      form.resetFields()
      onSaved()
      void created
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }
  void providers

  return (
    <>
      <Button size="small" type="primary" icon={<PlusOutlined />} onClick={() => setOpen(true)}>新增</Button>
      <Modal title="新增提供商" open={open} onOk={submit} onCancel={() => setOpen(false)} destroyOnClose>
        <Form form={form} layout="vertical">
          <Form.Item name="name" label="名称" rules={[{ required: true }]}><Input placeholder="如 zhipu / openrouter" /></Form.Item>
          <Form.Item
            name="base_url"
            label="Base URL"
            rules={[
              { required: true, message: '请输入 Base URL' },
              { pattern: /^https?:\/\/.+/, message: '必须以 http:// 或 https:// 开头' },
            ]}
          >
            <Input placeholder="https://open.bigmodel.cn/api/paas/v4" />
          </Form.Item>
          <Form.Item
            name="proxy_url"
            label={proxyURLLabel}
            extra="可选，支持 http://、https:// 或 socks5://，账号密码直接写在 URL 中"
            rules={[{ pattern: /^(https?|socks5):\/\/\S+$/, message: '请输入有效的代理 URL' }]}
          >
            <Input placeholder="http://user:pass@127.0.0.1:7890" />
          </Form.Item>
          <Form.Item name="timeout_ms" label="首字响应超时(ms)" initialValue={120000}>
            <InputNumber min={1000} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="remark" label="备注"><Input /></Form.Item>
          <HeaderProfilesSection />
        </Form>
      </Modal>
    </>
  )
}

function ModelsTab({ provider, keys, models, onSaved }: {
  provider: Provider
  keys: Key[]
  models: Model[]
  onSaved: () => void
}) {
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<Model | null>(null)
  const [testTargets, setTestTargets] = useState<TestTarget[] | null>(null)
  const [banModel, setBanModel] = useState<Model | null>(null)
  const [fetchingModels, setFetchingModels] = useState(false)
  const [availableModels, setAvailableModels] = useState<string[]>([])
  const [form] = Form.useForm()
  let fetchModelsHintURL = '/v1/models'
  try { fetchModelsHintURL = `${new URL(provider.base_url).origin}/v1/models` } catch { /* 非法 base_url 时只展示路径 */ }

  const handleFetchModels = async () => {
    if (keys.length === 0) {
      message.warning('该提供商暂无密钥，至少需要一个密钥才能获取模型列表')
      return
    }
    setFetchingModels(true)
    setAvailableModels([])
    try {
      const res = await api<{ models: { id: string }[] }>('POST', '/api/providers/fetch-models', {
        base_url: provider.base_url,
        api_key: keys[0].key_value,
        proxy_url: provider.proxy_url,
        header_profile: provider.header_profile,
      })
      setAvailableModels(res.models.map((m) => m.id))
      if (res.models.length === 0) message.info('提供商返回了空模型列表')
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : '获取模型列表失败')
    } finally {
      setFetchingModels(false)
    }
  }

  const testOne = (m: Model) => {
    setTestTargets([{ id: m.id, name: m.name }])
  }

  const runBatchTest = () => {
    setTestTargets(models.map((m) => ({ id: m.id, name: m.name })))
  }

  const openForm = (m?: Model) => {
    setEditing(m ?? null)
    setAvailableModels([]) // 清空可用模型列表，避免干扰
    if (m) {
      const bindings = (m.key_bindings && m.key_bindings.length > 0)
        ? m.key_bindings.map((b) => ({ key_id: b.key_id, weight: b.weight > 0 ? b.weight : 1 }))
        : (m.key_ids ?? []).map((id) => ({ key_id: id, weight: 1 }))
      form.setFieldsValue({
        name: m.name, type: m.type || 'chat', protocol: m.protocol,
        api_path: m.api_path, body_override: m.body_override,
        input_price: m.input_price, cached_price: m.cached_price ?? 0, output_price: m.output_price,
        per_call_price: m.per_call_price ?? 0,
        billing_mode: m.billing_mode || 'token',
        price_currency: m.price_currency || 'USD',
        key_bindings: bindings,
      })
    } else {
      form.resetFields()
      form.setFieldsValue({ key_bindings: [{ key_id: undefined, weight: 1 }] })
    }
    setOpen(true)
  }

  const submit = async () => {
    const values = await form.validateFields()
    const keyBindings = ((values.key_bindings ?? []) as { key_id?: number; weight?: number }[])
      .filter((b) => typeof b.key_id === 'number')
      .map((b) => ({ key_id: b.key_id as number, weight: b.weight && b.weight > 0 ? b.weight : 1 }))
    const payload = { ...values, key_bindings: keyBindings, key_ids: keyBindings.map((b) => b.key_id) }
    try {
      if (editing) {
        await api('PUT', `/api/models/${editing.id}`, payload)
      } else {
        await api('POST', '/api/models', { ...payload, provider_id: provider.id })
      }
      message.success('已保存（即时生效）')
      setOpen(false)
      onSaved()
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const toggle = async (m: Model) => {
    try {
      await api('POST', `/api/models/${m.id}/${modelAllBanned(m) ? 'enable' : 'disable'}`)
      onSaved()
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <div>
      <Space style={{ marginBottom: 16 }}>
        <Button type="primary" onClick={() => openForm()}>新增模型</Button>
        <Button onClick={runBatchTest} disabled={models.length === 0}>测试全部模型</Button>
      </Space>
      <Table<Model> rowKey="id" dataSource={models} tableLayout="fixed" size="small" scroll={{ x: true }}>
        <Table.Column title="模型名" dataIndex="name" width={160} />
        <Table.Column title="类型" dataIndex="type" width={110} render={(v) => modelTypeTag(v || 'chat')} />
        <Table.Column title="协议" dataIndex="protocol" width={200} render={(v) => (
          <span className="mono" style={{ fontSize: 12, color: '#4d4d4d' }}>{v}</span>
        )} />
        <Table.Column title="绑定密钥" render={(_, m: Model) => {
          const banned = m.banned_keys ?? {}
          const bindings = (m.key_bindings && m.key_bindings.length > 0)
            ? m.key_bindings
            : (m.key_ids ?? []).map((id) => ({ key_id: id, weight: 1 }))
          return bindings.map((b) => {
            const k = keys.find((x) => x.id === b.key_id)
            const name = k ? (k.name || k.key_value) : `#${b.key_id}`
            const label = `${name} ×${b.weight > 0 ? b.weight : 1}`
            return banned[b.key_id] ? (
              <Tooltip key={b.key_id} title={`已禁用: ${banned[b.key_id]}`}>
                <Tag color="red">{label}</Tag>
              </Tooltip>
            ) : <Tag key={b.key_id}>{label}</Tag>
          })
        }} />
        <Table.Column title="价格" width={150} render={(_, m: Model) => {
          const sym = m.price_currency === 'CNY' ? '¥' : '$'
          if (m.billing_mode === 'per_call') {
            return <div>{sym}{m.per_call_price}/次</div>
          }
          return (
            <div style={{ lineHeight: 1.45 }}>
              <div>输入：{sym}{m.input_price}/1M</div>
              <div>输出：{sym}{m.output_price}/1M</div>
              <div style={{ color: '#8f8f8f', fontSize: 12 }}>
                缓存：{m.cached_price > 0 ? `${sym}${m.cached_price}/1M` : '按输入价'}
              </div>
            </div>
          )
        }} />
        <Table.Column title="状态" width={110} render={(_, m: Model) => modelStatusTag(m)} />
        <Table.Column title="操作" width={300} render={(_, m: Model) => (
          <Space>
            <Button size="small" onClick={() => testOne(m)}>测试</Button>
            <Button size="small" onClick={() => openForm(m)}>编辑</Button>
            <Button size="small" onClick={() => setBanModel(m)}>禁用管理</Button>
            <Button size="small" onClick={() => toggle(m)}>{modelAllBanned(m) ? '解禁' : '禁用'}</Button>
            <Popconfirm title="删除模型将清理路由目标与密钥绑定，确认？" onConfirm={async () => {
              try { await api('DELETE', `/api/models/${m.id}`); onSaved() } catch (e: unknown) { message.error(e instanceof Error ? e.message : String(e)) }
            }}>
              <Button size="small" danger>删除</Button>
            </Popconfirm>
          </Space>
        )} />
      </Table>

      <Modal title={editing ? '编辑模型' : `新增模型（提供商：${provider.name}）`} open={open} onOk={submit} onCancel={() => setOpen(false)} destroyOnClose width={640}>
        <Form form={form} layout="vertical">
          <div style={{ display: 'flex', gap: 8, alignItems: 'flex-start', flexWrap: 'wrap', marginBottom: 24 }}>
            <Form.Item name="name" label="真实模型名" rules={[{ required: true }]} style={{ flex: 1, minWidth: 200, marginBottom: 0 }}>
              <Input placeholder="如 glm-4.6 / claude-sonnet-4" />
            </Form.Item>
            <Tooltip title={keys.length === 0 ? '需要至少一个密钥' : `从 ${fetchModelsHintURL} 获取可用模型列表`}>
              <Button
                icon={fetchingModels ? undefined : <ApiOutlined />}
                loading={fetchingModels}
                onClick={handleFetchModels}
                disabled={keys.length === 0}
                style={{ marginTop: 30 }}
              >
                {fetchingModels ? '获取中…' : '获取模型'}
              </Button>
            </Tooltip>
          </div>
          {availableModels.length > 0 && (
            <Form.Item noStyle shouldUpdate={(prev, cur) => prev.name !== cur.name}>
              {({ getFieldValue }) => {
                const currentName = getFieldValue('name')
                return (
                  <Form.Item label="可用模型（点击选择）">
                    <div style={{ 
                      display: 'flex', 
                      flexWrap: 'wrap', 
                      gap: 6,
                      padding: 12,
                      background: '#fafafa',
                      border: '1px solid #e0e0e0',
                      borderRadius: 4,
                      maxHeight: 240,
                      overflowY: 'auto'
                    }}>
                      {availableModels.map((m) => (
                        <Button
                          key={m}
                          size="small"
                          type={currentName === m ? 'primary' : 'default'}
                          onClick={() => {
                            form.setFieldsValue({ name: m })
                            form.validateFields(['name'])
                          }}
                          style={{ 
                            fontFamily: 'monospace', 
                            fontSize: 12,
                            transition: 'all 0.2s'
                          }}
                        >
                          {m}
                        </Button>
                      ))}
                    </div>
                  </Form.Item>
                )
              }}
            </Form.Item>
          )}
          <Form.Item name="type" label="模型类型" initialValue="chat" rules={[{ required: true }]}
            extra="模型的用途分类，决定挂载的代理端点">
            <Select
              options={modelTypeOptions}
              onChange={() => form.setFieldValue('protocol', 'completions')}
            />
          </Form.Item>
          <Form.Item noStyle shouldUpdate={(prev, cur) => prev.type !== cur.type}>
            {({ getFieldValue }) => {
              const type = getFieldValue('type') as string | undefined
              if (type && type !== 'chat') {
                const typedExtra: Record<string, string> = {
                  embedding: '向量以 completions 风格直通上游，不做跨厂商协议改写',
                  rerank: '重排无官方标准，以 completions 风格直通上游，不做跨厂商协议改写',
                  image: '生图以 OpenAI Images 格式直通上游（baseURL + /images/generations），不做跨厂商协议改写',
                  tts: '语音合成以 OpenAI /v1/audio/speech 格式直通上游，不做跨厂商协议改写',
                  stt: '语音识别以 OpenAI /v1/audio/transcriptions 格式直通上游，不做跨厂商协议改写',
                  video: '视频生成为异步任务：以 OpenAI /v1/videos 格式直通上游（提交 → 轮询 GET /v1/videos/{id} → 下载 /v1/videos/{id}/content），不做跨厂商协议改写',
                }
                return (
                  <Form.Item name="protocol" label="出站格式（由端点类型决定）"
                    extra={typedExtra[type] ?? '以 completions 风格直通上游，不做跨厂商协议改写'}>
                    <Select disabled options={[{
                      value: 'completions',
                      label: type === 'image' ? 'OpenAI Images 直通' : `Completions 直通（${type}）`,
                    }]} />
                  </Form.Item>
                )
              }
              return (
                <Form.Item name="protocol" label="上游协议" initialValue="completions" rules={[{ required: true }]}
                  extra="决定出站请求格式与响应转换方式">
                  <Select options={protocolOptions} />
                </Form.Item>
              )
            }}
          </Form.Item>
          <Form.Item name="api_path" label="自定义 API 路径"
            extra="完整 URL（如 https://api.example.com/v1/custom），留空则使用协议默认端点">
            <Input placeholder="留空使用默认端点" />
          </Form.Item>
          <Form.Item name="body_override" label="请求体覆盖（JSON）"
            extra="JSON 对象，合并到转换后的请求体；可覆盖 model、temperature 等字段">
            <Input.TextArea rows={3} placeholder='{"temperature": 0.5, "max_tokens": 2000}' />
          </Form.Item>
          <Form.Item name="billing_mode" label="计费方式" initialValue="token"
            extra="按量按 token 计价；按次每次成功调用记固定费用">
            <Radio.Group optionType="button">
              <Radio.Button value="token">按量计费</Radio.Button>
              <Radio.Button value="per_call">按次计费</Radio.Button>
            </Radio.Group>
          </Form.Item>
          <Form.Item noStyle shouldUpdate={(prev, cur) => prev.billing_mode !== cur.billing_mode}>
            {({ getFieldValue }) => {
              const mode = getFieldValue('billing_mode') as string | undefined
              const currencySelect = (
                <Form.Item name="price_currency" label="币种" initialValue="USD" style={{ marginBottom: 0, minWidth: 130 }}>
                  <Select
                    style={{ width: '100%' }}
                    options={[
                      { value: 'USD', label: '$ 美元' },
                      { value: 'CNY', label: '¥ 人民币' },
                    ]}
                  />
                </Form.Item>
              )
              if (mode === 'per_call') {
                return (
                  <Form.Item label="价格（每次调用）"
                    extra="每次成功调用记一次费用，与 token 用量无关；失败不计费">
                    <div style={{ display: 'flex', gap: 12, flexWrap: 'wrap' }}>
                      <Form.Item name="per_call_price" label="每次" initialValue={0} style={{ marginBottom: 0, flex: 1, minWidth: 160 }}>
                        <InputNumber min={0} style={{ width: '100%' }} />
                      </Form.Item>
                      {currencySelect}
                    </div>
                  </Form.Item>
                )
              }
              return (
                <Form.Item label="价格（每 1M token）"
                  extra="三个单价共用输出价后的币种；缓存价指命中提示缓存（cache read）的输入 token 单价，0 表示按输入价计费">
                  <div style={{ display: 'flex', gap: 8, flexWrap: 'nowrap' }}>
                    <Form.Item name="input_price" label="输入价" initialValue={0} style={{ marginBottom: 0, flex: 1, minWidth: 0 }}>
                      <InputNumber min={0} style={{ width: '100%' }} />
                    </Form.Item>
                    <Form.Item name="cached_price" label="缓存价" initialValue={0} style={{ marginBottom: 0, flex: 1, minWidth: 0 }}>
                      <InputNumber min={0} style={{ width: '100%' }} />
                    </Form.Item>
                    <Form.Item name="output_price" label="输出价" initialValue={0} style={{ marginBottom: 0, flex: 1, minWidth: 0 }}>
                      <InputNumber min={0} style={{ width: '100%' }} />
                    </Form.Item>
                    <Form.Item name="price_currency" label="币种" initialValue="USD" style={{ marginBottom: 0, width: 108, flex: 'none' }}>
                      <Select
                        style={{ width: '100%' }}
                        options={[
                          { value: 'USD', label: '$ 美元' },
                          { value: 'CNY', label: '¥ 人民币' },
                        ]}
                      />
                    </Form.Item>
                  </div>
                </Form.Item>
              )
            }}
          </Form.Item>
          <Form.Item label="绑定密钥" extra="同一模型内可按权重分配流量；权重相同则轮询" required>
            <Form.List name="key_bindings" rules={[{
              validator: async (_, value) => {
                const rows = (value ?? []) as { key_id?: number }[]
                if (!rows.some((b) => typeof b?.key_id === 'number')) {
                  throw new Error('至少绑定一个密钥')
                }
              },
            }]}>
              {(fields, { add, remove }, { errors }) => (
                <>
                  {fields.map((field) => (
                    <Space key={field.key} align="baseline" style={{ display: 'flex', marginBottom: 8 }}>
                      <Form.Item name={[field.name, 'key_id']} rules={[{ required: true, message: '选择密钥' }]} noStyle>
                        <Select
                          placeholder="选择密钥"
                          style={{ width: 280 }}
                          options={keys.map((k) => ({ value: k.id, label: k.name || k.key_value }))}
                          showSearch
                          optionFilterProp="label"
                        />
                      </Form.Item>
                      <Form.Item name={[field.name, 'weight']} initialValue={1} noStyle>
                        <InputNumber min={1} placeholder="权重" style={{ width: 110 }} />
                      </Form.Item>
                      {fields.length > 1 ? <DeleteOutlined onClick={() => remove(field.name)} /> : null}
                    </Space>
                  ))}
                  <Button type="dashed" block icon={<PlusOutlined />} onClick={() => add({ weight: 1 })}>
                    添加密钥
                  </Button>
                  <Form.ErrorList errors={errors} />
                </>
              )}
            </Form.List>
          </Form.Item>
        </Form>
      </Modal>

      <ModelTestModal
        open={!!testTargets}
        targets={testTargets ?? []}
        onClose={() => setTestTargets(null)}
        onKeysChanged={() => onSaved()}
      />
      <BanManagerModal
        open={!!banModel}
        model={banModel}
        onClose={() => setBanModel(null)}
        onChanged={() => onSaved()}
      />
    </div>
  )
}

function KeysTab({ provider, keys, onSaved }: { provider: Provider; keys: Key[]; onSaved: () => void }) {
  const [open, setOpen] = useState(false)
  const [plainValues, setPlainValues] = useState<Map<number, string> | null>(null)
  const [revealedIds, setRevealedIds] = useState<Set<number>>(new Set())
  const [revealLoadingId, setRevealLoadingId] = useState<number | null>(null)
  const revealAttempted = useRef(false)
  const [form] = Form.useForm()
  const [editingKey, setEditingKey] = useState<Key | null>(null)
  const [editForm] = Form.useForm()

  const submitKeys = async () => {
    const values = await form.validateFields()
    try {
      await api('POST', '/api/keys', {
        provider_id: provider.id,
        key_value: values.key_value.trim(),
        name: values.name.trim(),
      })
      message.success('已新增')
      setOpen(false)
      form.resetFields()
      onSaved()
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }


  const saveKeyEdit = async () => {
    const values = await editForm.validateFields()
    try {
      await api('PUT', `/api/keys/${editingKey!.id}`, { name: values.name.trim(), key_value: values.key_value.trim() })
      message.success('已保存')
      setEditingKey(null)
      onSaved()
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const toggleReveal = async (key: Key) => {
    if (revealedIds.has(key.id)) {
      setRevealedIds((current) => {
        const next = new Set(current)
        next.delete(key.id)
        return next
      })
      return
    }

    let values = plainValues
    if (!values) {
      if (revealAttempted.current) return
      revealAttempted.current = true
      setRevealLoadingId(key.id)
      try {
        const revealedKeys = await api<Key[]>('GET', '/api/keys?reveal=1')
        values = new Map(revealedKeys.map((item) => [item.id, item.key_value_plain ?? item.key_value]))
        setPlainValues(values)
      } catch (e: unknown) {
        message.error(e instanceof Error ? e.message : String(e))
        return
      } finally {
        setRevealLoadingId(null)
      }
    }
    setRevealedIds((current) => new Set(current).add(key.id))
  }


  return (
    <div>
      <Space style={{ marginBottom: 16 }}>
        <Button type="primary" onClick={() => { form.resetFields(); setOpen(true) }}>新增密钥</Button>
        <span style={{ color: '#8f8f8f', fontSize: 12 }}>共 {keys.length} 个</span>
      </Space>
      <Table<Key> rowKey="id" dataSource={keys} tableLayout="fixed" size="small" scroll={{ x: true }}>
        <Table.Column title="名称" dataIndex="name" width={140} render={(value) => value || '-'} />
        <Table.Column title="密钥" dataIndex="key_value" width={260} render={(_, key: Key) => {
          const revealed = revealedIds.has(key.id)
          return (
            <Space size={4}>
              <code>{revealed ? (plainValues?.get(key.id) ?? key.key_value) : key.key_value}</code>
              <Button
                size="small"
                type="text"
                loading={revealLoadingId === key.id}
                icon={revealed ? <EyeInvisibleOutlined /> : <EyeOutlined />}
                onClick={() => toggleReveal(key)}
                aria-label={revealed ? '隐藏密钥' : '显示密钥'}
              />
            </Space>
          )
        }} />
        <Table.Column title="最近使用" dataIndex="last_used_at" width={150}
          render={(value) => (value ? dayjs(value * 1000).format('MM-DD HH:mm:ss') : '-')} />
        <Table.Column title="最近错误" dataIndex="last_error" ellipsis render={(value) => value || '-'} />
        <Table.Column title="操作" width={240} render={(_, key: Key) => (
          <Space>
            <Button size="small" onClick={() => { editForm.setFieldsValue({ name: key.name, key_value: key.key_value }); setEditingKey(key) }}>编辑</Button>
            <Popconfirm title="确认删除该密钥？" onConfirm={async () => {
              try { await api('DELETE', `/api/keys/${key.id}`); onSaved() } catch (e: unknown) { message.error(e instanceof Error ? e.message : String(e)) }
            }}>
              <Button size="small" danger>删除</Button>
            </Popconfirm>
          </Space>
        )} />
      </Table>

      <Modal title="编辑密钥" open={!!editingKey} onOk={saveKeyEdit} onCancel={() => setEditingKey(null)} destroyOnClose>
        <Form form={editForm} layout="vertical">
          <Form.Item name="name" label="名称（日志、统计、模型绑定处显示）" rules={[{ required: true, message: '请输入名称' }]}>
            <Input placeholder="如：主力账号" maxLength={100} />
          </Form.Item>
          <Form.Item
            name="key_value"
            label="密钥值"
            extra="保持脱敏值（含 ****）不变则不修改原密钥；输入新值则替换"
            rules={[{ required: true, message: '请输入密钥值' }]}
          >
            <Input placeholder="sk-..." />
          </Form.Item>
        </Form>
      </Modal>

      <Modal title={`新增密钥（提供商：${provider.name}）`} open={open} onOk={submitKeys} onCancel={() => setOpen(false)} destroyOnClose>
        <Form form={form} layout="vertical">
          <Form.Item name="name" label="名称（日志、统计、模型绑定处显示）" rules={[{ required: true, message: '请输入名称' }]}>
            <Input placeholder="如：主力账号" maxLength={100} />
          </Form.Item>
          <Form.Item name="key_value" label="密钥" rules={[{ required: true, message: '请输入密钥' }]}>
            <Input placeholder="sk-..." />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}
