import { useEffect, useState } from 'react'
import { Alert, Button, Descriptions, Modal, Progress, Space, Tabs, Tag, Tooltip, Typography } from 'antd'
import { ThunderboltOutlined } from '@ant-design/icons'
import { endpointLabel } from '../constants/endpoints'
import { buildCurl, buildCurlCmd, CodeBlock, endpointPath, routePath, sampleBody } from '../helpers/requestSamples'
import { formatCost, formatNumber } from '../utils/format'
import { getPortalKey } from './portalApi'
import { avatarColor, mcpToolsText, priceText, type PlazaItem, type PlazaPrice } from './plaza'

// 一键测试只对能用「一个最小请求体」跑通的端点开放：stt 要上传音频、video 是异步任务、
// image/tts 返回二进制，都不适合一个按钮代劳（mcp 用 JSON-RPC 的 tools/list，只是列工具，
// 成本极低，因此可测）——其余端点引导复制 curl 自行测试。
const TESTABLE = new Set(['completions', 'messages', 'responses', 'gemini', 'embedding', 'rerank', 'mcp'])

// 测试请求刻意压到很小的输出上限，避免用户点一下按钮就被扣掉一整段长回答的费用。
const TEST_MAX_TOKENS = 32

/** 计费口径说明：多目标加权平均 / 混合计费都必须在界面上讲清楚，否则价格看着像假的。 */
function priceNote(p: PlazaPrice): string | null {
  if (!p.weighted) return null
  const base = '按各目标模型的流量权重加权平均'
  return p.mixed ? `${base}；该模型含按次计费的目标，此处只统计占流量主导的计费模式` : base
}

function usageText(u?: { total: number; errors: number; avg_latency_ms: number; avg_tps: number }): string {
  if (!u || u.total === 0) return '近 30 天暂无调用'
  const parts = [`近 30 天调用 ${formatNumber(u.total)} 次`]
  if (u.errors > 0) parts.push(`失败 ${formatNumber(u.errors)} 次`)
  if (u.avg_latency_ms > 0) parts.push(`平均延迟 ${Math.round(u.avg_latency_ms)}ms`)
  if (u.avg_tps > 0) parts.push(`平均速度 ${u.avg_tps.toFixed(1)} tok/s`)
  return parts.join(' · ')
}

function TestResult({ state }: { state: TestResultState | null }) {
  if (!state) return null
  const detail = state.status > 0 ? `HTTP ${state.status} · ${state.ms}ms` : '请求未发出'
  return state.ok ? (
    <Alert
      type="success"
      showIcon
      message={`调用成功（${detail}）`}
      description={
        <Typography.Text style={{ fontSize: 12 }} copyable={{ text: state.text }}>
          {state.text || '（返回内容为空）'}
        </Typography.Text>
      }
    />
  ) : (
    <Alert
      type="error"
      showIcon
      message={`调用失败（${detail}）`}
      description={<span style={{ fontSize: 12, whiteSpace: 'pre-wrap' }}>{state.text || '未知错误'}</span>}
    />
  )
}

interface TestResultState {
  ok: boolean
  status: number
  ms: number
  text: string
}

/** 从各端点响应里取出最像「答案」的一段，取不到就退化成原始 JSON 片段。 */
function extractReply(endpoint: string, raw: string): string {
  let j: any
  try {
    j = JSON.parse(raw)
  } catch {
    return raw.slice(0, 400)
  }
  if (j?.error) {
    const msg = typeof j.error === 'string' ? j.error : j.error?.message
    return `上游返回错误：${msg ?? JSON.stringify(j.error).slice(0, 300)}`
  }
  if (endpoint === 'completions') return j?.choices?.[0]?.message?.content ?? JSON.stringify(j).slice(0, 400)
  if (endpoint === 'messages') {
    const text = (j?.content ?? []).map((b: any) => b?.text).filter(Boolean).join('')
    return text || JSON.stringify(j).slice(0, 400)
  }
  if (endpoint === 'responses') return j?.output_text ?? JSON.stringify(j).slice(0, 400)
  if (endpoint === 'embedding') return `向量维度 ${j?.data?.[0]?.embedding?.length ?? '未知'}`
  if (endpoint === 'rerank') return `返回 ${(j?.results ?? []).length} 条重排结果`
  if (endpoint === 'mcp') {
    const tools = j?.result?.tools
    if (Array.isArray(tools)) {
      const names = tools.map((t: any) => t?.name).filter(Boolean)
      return `可用工具 ${tools.length} 个${names.length ? '：' + names.join('、') : ''}`
    }
    return JSON.stringify(j).slice(0, 300)
  }
  return JSON.stringify(j).slice(0, 400)
}

export default function PortalModelDetail({ item, onClose }: { item: PlazaItem | null; onClose: () => void }) {
  const [testing, setTesting] = useState(false)
  const [result, setResult] = useState<TestResultState | null>(null)

  // 换模型/重开弹窗时清掉上一次的测试结果，避免把 A 的输出留在 B 的弹窗里。
  useEffect(() => {
    setResult(null)
    setTesting(false)
  }, [item?.key])

  if (!item) return null

  const base = window.location.origin
  const path = item.endpoint === 'mcp' ? routePath({ name: item.name, endpoint: 'mcp' }) : endpointPath(item.endpoint)
  const testable = TESTABLE.has(item.endpoint)
  const note = priceNote(item.price)

  const runTest = async () => {
    setTesting(true)
    setResult(null)
    const started = performance.now()
    try {
      const res = await fetch(path, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          // 测试就用门户自己持有的密钥原文——与用户复制 curl 后手跑是同一条链路。
          ...(getPortalKey() ? { Authorization: `Bearer ${getPortalKey()}` } : {}),
          ...(item.endpoint === 'messages' ? { 'anthropic-version': '2023-06-01' } : {}),
        },
        body: JSON.stringify(sampleBody(item.name, item.endpoint, false, TEST_MAX_TOKENS)),
      })
      const ms = Math.round(performance.now() - started)
      const raw = await res.text()
      setResult({ ok: res.ok, status: res.status, ms, text: extractReply(item.endpoint, raw) })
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

  return (
    <Modal
      title={
        <Space size={8}>
          <span
            style={{
              display: 'inline-flex',
              width: 22,
              height: 22,
              borderRadius: 6,
              background: avatarColor(item.providers[0] ?? item.name),
              color: '#fff',
              fontSize: 12,
              alignItems: 'center',
              justifyContent: 'center',
            }}
          >
            {(item.providers[0] ?? item.name).slice(0, 1).toUpperCase()}
          </span>
          <Typography.Text code copyable={{ text: item.name }}>
            {item.name}
          </Typography.Text>
          <Tag style={{ marginInlineEnd: 0 }}>{item.kind === 'route' ? '路由' : '模型'}</Tag>
        </Space>
      }
      open={!!item}
      onCancel={onClose}
      width={760}
      footer={[
        testable ? (
          <Tooltip key="test" title="向本网关真实发一次最小请求，会计入你的用量与配额">
            <Button type="primary" icon={<ThunderboltOutlined />} loading={testing} onClick={() => void runTest()}>
              一键测试
            </Button>
          </Tooltip>
        ) : null,
        <Button key="close" onClick={onClose}>
          关闭
        </Button>,
      ]}
    >
      <Descriptions size="small" column={2} style={{ marginBottom: 16 }}>
        <Descriptions.Item label="调用端点">
          <Typography.Text code copyable={{ text: `${base}${path}` }}>
            {path}
          </Typography.Text>
        </Descriptions.Item>
        <Descriptions.Item label="端点类型">{endpointLabel(item.endpoint)}</Descriptions.Item>
        <Descriptions.Item label="价格口径">
          {item.endpoint === 'mcp' ? '按上游工具调用' : item.price.billing_mode === 'per_call' ? '按次计费' : '按量计费'}
          {note && (
            <Tooltip title={note}>
              <Tag color="blue" style={{ marginInlineStart: 8, marginInlineEnd: 0 }}>
                加权平均
              </Tag>
            </Tooltip>
          )}
        </Descriptions.Item>
        <Descriptions.Item label="价格">
          {/* MCP 路由没有 token/次数单价，上游按工具调用计费；显示 $0/M 会让人以为免费 */}
          {item.endpoint === 'mcp' ? <span style={{ color: '#8f8f8f' }}>按上游工具调用计费</span> : priceText(item.price)}
        </Descriptions.Item>
        {item.fallback && <Descriptions.Item label="兜底模型">{item.fallback}</Descriptions.Item>}
        {item.remark && (
          <Descriptions.Item label="说明" span={2}>
            {item.remark}
          </Descriptions.Item>
        )}
        {item.endpoint === 'mcp' && (
          <Descriptions.Item label="暴露工具" span={2}>
            {mcpToolsText(item)}
          </Descriptions.Item>
        )}
      </Descriptions>

      {/* MCP 路由没有物理模型目标，工具清单已在上面「暴露工具」里；这里再画一次带权重的目标
          列表只会得出「0 个目标模型 / 该路由未配置目标模型」，把正常的 MCP 路由说成配错了。 */}
      {item.endpoint !== 'mcp' && (
        <>
          <div className="eyebrow" style={{ marginBottom: 8 }}>
            {item.kind === 'route' ? `提供商占比（${item.targets.length} 个目标模型）` : '提供方'}
          </div>
          <div style={{ marginBottom: 16 }}>
            {item.targets.length === 0 ? (
              <Alert type="info" showIcon message="该路由未配置目标模型" />
            ) : (
              item.targets.map((t) => (
                <div key={`${t.provider}/${t.model}`} style={{ marginBottom: 10 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <span
                      style={{
                        display: 'inline-flex',
                        width: 18,
                        height: 18,
                        borderRadius: 4,
                        background: avatarColor(t.provider),
                        color: '#fff',
                        fontSize: 10,
                        alignItems: 'center',
                        justifyContent: 'center',
                        flexShrink: 0,
                      }}
                    >
                      {t.provider.slice(0, 1).toUpperCase()}
                    </span>
                    <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {t.provider}/{t.model}
                    </span>
                    <span style={{ fontSize: 12, color: '#8f8f8f' }}>
                      权重 {t.weight} · {(t.share * 100).toFixed(1)}%
                    </span>
                  </div>
                  <div style={{ display: 'flex', gap: 12, alignItems: 'center' }}>
                    <Progress
                      percent={Number((t.share * 100).toFixed(1))}
                      showInfo={false}
                      size="small"
                      strokeColor="#171717"
                      style={{ flex: 1, marginBottom: 0 }}
                    />
                    <span style={{ fontSize: 12, color: '#4d4d4d', whiteSpace: 'nowrap' }}>
                      {t.billing_mode === 'per_call'
                        ? `${formatCost(t.per_call_price)} / 次`
                        : `输入 ${formatCost(t.input_price)}/M · 输出 ${formatCost(t.output_price)}/M`}
                    </span>
                  </div>
                </div>
              ))
            )}
          </div>
        </>
      )}

      <div className="eyebrow" style={{ marginBottom: 4 }}>
        我的用量
      </div>
      <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 16 }}>
        {usageText(item.usage)}
      </Typography.Text>

      <div className="eyebrow" style={{ marginBottom: 8 }}>
        请求示例
      </div>
      <Tabs
        size="small"
        items={[
          { key: 'curl', label: 'curl', children: <CodeBlock code={buildCurl(base, item.name, item.endpoint, false, TEST_MAX_TOKENS)} /> },
          {
            key: 'curl-win',
            label: 'curl (Windows)',
            children: <CodeBlock code={buildCurlCmd(base, item.name, item.endpoint, false, TEST_MAX_TOKENS)} />,
          },
        ]}
      />

      {testable && (
        <div style={{ marginTop: 16 }}>
          <TestResult state={result} />
        </div>
      )}
    </Modal>
  )
}
