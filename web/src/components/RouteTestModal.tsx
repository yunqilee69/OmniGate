import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Modal, Select, Space, Spin, Typography, message } from 'antd'
import { ThunderboltOutlined } from '@ant-design/icons'
import { api } from '../api'
import { sampleBody, routePath } from '../helpers/requestSamples'
import { parseChatTestResponse } from '../helpers/routeTest'

interface TestRoute {
  id: number
  name: string
  endpoint: string
}

interface VirtualKey {
  id: number
  key_value: string
  name: string
  status: string
  allowed_routes: string[]
  allowed_routes_invalid?: boolean
}

interface ResultState {
  ok: boolean
  status: number
  ms: number
  text: string
}

const TEST_MAX_TOKENS = 32

export default function RouteTestModal({ route, onClose }: {
  route: TestRoute | null
  onClose: () => void
}) {
  const [keys, setKeys] = useState<VirtualKey[]>([])
  const [keysLoading, setKeysLoading] = useState(false)
  const [selectedID, setSelectedID] = useState<number>()
  const [keyValue, setKeyValue] = useState('')
  const [keyLoading, setKeyLoading] = useState(false)
  const [testing, setTesting] = useState(false)
  const [result, setResult] = useState<ResultState | null>(null)

  useEffect(() => {
    setKeys([])
    setSelectedID(undefined)
    setKeyValue('')
    setResult(null)
    if (!route) return

    let current = true
    setKeysLoading(true)
    api<VirtualKey[]>('GET', '/api/virtual-keys')
      .then((items) => {
        if (current) setKeys(items.filter((item) =>
          item.status === 'active' &&
          !item.allowed_routes_invalid &&
          (!item.allowed_routes?.length || item.allowed_routes.includes(route.name)),
        ))
      })
      .catch((e: unknown) => {
        if (current) message.error(e instanceof Error ? e.message : String(e))
      })
      .finally(() => {
        if (current) setKeysLoading(false)
      })

    return () => { current = false }
  }, [route?.id])

  useEffect(() => {
    setKeyValue('')
    setResult(null)
    if (!route || !selectedID) return

    let current = true
    setKeyLoading(true)
    api<{ key_value: string }>('GET', `/api/virtual-keys/${selectedID}/reveal-key`)
      .then((data) => {
        if (current) setKeyValue(data.key_value)
      })
      .catch((e: unknown) => {
        if (current) message.error(e instanceof Error ? e.message : String(e))
      })
      .finally(() => {
        if (current) setKeyLoading(false)
      })

    return () => { current = false }
  }, [route?.id, selectedID])

  const keyOptions = useMemo(() => keys.map((item) => ({
    value: item.id,
    label: `${item.name}（${item.key_value}）`,
  })), [keys])

  if (!route) return null

  const runTest = async () => {
    if (!selectedID || !keyValue) {
      message.warning('请先选择虚拟密钥')
      return
    }
    const endpoint = route.endpoint || 'completions'
    setTesting(true)
    setResult(null)
    const started = performance.now()
    try {
      const res = await fetch(routePath(route), {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${keyValue}`,
          ...(endpoint === 'messages' ? { 'anthropic-version': '2023-06-01' } : {}),
        },
        body: JSON.stringify(sampleBody(route.name, endpoint, false, TEST_MAX_TOKENS)),
      })
      const ms = Math.round(performance.now() - started)
      const raw = await res.text()
      const parsed = parseChatTestResponse(endpoint, raw, res.ok)
      setResult({ ok: parsed.ok, status: res.status, ms, text: parsed.text })
    } catch (e) {
      setResult({
        ok: false,
        status: 0,
        ms: Math.round(performance.now() - started),
        text: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setTesting(false)
    }
  }

  const resultDetail = result ? `HTTP ${result.status || '网络错误'} · ${result.ms}ms` : ''

  return (
    <Modal
      title={`测试路由 — ${route.name}`}
      open={!!route}
      onCancel={onClose}
      destroyOnHidden
      width={620}
      footer={[
        <Button key="close" onClick={onClose}>关闭</Button>,
        <Button
          key="test"
          type="primary"
          icon={<ThunderboltOutlined />}
          loading={testing}
          disabled={!selectedID || !keyValue || keyLoading || keysLoading}
          onClick={() => void runTest()}
        >
          发送测试请求
        </Button>,
      ]}
    >
      <Space direction="vertical" size={16} style={{ width: '100%' }}>
        <Alert
          type="warning"
          showIcon
          message="这会真实调用上游模型"
          description="请求由当前浏览器发送，会计入所选虚拟密钥的用量，并受其限额与限流规则影响。测试最多请求 32 个输出 token。"
        />
        <div>
          <Typography.Text strong>虚拟密钥</Typography.Text>
          <Select
            showSearch
            optionFilterProp="label"
            placeholder="选择允许访问该路由的启用密钥"
            value={selectedID}
            onChange={setSelectedID}
            options={keyOptions}
            loading={keysLoading}
            notFoundContent={keysLoading ? <Spin size="small" /> : '没有可用于该路由的启用密钥'}
            style={{ width: '100%', marginTop: 6 }}
          />
          {keyLoading && <Typography.Text type="secondary"> 正在安全读取密钥…</Typography.Text>}
        </div>
        {result && (
          <Alert
            type={result.ok ? 'success' : 'error'}
            showIcon
            message={`${result.ok ? '测试成功，已收到模型内容' : '测试失败'}（${resultDetail}）`}
            description={
              <Typography.Paragraph
                style={{ marginBottom: 0, fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}
                copyable={result.text ? { text: result.text } : false}
              >
                {result.text || '没有返回内容'}
              </Typography.Paragraph>
            }
          />
        )}
      </Space>
    </Modal>
  )
}
