import { useEffect, useState } from 'react'
import { Alert, Button, Card, Form, Input, InputNumber, Modal, Select, Switch, Tooltip, message } from 'antd'
import { QuestionCircleOutlined } from '@ant-design/icons'
import { api } from '../api'
import { formatCounts } from '../utils/format'
import NotifyChannelsPanel from '../components/NotifyChannelsPanel'

type Settings = Record<string, any>
type Model = { id: number; name: string; type: string; protocol: string; provider_id: number; status: string }
type Provider = { id: number; name: string }
type LogRoute = { name: string; kind: 'route' | 'direct'; endpoint?: string }

const LADDER_PRESETS = ['10s', '30s', '1m', '3m', '5m', '15m', '30m']

const HelpIcon = ({ tip }: { tip: string }) => (
  <Tooltip title={tip}>
    <QuestionCircleOutlined style={{ marginLeft: 4, color: '#8f8f8f', cursor: 'help' }} />
  </Tooltip>
)

const numericRanges: Record<string, [number, number]> = {
  'breaker.disable_threshold': [1, 100],
  'breaker.max_hops': [1, 10],
  'retry.cooldown_s': [1, 86400],
  'stream.idle_timeout_s': [1, 86400],
  'capture.retention_days': [1, 365],
  'log.retention_days': [0, 3650],
  'affinity.ttl_s': [10, 86400],
  'audio.max_upload_mb': [1, 200],
  'quota.warn_pct': [1, 99],
  'quota.check_interval_s': [30, 86400],
  'quota.repeat_interval_h': [0, 720],
  'probe.interval_s': [60, 86400],
  'probe.degraded_multiplier': [1, 24],
  'probe.timeout_s': [1, 300],
  'probe.max_concurrency': [1, 16],
  'probe.max_per_cycle': [1, 200],
  'probe.max_interval_s': [60, 86400],
}

type Section =
  | 'breaker'
  | 'retry'
  | 'stream'
  | 'capture'
  | 'affinity'
  | 'audio'
  | 'quota'
  | 'probe'
  | 'notification'
  | 'autostart'
  | 'update'
  | 'danger'

const sectionLabels: Record<Section, string> = {
  breaker: '熔断策略',
  retry: '重试配置',
  stream: '流式处理',
  capture: '日志与捕获',
  affinity: '会话亲和',
  audio: '上传限制',
  quota: '配额告警',
  probe: '探测恢复',
  notification: '通知中心',
  autostart: '开机自启',
  update: '版本更新',
  danger: '危险操作',
}

// Select mode="tags" 键入的标签始终是字符串，而默认值自服务端反序列化为数字；
// 统一归一化为 100-599 的整数，避免后端 intArr 因字符串元素拒绝保存。
const normalizeStatuses = (v: unknown): number[] => {
  if (!Array.isArray(v)) throw new Error('可重试 HTTP 状态码必须是数组')
  const out: number[] = []
  for (const raw of v) {
    const n = Number(raw)
    if (!Number.isInteger(n) || n < 100 || n > 599) {
      throw new Error(`无效的 HTTP 状态码：${String(raw)}`)
    }
    if (!out.includes(n)) out.push(n)
  }
  return out.sort((a, b) => a - b)
}

export default function Settings() {
  const [settings, setSettings] = useState<Settings | null>(null)
  const [models, setModels] = useState<Model[]>([])
  const [providers, setProviders] = useState<Provider[]>([])
  const [routes, setRoutes] = useState<LogRoute[]>([])
  const [form] = Form.useForm()
  const [activeSection, setActiveSection] = useState<Section>('breaker')
  const captureOn = Form.useWatch('capture.enabled', form)
  const [autostart, setAutostart] = useState<{enabled: boolean; running: boolean; manager: string; detail: string} | null>(null)
  const [autostartBusy, setAutostartBusy] = useState(false)
  const load = async () => {
    try {
      const [s, m, p, rt] = await Promise.all([
        api('GET', '/api/settings'),
        api<Model[]>('GET', '/api/models'),
        api<Provider[]>('GET', '/api/providers'),
        api<LogRoute[]>('GET', '/api/logs/routes'),
      ])
      setSettings(s)
      setModels(m)
      setProviders(p)
      setRoutes(rt)
      form.setFieldsValue(s)
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
      return
    }
    try {
      setAutostart(await api('GET', '/api/settings/autostart'))
    } catch (e) {
      setAutostart(null)
      message.error(e instanceof Error ? e.message : String(e))
    }
  }
  useEffect(() => { load() }, [])

  const providerName = (id: number) => providers.find((p) => p.id === id)?.name ?? `#${id}`

  const save = async () => {
    const values = await form.validateFields()
    const payload: Settings = {}
    for (const [k, v] of Object.entries(values)) {
      if (v !== undefined && v !== null) payload[k] = v
    }
    try {
      if ('retry.statuses' in payload) payload['retry.statuses'] = normalizeStatuses(payload['retry.statuses'])
      const updated = await api('PUT', '/api/settings', payload)
      setSettings(updated)
      message.success('已保存，即时生效')
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const confirmCleanup = () => {
    Modal.confirm({
      title: '确认立即清理过期数据？',
      content: '将按当前保留天数立即删除过期的请求日志、尝试日志、统计与内容日志，不等下一轮自动清理。该操作不可恢复。',
      okText: '立即清理',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          const r = await api('POST', '/api/maintenance/cleanup')
          message.success(`已清理：${formatCounts(r.deleted) || '无过期数据'}`)
        } catch (e: any) {
          message.error(e.message)
        }
      },
    })
  }

  const confirmClearStats = () => {
    Modal.confirm({
      title: '确认清空全部统计数据？',
      content: '将删除全部请求日志、尝试日志与每日统计（内容日志保留）。此操作不可恢复。',
      okText: '清空统计',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          const r = await api('POST', '/api/maintenance/clear-stats', { confirm: true })
          message.success(`已清空：${formatCounts(r.cleared)}`)
        } catch (e: any) {
          message.error(e.message)
        }
      },
    })
  }

  const toggleAutostart = async () => {
    if (autostartBusy) return
    setAutostartBusy(true)
    try {
      const u = await api('PUT', '/api/settings/autostart', { enabled: !(autostart?.enabled ?? false) })
      setAutostart(u)
      message.success(u.enabled ? '已开启开机自启' : '已关闭开机自启')
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    } finally {
      setAutostartBusy(false)
    }
  }

  if (!settings) return null

  return (
    <div style={{ display: 'flex', gap: 24, minHeight: 'calc(100vh - 112px)' }}>
      {/* 侧边栏导航 */}
      <aside style={{
        width: 200,
        flexShrink: 0,
      }}>
        <div style={{
          background: '#ffffff',
          border: '1px solid #ebebeb',
          borderRadius: 6,
          overflow: 'hidden',
        }}>
          <div style={{
            padding: '12px 16px',
            borderBottom: '1px solid #ebebeb',
            background: '#fafafa',
          }}>
            <div className="eyebrow">配置分组</div>
          </div>
          {(['breaker', 'retry', 'stream', 'capture', 'affinity', 'audio', 'quota', 'probe', 'notification', 'autostart', 'update'] as Section[]).map(sec => (
            <div
              key={sec}
              onClick={() => setActiveSection(sec)}
              style={{
                padding: '10px 16px',
                cursor: 'pointer',
                color: activeSection === sec ? '#171717' : '#4d4d4d',
                background: activeSection === sec ? '#fafafa' : '#ffffff',
                borderLeft: activeSection === sec ? '3px solid #0070f3' : '3px solid transparent',
                fontSize: 14,
                fontWeight: activeSection === sec ? 500 : 400,
                transition: 'all 0.2s ease',
                borderBottom: '1px solid #f2f2f2',
              }}
              onMouseEnter={(e) => {
                if (activeSection !== sec) {
                  e.currentTarget.style.background = '#fafafa'
                }
              }}
              onMouseLeave={(e) => {
                if (activeSection !== sec) {
                  e.currentTarget.style.background = '#ffffff'
                }
              }}
            >
              {sectionLabels[sec]}
            </div>
          ))}
          <div
            onClick={() => setActiveSection('danger')}
            style={{
              padding: '10px 16px',
              cursor: 'pointer',
              color: activeSection === 'danger' ? '#171717' : '#4d4d4d',
              background: activeSection === 'danger' ? '#fafafa' : '#ffffff',
              borderLeft: activeSection === 'danger' ? '3px solid #ee0000' : '3px solid transparent',
              fontSize: 14,
              fontWeight: activeSection === 'danger' ? 500 : 400,
              transition: 'all 0.2s ease',
            }}
            onMouseEnter={(e) => {
              if (activeSection !== 'danger') {
                e.currentTarget.style.background = '#fafafa'
              }
            }}
            onMouseLeave={(e) => {
              if (activeSection !== 'danger') {
                e.currentTarget.style.background = '#ffffff'
              }
            }}
          >
            {sectionLabels.danger}
          </div>
        </div>
      </aside>

      {/* 内容区域 */}
      <main style={{ flex: 1, minWidth: 0 }}>
        <Card
          title={
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <span>{sectionLabels[activeSection]}</span>
              {activeSection !== 'danger' && activeSection !== 'autostart' && (
                <Button type="primary" onClick={save}>保存配置</Button>
              )}
            </div>
          }
          style={{ border: '1px solid #ebebeb' }}
        >
          <Form form={form} layout="vertical">
            {/* 熔断策略 */}
            {activeSection === 'breaker' && (
              <>
                <Form.Item label={<span>熔断阶梯（按顺序升级，末档重复）</span>} name="breaker.cooldown_ladder">
                  <Select mode="tags" placeholder="时长" tokenSeparators={[',']} options={LADDER_PRESETS.map((v) => ({ value: v, label: v }))} />
                </Form.Item>
                <Form.Item
                  label={<span>禁用阈值（连续失败次数）<HelpIcon tip="默认 3：失败1→30s，失败2→1m，失败3→永久禁用。可在「探测恢复」里开启自动探测解禁，否则需要手动解禁" /></span>}
                  name="breaker.disable_threshold"
                >
                  <InputNumber min={numericRanges['breaker.disable_threshold'][0]} max={numericRanges['breaker.disable_threshold'][1]} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item label={<span>单请求最大转移模型数<HelpIcon tip="默认 3：按路由权重依次尝试不同模型；每个模型会先耗尽其全部可用密钥，再计入一次 hop" /></span>} name="breaker.max_hops">
                  <InputNumber min={1} max={10} style={{ width: '100%' }} />
                </Form.Item>
              </>
            )}

            {/* 重试配置 */}
            {activeSection === 'retry' && (
              <>
                <Form.Item label={<span>重试冷却秒数（429 有 Retry-After 时优先）</span>} name="retry.cooldown_s">
                  <InputNumber min={1} max={86400} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item 
                  label={<span>可重试 HTTP 状态码<HelpIcon tip="遇到这些状态码时会先换同模型其他密钥，该模型全部密钥失败后再换下一个路由模型" /></span>} 
                  name="retry.statuses"
                >
                  <Select mode="tags" placeholder="如 401, 429, 500" tokenSeparators={[',']} />
                </Form.Item>
              </>
            )}

            {/* 流式处理 */}
            {activeSection === 'stream' && (
              <>
                <Form.Item label={<span>流式空闲超时秒数</span>} name="stream.idle_timeout_s">
                  <InputNumber min={1} max={86400} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item label={<span>自动注入 include_usage 获取精确 token</span>} name="stream.inject_usage" valuePropName="checked">
                  <Switch />
                </Form.Item>
              </>
            )}

            {/* 日志与捕获 */}
            {activeSection === 'capture' && (
              <>
                <Form.Item
                  label={<span>捕获成功请求<HelpIcon tip="关闭时默认记录真正转发失败的请求/响应，便于排查。路由全部实例无效（未发出上游请求）无论开关都不记。开启后成功失败都记。" /></span>}
                  name="capture.enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                {captureOn ? (
                  <Alert
                    type="warning"
                    showIcon
                    style={{ marginBottom: 16 }}
                    message="开启后成功请求的全文也会写入本地 SQLite（content_log），注意敏感数据暴露风险"
                  />
                ) : (
                  <Alert
                    type="info"
                    showIcon
                    style={{ marginBottom: 16 }}
                    message="关闭时仍会记录转发失败的请求/响应（受白名单与保留期约束）；成功请求与全部实例无效不记"
                  />
                )}
                <Form.Item label={<span>捕获路由白名单（空 = 全部路由，含 provider/model 直达；对成功和失败同样生效）</span>} name="capture.routes">
                  <Select
                    mode="tags"
                    placeholder="逻辑路由名或 provider/model"
                    tokenSeparators={[',']}
                    options={routes.map((r) => ({ value: r.name, label: r.name }))}
                  />
                </Form.Item>
                <Form.Item label={<span>内容日志保留天数</span>} name="capture.retention_days">
                  <InputNumber min={1} max={365} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item label={<span>请求日志保留天数（0 = 永久）</span>} name="log.retention_days">
                  <InputNumber min={0} max={3650} style={{ width: '100%' }} />
                </Form.Item>
              </>
            )}

            {/* 会话亲和 */}
            {activeSection === 'affinity' && (
              <>
                <Form.Item
                  label={<span>会话亲和（同会话粘住上次成功的模型，最大化上游缓存命中）<HelpIcon tip="粘住同模型同 key，保证会话内请求路由到相同后端" /></span>}
                  name="affinity.enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <Form.Item label={<span>会话 ID 请求头（未传时按消息前缀哈希自动识别会话）<HelpIcon tip="支持多个请求头，按顺序取第一个有值的，如 X-Session-ID, X-Request-ID" /></span>} name="affinity.headers">
                  <Select mode="tags" placeholder="X-Session-ID" tokenSeparators={[',']} />
                </Form.Item>
                <Form.Item label={<span>会话亲和记忆时长（秒）</span>} name="affinity.ttl_s">
                  <InputNumber min={10} max={86400} style={{ width: '100%' }} />
                </Form.Item>
              </>
            )}

            {activeSection === 'audio' && (
              <>
                <Form.Item
                  label={<span>STT 上传上限（MB）<HelpIcon tip="语音识别 multipart 请求体上限，默认 25（OpenAI 官方上限）；Groq 等兼容端点可调高" /></span>}
                  name="audio.max_upload_mb"
                >
                  <InputNumber min={1} max={200} style={{ width: '100%' }} />
                </Form.Item>
              </>
            )}

            {/* 配额告警 */}
            {activeSection === 'quota' && (
              <>
                <Form.Item
                  label={<span>启用配额告警<HelpIcon tip="用量跨过阈值时向下方配置的渠道发送通知。未配置渠道时不会外发任何消息；虚拟密钥硬限额（超限返回 402）始终生效，与本开关无关" /></span>}
                  name="quota.alert_enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <Form.Item
                  label={<span>预警阈值（%）<HelpIcon tip="默认 80。可按密钥单独覆盖；达到 100%（用满额度）固定按「超限」通知，不受此阈值影响" /></span>}
                  name="quota.warn_pct"
                >
                  <InputNumber min={1} max={99} style={{ width: '100%' }} addonAfter="%" />
                </Form.Item>
                <Form.Item
                  label={<span>扫描间隔（秒）<HelpIcon tip="默认 300（5 分钟）。用量是请求结束后累计的，告警在下一个扫描周期发出；改小可更快发现，代价是更频繁读库" /></span>}
                  name="quota.check_interval_s"
                >
                  <InputNumber min={30} max={86400} style={{ width: '100%' }} addonAfter="秒" />
                </Form.Item>
                <Form.Item
                  label={<span>重复提醒间隔（小时）<HelpIcon tip="0（默认）表示只在跨档位时通知一次。设为正数后，持续处于预警/超限状态的密钥会按该间隔重复提醒" /></span>}
                  name="quota.repeat_interval_h"
                >
                  <InputNumber min={0} max={720} style={{ width: '100%' }} addonAfter="小时" />
                </Form.Item>
              </>
            )}

            {/* 定时探测与自动解禁：默认关闭，探测是真实调用，会产生上游费用 */}
            {activeSection === 'probe' && (
              <>
                <Alert
                  type="info"
                  showIcon
                  style={{ marginBottom: 16 }}
                  message="自动恢复会向真实上游发请求"
                  description="探测会消耗少量 token（图片/语音会产生真实费用），只恢复自动禁用的组合；手动禁用、默认的 401/403、以及图片/语音/视频类型不会自动探测。"
                />
                <Form.Item
                  label={<span>启用自动探测解禁<HelpIcon tip="默认关闭。开启后，被自动禁用的「模型 × 密钥」组合会按间隔发起最小真实请求，成功后解除该组合的禁用。手动禁用永远不会被自动恢复" /></span>}
                  name="probe.recover_enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <Form.Item
                  label={<span>探测范围<HelpIcon tip="「任意被禁组合」会恢复部分失效的密钥（模型仍有其他密钥可用时降低频率）；「仅模型全部被禁」成本最低，但模型恢复后剩余被禁密钥不会再被探测，需要手动清理" /></span>}
                  name="probe.mode"
                >
                  <Select options={[
                    { value: 'banned_any', label: '任意被禁组合（推荐）' },
                    { value: 'disabled_only', label: '仅模型全部被禁时' },
                  ]} />
                </Form.Item>
                <Form.Item
                  label={<span>基础间隔（秒）<HelpIcon tip="模型全部密钥被禁用时的探测间隔，默认 300（5 分钟）。模型仍有可用密钥时按下方倍数降低频率" /></span>}
                  name="probe.interval_s"
                >
                  <InputNumber min={numericRanges['probe.interval_s'][0]} max={numericRanges['probe.interval_s'][1]} style={{ width: '100%' }} addonAfter="秒" />
                </Form.Item>
                <Form.Item
                  label={<span>模型仍可用时的间隔倍数<HelpIcon tip="默认 4：模型还有可用密钥时，被禁组合按 4 倍基础间隔探测（5 分钟 × 4 = 20 分钟）。设为 1 表示不降频" /></span>}
                  name="probe.degraded_multiplier"
                >
                  <InputNumber min={1} max={24} style={{ width: '100%' }} addonAfter="倍" />
                </Form.Item>
                <Form.Item
                  label={<span>单次探测超时（秒）<HelpIcon tip="默认 15 秒，且不会超过提供商自身的超时配置。后台探测用短超时，避免挂起的上游占住探测并发" /></span>}
                  name="probe.timeout_s"
                >
                  <InputNumber min={1} max={300} style={{ width: '100%' }} addonAfter="秒" />
                </Form.Item>
                <Form.Item
                  label={<span>并发上限<HelpIcon tip="同时进行的探测请求数，默认 2。同一模型内部串行，不同模型可并行" /></span>}
                  name="probe.max_concurrency"
                >
                  <InputNumber min={1} max={16} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item
                  label={<span>单轮最多探测数<HelpIcon tip="默认 20。启动或配置开启后候选可能很多，用这个上限避免一次性打满上游；未探到的候选下一轮继续" /></span>}
                  name="probe.max_per_cycle"
                >
                  <InputNumber min={1} max={200} style={{ width: '100%' }} />
                </Form.Item>
                <Form.Item
                  label={<span>退避上限（秒）<HelpIcon tip="默认 3600（1 小时）。探测连续失败时按基础间隔指数退避，到上限后固定按该间隔重试" /></span>}
                  name="probe.max_interval_s"
                >
                  <InputNumber min={numericRanges['probe.max_interval_s'][0]} max={numericRanges['probe.max_interval_s'][1]} style={{ width: '100%' }} addonAfter="秒" />
                </Form.Item>
                <Form.Item
                  label={<span>允许探测 401/403<HelpIcon tip="默认关闭。认证类错误通常不会自愈，高频探测死 key 还可能触发上游风控；确认是临时鉴权故障或额度恢复后才建议开启" /></span>}
                  name="probe.recover_auth"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <Form.Item
                  label={<span>参与探测的模型类型<HelpIcon tip="默认只探测 chat / embedding / rerank。图片、语音会产生真实费用，请确认成本后再勾选；视频探测会提交一次真实渲染，固定不参与" /></span>}
                  name="probe.types"
                >
                  <Select mode="multiple" options={[
                    { value: 'chat', label: 'chat' },
                    { value: 'embedding', label: 'embedding' },
                    { value: 'rerank', label: 'rerank' },
                    { value: 'image', label: 'image（会产生图片费用）' },
                    { value: 'tts', label: 'tts（会产生语音费用）' },
                    { value: 'stt', label: 'stt（会产生转写费用）' },
                    { value: 'video', label: 'video（固定不参与）', disabled: true },
                  ]} />
                </Form.Item>
              </>
            )}

            {/* 通知中心：站内通知只写本地库、不外发，因此默认开启 */}
            {activeSection === 'notification' && (
              <>
                <Form.Item
                  label={<span>记录模型健康事件<HelpIcon tip="模型的全部绑定密钥被禁用（路由再也选不中它）及其恢复，各记一条站内通知。冷却中、未绑定密钥等会自愈的状态不记，避免刷屏。站内通知只写本地数据库，不外发" /></span>}
                  name="notify.model_health_enabled"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px' }}>
                  通知在顶栏铃铛里查看，支持标记已读/未读与删除。配额类事件（预警、超限、外发失败）由
                  「设置 → 配额告警」的开关控制——关掉后配额类事件连站内也不记。
                </div>
              </>
            )}

            {activeSection === 'autostart' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
                <div style={{ fontSize: 15, fontWeight: 500, color: '#171717' }}>开机自动启动</div>
                <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px' }}>
                  登录后自动启动 OmniGate（Linux 可配合 enable-linger 未登录即启；Windows 下次登录生效）。
                  当前状态：{autostart?.detail ?? '加载中'}
                </div>
                <Switch checked={autostart?.enabled ?? false} loading={autostartBusy}
                  onChange={toggleAutostart} />
              </div>
            )}

            {/* 版本更新：唯一的出站"打卡"请求，给个总开关 */}
            {activeSection === 'update' && (
              <>
                <Form.Item
                  label={<span>进入管理台时自动检查更新<HelpIcon tip="开启后页面加载会查询一次 GitHub 最新版本（服务端缓存 1 小时，不会反复请求）。关闭后不再自动查询，顶栏的「重新检查」按钮仍可手动触发" /></span>}
                  name="update.auto_check"
                  valuePropName="checked"
                >
                  <Switch />
                </Form.Item>
                <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px' }}>
                  顶栏版本区显示当前版本，发现新版本时打红点；点开可看更新说明、一键更新，或跳到
                  GitHub 发布页。一键更新会校验 sha256 后替换程序文件（npm 安装则走 npm 全局升级），
                  后台运行的实例更新完会自动重启。
                </div>
              </>
            )}


            {/* 危险操作 */}
            {activeSection === 'danger' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 24 }}>
                <div>
                  <div style={{ fontSize: 15, fontWeight: 500, color: '#171717', marginBottom: 8 }}>
                    立即清理过期数据
                  </div>
                  <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px', marginBottom: 12 }}>
                    按保留天数立即删除过期的请求日志 / 尝试日志 / 统计 / 内容日志，不等下一轮自动清理
                  </div>
                  <Button danger ghost onClick={confirmCleanup}>立即清理</Button>
                </div>
                <div style={{ height: 1, background: '#ebebeb' }} />
                <div>
                  <div style={{ fontSize: 15, fontWeight: 500, color: '#171717', marginBottom: 8 }}>
                    清空统计数据
                  </div>
                  <div style={{ color: '#8f8f8f', fontSize: 13, lineHeight: '20px', marginBottom: 12 }}>
                    删除全部请求日志与每日统计（内容日志保留），不可恢复
                  </div>
                  <Button danger onClick={confirmClearStats}>清空统计</Button>
                </div>
              </div>
            )}
          </Form>
          {/* 渠道管理有自己的 Form（新增/编辑弹窗），放在外层 Form 之外避免表单嵌套 */}
          {activeSection === 'quota' && (
            <div style={{ marginTop: 24, paddingTop: 24, borderTop: '1px solid #ebebeb' }}>
              <NotifyChannelsPanel />
            </div>
          )}
        </Card>
      </main>
    </div>
  )
}
