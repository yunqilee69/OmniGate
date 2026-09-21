import { useEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, ReactNode } from 'react'
import {
  Button, Card, Cascader, Collapse, Image, Input, InputNumber, Progress, Select, Space, Tabs, Tag, Tooltip, Typography, Upload, message,
} from 'antd'
import { AudioOutlined, ClearOutlined, DeleteOutlined, DownloadOutlined, ReloadOutlined, SendOutlined, StopOutlined, ToolOutlined, UploadOutlined } from '@ant-design/icons'
import { Link } from 'react-router-dom'
import { Bubble } from '@ant-design/x'
import XMarkdown from '@ant-design/x-markdown'
import { api, getToken } from '../api'
import { isRecord } from '../utils/guards'
import StatusTag from '../components/StatusTag'
interface Route {
  id: number
  name: string
  endpoint: string
  targets?: { model_id: number }[]
}

interface ProviderInfo {
  id: number
  name: string
}

interface VirtualKey {
  id: number
  key_value: string
  name: string
  status: string
}

interface ModelInfo {
  id: number
  name: string
  type: string
  provider_id: number
}

interface EmbeddingResp {
  data?: { index: number; embedding: number[] }[]
  usage?: { prompt_tokens?: number; total_tokens?: number }
}

interface RerankResp {
  results?: { index: number; relevance_score: number }[]
}

interface ImageResp {
  data?: { url?: string; b64_json?: string }[]
  usage?: { input_tokens?: number; output_tokens?: number; total_tokens?: number }
}

interface SttResp {
  text?: string
  language?: string
  duration?: number
  usage?: { type?: string; seconds?: number }
}

interface VideoResp {
  id?: string
  object?: string
  status?: string
  model?: string
  progress?: number
  seconds?: string | number
  size?: string
  error?: { code?: string; message?: string }
}

type VideoTaskStatus = 'queued' | 'in_progress' | 'completed' | 'failed' | 'unknown'

interface VideoTask {
  localId: string
  videoId: string
  target: string
  prompt: string
  size: string
  seconds: string
  status: VideoTaskStatus
  progress?: number
  error?: string
  createdAt: number
  updatedAt: number
  submitMs: number | null
}

interface ToolCall {
  id: string
  type: 'function'
  function: { name: string; arguments: string }
}

interface Usage {
  prompt_tokens?: number
  completion_tokens?: number
  total_tokens?: number
}

// 流式累加器：content 逐字追加；tool_calls 按 delta.index 分片拼装
interface StreamAcc {
  reasoning: string
  content: string
  calls: Map<number, { id?: string; name?: string; args: string }>
  finish: string
  usage?: Usage
}

// 对话消息：assistant 消息可携带 reasoning（思考过程）、tool_calls 与统计信息；tool 消息为 MCP 执行结果。
type Msg =
  | { role: 'user'; content: string }
  | {
      role: 'assistant'
      content: string
      reasoning?: string
      tool_calls?: ToolCall[]
      usage?: Usage
      latency_ms?: number
      aborted?: boolean
      error?: string
    }
  | { role: 'tool'; tool_call_id: string; name: string; content: string; is_error?: boolean; latency_ms?: number }

type OpenAIMessage =
  | { role: 'user' | 'system'; content: string }
  | { role: 'assistant'; content: string; tool_calls?: ToolCall[] }
  | { role: 'tool'; tool_call_id: string; content: string }

interface OpenAITool {
  type: 'function'
  function: { name: string; description: string; parameters: Record<string, unknown> }
}

// 已发现的 MCP 工具。key 为暴露给模型的唯一名；wireName 为发给 MCP 端点的原始名。
interface McpToolInfo {
  key: string
  route: string
  wireName: string
  description: string
  schema: Record<string, unknown>
}

interface McpToolWire {
  name: string
  description?: unknown
  inputSchema?: unknown
}

const MCP_PROTOCOL_VERSION = '2024-11-05'

// ---------- 本地草稿 ----------
// 测试配置与结果临时存于 localStorage：切走菜单或刷新后回来，仍可继续使用与查看。
const DRAFT_KEY = 'omnigate.playground.draft.v1'
const DRAFT_TABS = ['chat', 'embedding', 'rerank', 'image', 'tts', 'stt', 'video']
const TTS_VOICES = ['alloy', 'ash', 'ballad', 'coral', 'echo', 'fable', 'nova', 'onyx', 'sage', 'shimmer', 'verse', 'marin', 'cedar']
const TTS_FORMATS = ['mp3', 'opus', 'aac', 'flac', 'wav', 'pcm']
const VIDEO_SIZES = ['1280x720', '720x1280', '1024x1792', '1792x1024']
const VIDEO_SECONDS = ['4', '8', '12']
const VIDEO_POLL_MS = 8000
const VIDEO_TASK_CAP = 20
const VIDEO_ACTIVE: Partial<Record<VideoTaskStatus, true>> = { queued: true, in_progress: true, unknown: true }

interface Draft {
  tab: string
  chatRoute?: string
  chatProvider?: string
  chatModel?: string
  vkId?: number
  mcpRoutes: string[]
  systemPrompt: string
  temperature: number | null
  maxRounds: number
  msgs: Msg[]
  input: string
  embRoute?: string
  embProvider?: string
  embModel?: string
  embText: string
  embMs: number | null
  embResult: EmbeddingResp | null
  rrkRoute?: string
  rrkProvider?: string
  rrkModel?: string
  rrkQuery: string
  rrkDocs: string
  rrkTopN: number | null
  rrkMs: number | null
  rrkDocArr: string[]
  rrkResult: RerankResp | null
  imgRoute?: string
  imgProvider?: string
  imgModel?: string
  imgPrompt: string
  imgSize: string
  imgRatio: string
  imgN: number
  imgMs: number | null
  ttsRoute?: string
  ttsProvider?: string
  ttsModel?: string
  ttsInput: string
  ttsVoice: string
  ttsFormat: string
  ttsSpeed: number
  ttsMs: number | null
  sttRoute?: string
  sttProvider?: string
  sttModel?: string
  sttLanguage: string
  sttPrompt: string
  sttMs: number | null
  sttResult: SttResp | null
  vidRoute?: string
  vidProvider?: string
  vidModel?: string
  vidPrompt: string
  vidSize: string
  vidSeconds: string
  vidTasks: VideoTask[]
}

const draftStr = (v: unknown, fallback = ''): string => (typeof v === 'string' ? v : fallback)
const draftOptStr = (v: unknown): string | undefined => (typeof v === 'string' && v ? v : undefined)
const draftNum = (v: unknown, fallback: number): number =>
  typeof v === 'number' && Number.isFinite(v) ? v : fallback
const draftOptNum = (v: unknown): number | null =>
  typeof v === 'number' && Number.isFinite(v) ? v : null
const draftList = (v: unknown): unknown[] => (Array.isArray(v) ? v : [])
const draftStrList = (v: unknown): string[] =>
  draftList(v).filter((s): s is string => typeof s === 'string')

function draftUsage(v: unknown): Usage | undefined {
  if (!isRecord(v)) return undefined
  const usage: Usage = {}
  const prompt = draftOptNum(v.prompt_tokens)
  const completion = draftOptNum(v.completion_tokens)
  const total = draftOptNum(v.total_tokens)
  if (prompt !== null) usage.prompt_tokens = prompt
  if (completion !== null) usage.completion_tokens = completion
  if (total !== null) usage.total_tokens = total
  return usage
}

// 草稿逐字段校验：草稿可能来自旧版本或被手工改动，任何损坏都退化为可渲染的最小值，
// 避免脏数据在渲染期抛错把整个页面打崩。
function draftToolCalls(v: unknown): ToolCall[] | undefined {
  const calls: ToolCall[] = []
  for (const c of draftList(v)) {
    if (!isRecord(c) || typeof c.id !== 'string' || !isRecord(c.function)) continue
    const name = c.function.name
    const args = c.function.arguments
    if (typeof name !== 'string' || typeof args !== 'string') continue
    calls.push({ id: c.id, type: 'function', function: { name, arguments: args } })
  }
  return calls.length ? calls : undefined
}

function draftMsgs(v: unknown): Msg[] {
  const msgs: Msg[] = []
  for (const m of draftList(v)) {
    if (!isRecord(m) || typeof m.content !== 'string') continue
    if (m.role === 'user') {
      msgs.push({ role: 'user', content: m.content })
    } else if (m.role === 'assistant') {
      const msg: Extract<Msg, { role: 'assistant' }> = { role: 'assistant', content: m.content }
      if (typeof m.reasoning === 'string') msg.reasoning = m.reasoning
      const calls = draftToolCalls(m.tool_calls)
      if (calls) msg.tool_calls = calls
      const usage = draftUsage(m.usage)
      if (usage) msg.usage = usage
      if (typeof m.latency_ms === 'number') msg.latency_ms = m.latency_ms
      if (m.aborted === true) msg.aborted = true
      if (typeof m.error === 'string' && m.error) msg.error = m.error
      msgs.push(msg)
    } else if (m.role === 'tool' && typeof m.tool_call_id === 'string') {
      const msg: Extract<Msg, { role: 'tool' }> = {
        role: 'tool',
        tool_call_id: m.tool_call_id,
        name: draftStr(m.name),
        content: m.content,
      }
      if (m.is_error === true) msg.is_error = true
      if (typeof m.latency_ms === 'number') msg.latency_ms = m.latency_ms
      msgs.push(msg)
    }
  }
  return msgs
}

function draftEmbeddingResult(v: unknown): EmbeddingResp | null {
  if (!isRecord(v)) return null
  const data = draftList(v.data).flatMap((item) => {
    if (!isRecord(item) || typeof item.index !== 'number') return []
    const embedding = draftList(item.embedding).filter((n): n is number => typeof n === 'number')
    return [{ index: item.index, embedding }]
  })
  const usage = draftUsage(v.usage)
  return {
    data,
    usage: usage ? { prompt_tokens: usage.prompt_tokens, total_tokens: usage.total_tokens } : undefined,
  }
}

function draftRerankResult(v: unknown): RerankResp | null {
  if (!isRecord(v)) return null
  const results = draftList(v.results).flatMap((r) =>
    isRecord(r) && typeof r.index === 'number'
      ? [{ index: r.index, relevance_score: draftNum(r.relevance_score, NaN) }]
      : [],
  )
  return { results }
}
function draftSttResult(v: unknown): SttResp | null {
  if (!isRecord(v)) return null
  const usage = isRecord(v.usage)
    ? {
        type: typeof v.usage.type === 'string' ? v.usage.type : undefined,
        seconds: typeof v.usage.seconds === 'number' ? v.usage.seconds : undefined,
      }
    : undefined
  return {
    text: typeof v.text === 'string' ? v.text : undefined,
    language: typeof v.language === 'string' ? v.language : undefined,
    duration: typeof v.duration === 'number' ? v.duration : undefined,
    usage,
  }
}

function draftVideoSeconds(v: unknown): string {
  if (typeof v === 'number' && Number.isFinite(v) && v > 0) return String(v)
  const s = typeof v === 'string' ? v.trim() : ''
  return s || '8'
}

function normalizeVideoStatus(raw: unknown): VideoTaskStatus {
  const s = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (s === 'queued' || s === 'pending') return 'queued'
  if (s === 'in_progress' || s === 'processing' || s === 'running') return 'in_progress'
  if (s === 'completed' || s === 'succeeded' || s === 'success' || s === 'done') return 'completed'
  if (s === 'failed' || s === 'error' || s === 'cancelled' || s === 'canceled') return 'failed'
  return 'unknown'
}

function videoTaskError(resp: VideoResp): string | undefined {
  const msg = resp.error?.message?.trim()
  if (msg) return msg
  const code = resp.error?.code?.trim()
  if (code) return code
  return undefined
}

function applyVideoResp(task: VideoTask, resp: VideoResp): VideoTask {
  const next: VideoTask = {
    ...task,
    status: normalizeVideoStatus(resp.status),
    updatedAt: Date.now(),
  }
  if (typeof resp.progress === 'number' && Number.isFinite(resp.progress)) {
    next.progress = Math.max(0, Math.min(100, resp.progress))
  }
  if (resp.size) next.size = String(resp.size)
  if (resp.seconds !== undefined && resp.seconds !== null && String(resp.seconds).trim()) {
    next.seconds = String(resp.seconds)
  }
  const err = videoTaskError(resp)
  if (err) next.error = err
  else if (next.status !== 'failed') next.error = undefined
  return next
}

function draftVideoTasks(v: unknown): VideoTask[] {
  const now = Date.now()
  return draftList(v).flatMap((item) => {
    if (!isRecord(item)) return []
    const videoId = typeof item.videoId === 'string' ? item.videoId.trim() : ''
    if (!videoId) return []
    const prompt = typeof item.prompt === 'string' ? item.prompt : ''
    const target = typeof item.target === 'string' ? item.target : ''
    const localId = typeof item.localId === 'string' && item.localId ? item.localId : `vid-${videoId}`
    return [{
      localId,
      videoId,
      target,
      prompt,
      size: typeof item.size === 'string' && item.size ? item.size : '1280x720',
      seconds: draftVideoSeconds(item.seconds),
      status: normalizeVideoStatus(item.status),
      progress: typeof item.progress === 'number' && Number.isFinite(item.progress) ? item.progress : undefined,
      error: typeof item.error === 'string' && item.error ? item.error : undefined,
      createdAt: draftNum(item.createdAt, now),
      updatedAt: draftNum(item.updatedAt, now),
      submitMs: draftOptNum(item.submitMs),
    }]
  }).slice(0, VIDEO_TASK_CAP)
}

function videoStatusTag(status: VideoTaskStatus) {
  if (status === 'completed') return <StatusTag tone="ok">已完成</StatusTag>
  if (status === 'failed') return <StatusTag tone="error">失败</StatusTag>
  if (status === 'in_progress') return <StatusTag tone="processing">生成中</StatusTag>
  if (status === 'queued') return <StatusTag tone="warn">排队中</StatusTag>
  return <StatusTag tone="mute">未知</StatusTag>
}

function videoProgressPercent(task: VideoTask): number {
  if (task.status === 'completed') return 100
  if (typeof task.progress === 'number' && Number.isFinite(task.progress)) {
    return Math.max(0, Math.min(100, task.progress))
  }
  if (task.status === 'in_progress') return 55
  if (task.status === 'queued') return 12
  return 0
}

function formatVideoElapsed(ms: number): string {
  const sec = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return m > 0 ? `${m}m ${s}s` : `${s}s`
}

function videoExt(mime: string): string {
  const base = mime.split(';')[0].trim().toLowerCase()
  if (base.includes('webm')) return 'webm'
  if (base.includes('quicktime') || base.includes('mov')) return 'mov'
  if (base.includes('mpeg')) return 'mpg'
  return 'mp4'
}


function loadDraft(): Draft {
  let raw: Record<string, unknown> = {}
  try {
    const stored = localStorage.getItem(DRAFT_KEY)
    const parsed: unknown = stored === null ? null : JSON.parse(stored)
    if (isRecord(parsed)) raw = parsed
  } catch {
    /* 草稿缺失或损坏：按空草稿处理 */
  }
  const tab = draftStr(raw.tab, 'chat')
  return {
    tab: DRAFT_TABS.includes(tab) ? tab : 'chat',
    chatRoute: draftOptStr(raw.chatRoute),
    chatProvider: draftOptStr(raw.chatProvider),
    chatModel: draftOptStr(raw.chatModel),
    vkId: draftOptNum(raw.vkId) ?? undefined,
    mcpRoutes: draftStrList(raw.mcpRoutes),
    systemPrompt: draftStr(raw.systemPrompt),
    temperature: draftOptNum(raw.temperature),
    maxRounds: draftNum(raw.maxRounds, 5),
    msgs: draftMsgs(raw.msgs),
    input: draftStr(raw.input),
    embRoute: draftOptStr(raw.embRoute),
    embProvider: draftOptStr(raw.embProvider),
    embModel: draftOptStr(raw.embModel),
    embText: draftStr(raw.embText),
    embMs: draftOptNum(raw.embMs),
    embResult: draftEmbeddingResult(raw.embResult),
    rrkRoute: draftOptStr(raw.rrkRoute),
    rrkProvider: draftOptStr(raw.rrkProvider),
    rrkModel: draftOptStr(raw.rrkModel),
    rrkQuery: draftStr(raw.rrkQuery),
    rrkDocs: draftStr(raw.rrkDocs),
    rrkTopN: draftOptNum(raw.rrkTopN),
    rrkMs: draftOptNum(raw.rrkMs),
    rrkDocArr: draftStrList(raw.rrkDocArr),
    rrkResult: draftRerankResult(raw.rrkResult),
    imgRoute: draftOptStr(raw.imgRoute),
    imgProvider: draftOptStr(raw.imgProvider),
    imgModel: draftOptStr(raw.imgModel),
    imgPrompt: draftStr(raw.imgPrompt),
    imgSize: draftStr(raw.imgSize, '1K'),
    imgRatio: draftStr(raw.imgRatio, '1:1'),
    imgN: draftNum(raw.imgN, 1),
    imgMs: draftOptNum(raw.imgMs),
    ttsRoute: draftOptStr(raw.ttsRoute),
    ttsProvider: draftOptStr(raw.ttsProvider),
    ttsModel: draftOptStr(raw.ttsModel),
    ttsInput: draftStr(raw.ttsInput, '你好，这是一段语音合成测试。'),
    ttsVoice: draftStr(raw.ttsVoice, 'alloy'),
    ttsFormat: draftStr(raw.ttsFormat, 'mp3'),
    ttsSpeed: draftNum(raw.ttsSpeed, 1),
    ttsMs: draftOptNum(raw.ttsMs),
    sttRoute: draftOptStr(raw.sttRoute),
    sttProvider: draftOptStr(raw.sttProvider),
    sttModel: draftOptStr(raw.sttModel),
    sttLanguage: draftStr(raw.sttLanguage),
    sttPrompt: draftStr(raw.sttPrompt),
    sttMs: draftOptNum(raw.sttMs),
    sttResult: draftSttResult(raw.sttResult),
    vidRoute: draftOptStr(raw.vidRoute),
    vidProvider: draftOptStr(raw.vidProvider),
    vidModel: draftOptStr(raw.vidModel),
    vidPrompt: draftStr(raw.vidPrompt),
    vidSize: draftStr(raw.vidSize, '1280x720'),
    vidSeconds: draftVideoSeconds(raw.vidSeconds),
    vidTasks: draftVideoTasks(raw.vidTasks),
  }
}

// 写入节流：流式输出期间 msgs 每 50ms 变一次，避免每个 chunk 都序列化整份草稿。
let draftTimer: number | null = null
let draftPending: Draft | null = null
let draftSession = 0
let draftWarned = false

// 页面挂载时领取会话号；重新挂载后换号，让仍在后台跑的流停止写草稿，避免覆盖新数据。

function queueDraftSave(draft: Draft, session: number): void {
  if (session !== draftSession) return
  draftPending = draft
  if (draftTimer !== null) return
  draftTimer = window.setTimeout(() => {
    draftTimer = null
    flushDraftSave()
  }, 400)
}

// 立即落盘（组件卸载等关键点调用，避免节流窗口内的改动丢失）。
function flushDraftSave(): void {
  if (draftTimer !== null) {
    window.clearTimeout(draftTimer)
    draftTimer = null
  }
  const draft = draftPending
  draftPending = null
  if (!draft) return
  try {
    localStorage.setItem(DRAFT_KEY, JSON.stringify(draft))
    return
  } catch {
    /* 配额超限或存储不可用：下面退化为精简草稿再试 */
  }
  try {
    localStorage.setItem(
      DRAFT_KEY,
      JSON.stringify({
        ...draft,
        embResult: null,
        embMs: null,
        rrkResult: null,
        rrkMs: null,
        rrkDocArr: [],
        imgMs: null,
      }),
    )
    if (!draftWarned) {
      draftWarned = true
      message.warning('本地草稿超出浏览器存储配额，已省略测试结果')
    }
  } catch {
    if (!draftWarned) {
      draftWarned = true
      message.warning('本地草稿过大或浏览器存储不可用，本次未能保存')
    }
  }
}


function errText(e: unknown): string {
  if (e instanceof Error && e.message) return e.message
  return String(e)
}

function isAbortError(e: unknown): boolean {
  return e instanceof DOMException && e.name === 'AbortError'
}

function asMcpTools(v: unknown): McpToolWire[] {
  if (!Array.isArray(v)) return []
  return v.filter(
    (t): t is McpToolWire =>
      isRecord(t) && 'name' in t && typeof t.name === 'string',
  )
}

function newStreamAcc(): StreamAcc {
  return { reasoning: '', content: '', calls: new Map(), finish: '' }
}

// 应用一个 SSE 事件（OpenAI chunk 格式）：delta.reasoning_content / delta.content 追加、delta.tool_calls 按 index 拼装。
// reasoning_content 为 GLM/DeepSeek/Claude 等推理模型的非官方扩展字段，思考过程与正文分开渲染。
function applyStreamEvent(evt: unknown, acc: StreamAcc): void {
  if (!isRecord(evt) || !Array.isArray(evt.choices)) return
  const choice = evt.choices[0]
  if (!isRecord(choice)) return
  const delta = isRecord(choice.delta) ? choice.delta : {}
  if (typeof delta.reasoning_content === 'string') acc.reasoning += delta.reasoning_content
  if (typeof delta.content === 'string') acc.content += delta.content
  if (Array.isArray(delta.tool_calls)) {
    for (const tc of delta.tool_calls) {
      if (!isRecord(tc) || typeof tc.index !== 'number') continue
      const cur = acc.calls.get(tc.index) ?? { args: '' }
      if (typeof tc.id === 'string') cur.id = tc.id
      if (isRecord(tc.function)) {
        if (typeof tc.function.name === 'string') cur.name = (cur.name ?? '') + tc.function.name
        if (typeof tc.function.arguments === 'string') cur.args += tc.function.arguments
      }
      acc.calls.set(tc.index, cur)
    }
  }
  if (typeof choice.finish_reason === 'string' && choice.finish_reason) acc.finish = choice.finish_reason
  if (isRecord(evt.usage)) {
    acc.usage = {
      prompt_tokens: typeof evt.usage.prompt_tokens === 'number' ? evt.usage.prompt_tokens : undefined,
      completion_tokens: typeof evt.usage.completion_tokens === 'number' ? evt.usage.completion_tokens : undefined,
      total_tokens: typeof evt.usage.total_tokens === 'number' ? evt.usage.total_tokens : undefined,
    }
  }
}

// 拼装完成的工具调用；缺少 id/name 的分片（上游异常）丢弃
function assembleToolCalls(acc: StreamAcc): ToolCall[] {
  return [...acc.calls.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([, c]) =>
      c.id && c.name
        ? { id: c.id, type: 'function' as const, function: { name: c.name, arguments: c.args } }
        : null,
    )
    .filter((t): t is ToolCall => t !== null)
}

// 读取 SSE 流，逐事件回调；data: [DONE] 或流结束返回。\n 与 \r\n 换行均兼容。
async function readSSE(body: ReadableStream<Uint8Array>, onEvent: (evt: unknown) => void): Promise<void> {
  const reader = body.getReader()
  const dec = new TextDecoder()
  let buf = ''
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buf += dec.decode(value, { stream: true })
      for (;;) {
        const m = /\r?\n\r?\n/.exec(buf)
        if (!m) break
        const block = buf.slice(0, m.index)
        buf = buf.slice(m.index + m[0].length)
        const data = block
          .split('\n')
          .filter((l) => l.startsWith('data:'))
          .map((l) => l.slice(5).trimStart())
          .join('\n')
        if (!data) continue // 注释/心跳行
        if (data === '[DONE]') return
        try {
          onEvent(JSON.parse(data))
        } catch {
          // 非 JSON 事件跳过
        }
      }
    }
  } finally {
    reader.releaseLock()
  }
}

function contentToText(content: unknown): string {
  if (Array.isArray(content)) {
    const parts = content
      .map((p) => (isRecord(p) && p.type === 'text' && typeof p.text === 'string' ? p.text : null))
      .filter((t): t is string => t !== null)
    if (parts.length > 0) return parts.join('\n')
  }
  if (content === undefined || content === null) return ''
  try {
    return JSON.stringify(content, null, 2)
  } catch {
    return String(content)
  }
}

function prettyJson(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
}

function toApiMessages(msgs: Msg[]): OpenAIMessage[] {
  return msgs.flatMap((m): OpenAIMessage[] => {
    if (m.role === 'user') return [{ role: 'user' as const, content: m.content }]
    if (m.role === 'tool') return [{ role: 'tool' as const, tool_call_id: m.tool_call_id, content: m.content }]
    // 纯错误气泡不回传给模型，避免下一轮把网关诊断当对话内容。
    if (m.error && !m.content && !m.tool_calls?.length) return []
    return m.tool_calls?.length
      ? [{ role: 'assistant' as const, content: m.content || '', tool_calls: m.tool_calls }]
      : [{ role: 'assistant' as const, content: m.content || '' }]
  })
}

function httpErrorMessage(body: unknown, res: Response): string {
  if (isRecord(body) && isRecord(body.error)) {
    const msg = typeof body.error.message === 'string' ? body.error.message.trim() : ''
    const code = typeof body.error.code === 'string' ? body.error.code.trim() : ''
    if (code && msg) return `${code}: ${msg}`
    if (msg) return msg
    if (code) return code
  }
  return `${res.status} ${res.statusText}`.trim()
}


async function fetchLogError(requestId: string): Promise<{ code: string; body: string } | null> {
  if (!requestId) return null
  try {
    const token = getToken()
    const res = await fetch(`/api/logs/${encodeURIComponent(requestId)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (!res.ok) return null
    const d: unknown = await res.json()
    if (!isRecord(d) || !isRecord(d.log)) return null
    return {
      code: typeof d.log.error_code === 'string' ? d.log.error_code.trim() : '',
      body: typeof d.log.error_body === 'string' ? d.log.error_body.trim() : '',
    }
  } catch {
    return null
  }
}

async function resolveChatError(res: Response, fallback: string): Promise<string> {
  const requestId = (res.headers.get('X-Request-Id') ?? '').trim()
  const log = await fetchLogError(requestId)
  // 上游 error_body 比 HTTP 摘要更完整；没有正文时保留响应体，避免只剩 error_code。
  if (log?.body) return log.code ? `${log.code}\n${log.body}` : log.body
  if (fallback) return fallback
  return log?.code ?? ''
}

function attachAssistantError(convo: Msg[], err: string): void {
  const last = convo[convo.length - 1]
  if (last?.role === 'assistant') {
    last.error = err
    return
  }
  convo.push({ role: 'assistant', content: '', error: err })
}

// 提取上游 JSON-RPC/OpenAI 错误消息；无结构化消息时回退到状态码。
async function throwHttpError(res: Response): Promise<never> {
  const body: unknown = await res.json().catch(() => null)
  const msg =
    isRecord(body) && isRecord(body.error) && typeof body.error.message === 'string'
      ? body.error.message
      : `${res.status} ${res.statusText}`
  throw new Error(msg)
}

function ttsMime(format: string, header?: string | null): string {
  const raw = (header ?? '').trim()
  const ct = raw.split(';')[0].trim().toLowerCase()
  if (ct.startsWith('audio/') || ct === 'application/octet-stream') return raw || ct
  switch (format) {
    case 'opus': return 'audio/ogg'
    case 'aac': return 'audio/aac'
    case 'flac': return 'audio/flac'
    case 'wav': return 'audio/wav'
    case 'pcm': return 'audio/pcm'
    default: return 'audio/mpeg'
  }
}

function ttsExt(format: string, mime: string): string {
  const base = mime.split(';')[0].trim().toLowerCase()
  if (base.includes('wav')) return 'wav'
  if (base.includes('ogg') || base.includes('opus')) return 'ogg'
  if (base.includes('aac')) return 'aac'
  if (base.includes('flac')) return 'flac'
  if (base.includes('mpeg') || base.includes('mp3')) return 'mp3'
  if (base.includes('l16') || base.includes('pcm') || base.includes('raw')) return 'wav'
  if (format && format !== 'pcm') return format
  return 'mp3'
}

function parseL16Params(mime: string): { rate: number; channels: number } {
  let rate = 24000
  let channels = 1
  for (const part of mime.split(';')) {
    const [k, v] = part.split('=').map((s) => s.trim().toLowerCase())
    const n = Number(v)
    if (k === 'rate' && n > 0) rate = n
    if ((k === 'channels' || k === 'channel') && n > 0) channels = n
  }
  return { rate, channels }
}

function pcmToWav(pcm: ArrayBuffer, rate: number, channels: number): Blob {
  const dataSize = pcm.byteLength
  const buf = new ArrayBuffer(44 + dataSize)
  const view = new DataView(buf)
  const bytes = new Uint8Array(buf)
  const ascii = (off: number, s: string) => {
    for (let i = 0; i < s.length; i++) view.setUint8(off + i, s.charCodeAt(i))
  }
  ascii(0, 'RIFF')
  view.setUint32(4, 36 + dataSize, true)
  ascii(8, 'WAVE')
  ascii(12, 'fmt ')
  view.setUint32(16, 16, true)
  view.setUint16(20, 1, true)
  view.setUint16(22, channels, true)
  view.setUint32(24, rate, true)
  view.setUint32(28, rate * channels * 2, true)
  view.setUint16(32, channels * 2, true)
  view.setUint16(34, 16, true)
  ascii(36, 'data')
  view.setUint32(40, dataSize, true)
  bytes.set(new Uint8Array(pcm), 44)
  return new Blob([buf], { type: 'audio/wav' })
}

async function playableAudio(blob: Blob, mime: string): Promise<{ blob: Blob; mime: string; durationSec?: number }> {
  const base = mime.split(';')[0].trim().toLowerCase()
  if (base === 'audio/l16' || base === 'audio/pcm' || base === 'audio/raw' || base === 'audio/x-raw') {
    const { rate, channels } = parseL16Params(mime)
    const pcm = await blob.arrayBuffer()
    const durationSec = rate > 0 && channels > 0 ? pcm.byteLength / (rate * channels * 2) : undefined
    return { blob: pcmToWav(pcm, rate, channels), mime: 'audio/wav', durationSec }
  }
  return { blob: blob.type ? blob : new Blob([blob], { type: base || 'audio/mpeg' }), mime: mime || blob.type }
}

function concatBytes(chunks: Uint8Array[]): ArrayBuffer {
  let n = 0
  for (const c of chunks) n += c.length
  const out = new Uint8Array(n)
  let off = 0
  for (const c of chunks) {
    out.set(c, off)
    off += c.length
  }
  return out.buffer as ArrayBuffer
}

function b64ToBytes(s: string): Uint8Array | null {
  try {
    const bin = atob(s)
    const out = new Uint8Array(bin.length)
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
    return out
  } catch {
    return null
  }
}

// TTS SSE（stream_format=sse）：拼接 speech.audio.delta 的 base64 音频块。
async function collectTTSAudio(res: Response, format: string): Promise<{ blob: Blob; mime: string; durationSec?: number }> {
  const ct = res.headers.get('Content-Type') ?? ''
  if (ct.includes('text/event-stream')) {
    if (!res.body) throw new Error('empty stream')
    const chunks: Uint8Array[] = []
    await readSSE(res.body, (evt) => {
      if (!isRecord(evt)) return
      const typ = typeof evt.type === 'string' ? evt.type : ''
      const audio = typeof evt.audio === 'string' ? evt.audio : ''
      if ((typ === 'speech.audio.delta' || typ === 'audio.delta' || (!typ && audio)) && audio) {
        const bytes = b64ToBytes(audio)
        if (bytes) chunks.push(bytes)
      }
    })
    if (!chunks.length) throw new Error('流式响应未返回音频数据')
    const mime = ttsMime(format)
    return playableAudio(new Blob([concatBytes(chunks)], { type: mime }), mime)
  }
  const mime = ttsMime(format, ct)
  const blob = await res.blob()
  return playableAudio(blob, mime || blob.type)
}


// 路由选择器：按家族过滤后的路由列表；familyLabel 用于占位与空态文案。
function RouteSelect({ routes, value, onChange, familyLabel, allowClear }: {
  routes: Route[]
  value?: string
  onChange: (v?: string) => void
  familyLabel: string
  allowClear?: boolean
}) {
  return (
    <Select
      showSearch
      allowClear={allowClear}
      style={{ width: '100%', marginTop: 4 }}
      placeholder={`选择${familyLabel}路由`}
      value={value}
      onChange={onChange}
      options={routes.map((r) => ({ value: r.name, label: r.name }))}
      notFoundContent={
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          暂无{familyLabel}路由，<Link to="/routes">去创建</Link>
        </Typography.Text>
      }
    />
  )
}

const FAMILY_EMPTY: Record<string, string> = {
  chat: '暂无对话模型',
  embedding: '暂无向量模型',
  rerank: '暂无重排模型',
  image: '暂无生图模型',
  tts: '暂无语音合成模型',
  stt: '暂无语音识别模型',
  video: '暂无视频生成模型',
}

// 提供商 → 模型两级 Cascader；family 过滤模型类型，与路由选择互斥。
function ProviderModelCascader({
  providers,
  models,
  family,
  value,
  onChange,
}: {
  providers: ProviderInfo[]
  models: ModelInfo[]
  family: string
  value?: [string, string]
  onChange: (v?: [string, string]) => void
}) {
  const typed = models.filter((m) => (m.type || 'chat') === family)
  const modelsByProvider: Record<number, ModelInfo[]> = {}
  for (const m of typed) {
    const list = modelsByProvider[m.provider_id] ?? []
    list.push(m)
    modelsByProvider[m.provider_id] = list
  }
  const options = providers
    .filter((p) => (modelsByProvider[p.id] ?? []).length > 0)
    .map((p) => ({
      value: p.name,
      label: p.name,
      children: (modelsByProvider[p.id] ?? []).map((m) => ({ value: m.name, label: m.name })),
    }))

  return (
    <Cascader
      allowClear
      showSearch
      expandTrigger="hover"
      style={{ width: '100%', marginTop: 4 }}
      placeholder="选择提供商 / 模型"
      options={options}
      value={value}
      displayRender={(labels) => labels.join(' / ')}
      onChange={(path) => {
        if (!path || path.length < 2) {
          onChange(undefined)
          return
        }
        onChange([String(path[0]), String(path[1])])
      }}
      notFoundContent={
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {FAMILY_EMPTY[family] ?? '暂无模型'}，<Link to="/config">去配置</Link>
        </Typography.Text>
      }
    />
  )
}

// 虚拟密钥选择器：各测试 Tab 共用同一选中值。
function VkSelect({ vks, value, onChange }: {
  vks: VirtualKey[]
  value?: number
  onChange: (v?: number) => void
}) {
  return (
    <Select
      showSearch
      style={{ width: '100%', marginTop: 4 }}
      placeholder="选择虚拟密钥"
      value={value}
      onChange={onChange}
      options={vks.map((k) => ({ value: k.id, label: `${k.name}（${k.key_value}）` }))}
      notFoundContent={
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          暂无可用虚拟密钥，<Link to="/keys">去创建</Link>
        </Typography.Text>
      }
    />
  )
}

export default function PlaygroundPage() {
  // 首屏水合本地草稿；之后以各 state 为准，草稿在每次渲染后节流回写
  const [saved] = useState(loadDraft)
  const [baseLoaded, setBaseLoaded] = useState(false)
  const [routes, setRoutes] = useState<Route[]>([])
  const [providers, setProviders] = useState<ProviderInfo[]>([])
  const [vks, setVks] = useState<VirtualKey[]>([])
  const [models, setModels] = useState<ModelInfo[]>([])
  const [chatRoute, setChatRoute] = useState<string | undefined>(saved.chatRoute)
  const [chatProvider, setChatProvider] = useState<string | undefined>(saved.chatProvider)
  const [chatModel, setChatModel] = useState<string | undefined>(saved.chatModel)
  const [vkId, setVkId] = useState<number | undefined>(saved.vkId)
  const [vkKey, setVkKey] = useState('')
  const [mcpRoutes, setMcpRoutes] = useState<string[]>(saved.mcpRoutes)
  const [tools, setTools] = useState<McpToolInfo[]>([])
  const [toolsLoading, setToolsLoading] = useState(false)

  const [tab, setTab] = useState(saved.tab)

  // Embedding 测试
  const [embRoute, setEmbRoute] = useState<string | undefined>(saved.embRoute)
  const [embProvider, setEmbProvider] = useState<string | undefined>(saved.embProvider)
  const [embModel, setEmbModel] = useState<string | undefined>(saved.embModel)
  const [embText, setEmbText] = useState(saved.embText)
  const [embBusy, setEmbBusy] = useState(false)
  const [embMs, setEmbMs] = useState<number | null>(saved.embMs)
  const [embResult, setEmbResult] = useState<EmbeddingResp | null>(saved.embResult)

  // Rerank 测试
  const [rrkRoute, setRrkRoute] = useState<string | undefined>(saved.rrkRoute)
  const [rrkProvider, setRrkProvider] = useState<string | undefined>(saved.rrkProvider)
  const [rrkModel, setRrkModel] = useState<string | undefined>(saved.rrkModel)
  const [rrkQuery, setRrkQuery] = useState(saved.rrkQuery)
  const [rrkDocs, setRrkDocs] = useState(saved.rrkDocs)
  const [rrkTopN, setRrkTopN] = useState<number | null>(saved.rrkTopN)
  const [rrkBusy, setRrkBusy] = useState(false)
  const [rrkMs, setRrkMs] = useState<number | null>(saved.rrkMs)
  const [rrkDocArr, setRrkDocArr] = useState<string[]>(saved.rrkDocArr)
  const [rrkResult, setRrkResult] = useState<RerankResp | null>(saved.rrkResult)

  // 生图测试
  const [imgRoute, setImgRoute] = useState<string | undefined>(saved.imgRoute)
  const [imgProvider, setImgProvider] = useState<string | undefined>(saved.imgProvider)
  const [imgModel, setImgModel] = useState<string | undefined>(saved.imgModel)
  const [imgPrompt, setImgPrompt] = useState(saved.imgPrompt)
  const [imgSize, setImgSize] = useState(saved.imgSize)
  const [imgRatio, setImgRatio] = useState(saved.imgRatio)
  const [imgImages, setImgImages] = useState<string[]>([])
  const [imgN, setImgN] = useState(saved.imgN)
  const [imgBusy, setImgBusy] = useState(false)
  const [imgMs, setImgMs] = useState<number | null>(saved.imgMs)
  const [imgResult, setImgResult] = useState<ImageResp | null>(null)

  // TTS 测试（音频 blob 不落草稿）
  const [ttsRoute, setTtsRoute] = useState<string | undefined>(saved.ttsRoute)
  const [ttsProvider, setTtsProvider] = useState<string | undefined>(saved.ttsProvider)
  const [ttsModel, setTtsModel] = useState<string | undefined>(saved.ttsModel)
  const [ttsInput, setTtsInput] = useState(saved.ttsInput)
  const [ttsVoice, setTtsVoice] = useState(saved.ttsVoice)
  const [ttsFormat, setTtsFormat] = useState(saved.ttsFormat)
  const [ttsSpeed, setTtsSpeed] = useState(saved.ttsSpeed)
  const [ttsBusy, setTtsBusy] = useState(false)
  const [ttsMs, setTtsMs] = useState<number | null>(saved.ttsMs)
  const [ttsAudioSec, setTtsAudioSec] = useState<number | null>(null)
  const [ttsAudioUrl, setTtsAudioUrl] = useState<string | null>(null)
  const [ttsAudioType, setTtsAudioType] = useState('audio/mpeg')
  const ttsUrlRef = useRef<string | null>(null)

  // STT 测试（上传文件不落草稿）
  const [sttRoute, setSttRoute] = useState<string | undefined>(saved.sttRoute)
  const [sttProvider, setSttProvider] = useState<string | undefined>(saved.sttProvider)
  const [sttModel, setSttModel] = useState<string | undefined>(saved.sttModel)
  const [sttLanguage, setSttLanguage] = useState(saved.sttLanguage)
  const [sttPrompt, setSttPrompt] = useState(saved.sttPrompt)
  const [sttFile, setSttFile] = useState<File | null>(null)
  const [sttBusy, setSttBusy] = useState(false)
  const [sttMs, setSttMs] = useState<number | null>(saved.sttMs)
  const [sttResult, setSttResult] = useState<SttResp | null>(saved.sttResult)
  const [sttRecording, setSttRecording] = useState(false)
  const sttRecorderRef = useRef<MediaRecorder | null>(null)
  const sttChunksRef = useRef<Blob[]>([])

  // 视频生成测试：任务列表落草稿，刷新后继续轮询未完成任务
  const [vidRoute, setVidRoute] = useState<string | undefined>(saved.vidRoute)
  const [vidProvider, setVidProvider] = useState<string | undefined>(saved.vidProvider)
  const [vidModel, setVidModel] = useState<string | undefined>(saved.vidModel)
  const [vidPrompt, setVidPrompt] = useState(saved.vidPrompt)
  const [vidSize, setVidSize] = useState(saved.vidSize)
  const [vidSeconds, setVidSeconds] = useState(saved.vidSeconds)
  const [vidBusy, setVidBusy] = useState(false)
  const [vidTasks, setVidTasks] = useState<VideoTask[]>(saved.vidTasks)
  const [vidPolling, setVidPolling] = useState<Record<string, true>>({})
  const [vidPreviews, setVidPreviews] = useState<Record<string, { url: string; mime: string }>>({})
  const [vidLoadingContent, setVidLoadingContent] = useState<Record<string, true>>({})
  const vidTasksRef = useRef(vidTasks)
  const [vidNow, setVidNow] = useState(() => Date.now())
  const vidPreviewsRef = useRef(vidPreviews)
  const vidPollTimers = useRef<Record<string, number>>({})
  const vkKeyRef = useRef(vkKey)


  const [systemPrompt, setSystemPrompt] = useState(saved.systemPrompt)
  const [temperature, setTemperature] = useState<number | null>(saved.temperature)
  const [maxRounds, setMaxRounds] = useState(saved.maxRounds)

  const [msgs, setMsgs] = useState<Msg[]>(saved.msgs)
  // 每条 assistant 消息的思考面板展开状态；流式中的最后一条强制展开，完成后回落到用户选择
  const [reasoningKeys, setReasoningKeys] = useState<Record<number, string[]>>({})
  const [input, setInput] = useState(saved.input)
  const [sending, setSending] = useState(false)
  const abortRef = useRef<AbortController | null>(null)
  const listRef = useRef<HTMLDivElement>(null)

  // ---------- 本地草稿回写 ----------
  const draft: Draft = {
    tab,
    chatRoute,
    chatProvider,
    chatModel,
    vkId,
    mcpRoutes,
    systemPrompt,
    temperature,
    maxRounds,
    msgs,
    input,
    embRoute,
    embProvider,
    embModel,
    embText,
    embMs,
    embResult,
    rrkRoute,
    rrkProvider,
    rrkModel,
    rrkQuery,
    rrkDocs,
    rrkTopN,
    rrkMs,
    rrkDocArr,
    rrkResult,
    imgRoute,
    imgProvider,
    imgModel,
    imgPrompt,
    imgSize,
    imgRatio,
    imgN,
    imgMs,
    ttsRoute,
    ttsProvider,
    ttsModel,
    ttsInput,
    ttsVoice,
    ttsFormat,
    ttsSpeed,
    ttsMs,
    sttRoute,
    sttProvider,
    sttModel,
    sttLanguage,
    sttPrompt,
    sttMs,
    sttResult,
    vidRoute,
    vidProvider,
    vidModel,
    vidPrompt,
    vidSize,
    vidSeconds,
    vidTasks,
  }
  const draftRef = useRef(draft)
  const sessionRef = useRef(0)
  // 认领会话号，并在卸载（切菜单/关页）时立即落盘
  useEffect(() => {
    sessionRef.current = ++draftSession
    return () => flushDraftSave()
  }, [])
  // 每次渲染后排队回写；节流合并，流式期间的高频 setMsgs 不会频繁序列化
  useEffect(() => {
    draftRef.current = draft
    queueDraftSave(draft, sessionRef.current)
  })

  // MCP 路由 → 会话 ID（initialize 响应头 MCP-Session-Id）；动态增删故用 Map
  const mcpSessions = useRef<Map<string, string>>(new Map())

  const mcpRouteOptions = useMemo(() => routes.filter((r) => r.endpoint === 'mcp'), [routes])
  const directName = (provider?: string, model?: string) =>
    provider && model ? `${provider}/${model}` : undefined
  const chatDirectPath: [string, string] | undefined =
    chatProvider && chatModel ? [chatProvider, chatModel] : undefined
  const chatTarget = directName(chatProvider, chatModel) ?? chatRoute
  const embDirectPath: [string, string] | undefined =
    embProvider && embModel ? [embProvider, embModel] : undefined
  const embTarget = directName(embProvider, embModel) ?? embRoute
  const rrkDirectPath: [string, string] | undefined =
    rrkProvider && rrkModel ? [rrkProvider, rrkModel] : undefined
  const rrkTarget = directName(rrkProvider, rrkModel) ?? rrkRoute
  const imgDirectPath: [string, string] | undefined =
    imgProvider && imgModel ? [imgProvider, imgModel] : undefined
  const imgTarget = directName(imgProvider, imgModel) ?? imgRoute
  const ttsDirectPath: [string, string] | undefined =
    ttsProvider && ttsModel ? [ttsProvider, ttsModel] : undefined
  const ttsTarget = directName(ttsProvider, ttsModel) ?? ttsRoute
  const sttDirectPath: [string, string] | undefined =
    sttProvider && sttModel ? [sttProvider, sttModel] : undefined
  const sttTarget = directName(sttProvider, sttModel) ?? sttRoute
  const vidDirectPath: [string, string] | undefined =
    vidProvider && vidModel ? [vidProvider, vidModel] : undefined
  const vidTarget = directName(vidProvider, vidModel) ?? vidRoute
  const activeVks = useMemo(() => vks.filter((k) => k.status === 'active'), [vks])

  // 路由 → 模型类型集合：按家族过滤路由（targets × models 联查；无 type 视为 chat）
  const modelsById = useMemo(() => new Map(models.map((m) => [m.id, m])), [models])
  const routeFamilies = useMemo(() => {
    const map: Record<string, Set<string>> = {}
    for (const r of routes) {
      const set = new Set<string>()
      for (const t of r.targets ?? []) {
        set.add(modelsById.get(t.model_id)?.type || 'chat')
      }
      map[r.name] = set
    }
    return map
  }, [routes, modelsById])
  const routesFor = (family: string) =>
    routes.filter((r) => r.endpoint !== 'mcp' && (r.endpoint === family || routeFamilies[r.name]?.has(family)))

  const toolMap = useMemo(() => {
    const m: Record<string, McpToolInfo> = {}
    for (const t of tools) m[t.key] = t
    return m
  }, [tools])

  const openAITools = useMemo<OpenAITool[]>(
    () =>
      tools.map((t) => ({
        type: 'function',
        function: { name: t.key, description: t.description, parameters: t.schema },
      })),
    [tools],
  )
  useEffect(() => {
    Promise.all([
      api<Route[]>('GET', '/api/routes'),
      api<VirtualKey[]>('GET', '/api/virtual-keys'),
      api<ModelInfo[]>('GET', '/api/models'),
      api<ProviderInfo[]>('GET', '/api/providers'),
    ])
      .then(([rs, ks, ms, ps]) => {
        setRoutes(rs)
        setVks(ks)
        setModels(ms)
        setProviders(ps)
        const routeNames = new Set(rs.map((r) => r.name))
        const validRoute = (cur?: string) => (cur && routeNames.has(cur) ? cur : undefined)
        const providerNameById: Record<number, string> = {}
        for (const p of ps) providerNameById[p.id] = p.name
        const restoreExclusive = (
          family: string,
          provider: string | undefined,
          model: string | undefined,
          route: string | undefined,
          setProvider: (v: string | undefined) => void,
          setModel: (v: string | undefined) => void,
          setRoute: (v: string | undefined) => void,
        ) => {
          const typed = ms.filter((m) => (m.type || 'chat') === family)
          const ok = !!provider && !!model && typed.some(
            (m) => providerNameById[m.provider_id] === provider && m.name === model,
          )
          if (ok) {
            setProvider(provider)
            setModel(model)
            setRoute(undefined)
            return
          }
          setProvider(undefined)
          setModel(undefined)
          setRoute(validRoute(route))
        }
        restoreExclusive('chat', saved.chatProvider, saved.chatModel, saved.chatRoute, setChatProvider, setChatModel, setChatRoute)
        restoreExclusive('embedding', saved.embProvider, saved.embModel, saved.embRoute, setEmbProvider, setEmbModel, setEmbRoute)
        restoreExclusive('rerank', saved.rrkProvider, saved.rrkModel, saved.rrkRoute, setRrkProvider, setRrkModel, setRrkRoute)
        restoreExclusive('image', saved.imgProvider, saved.imgModel, saved.imgRoute, setImgProvider, setImgModel, setImgRoute)
        restoreExclusive('tts', saved.ttsProvider, saved.ttsModel, saved.ttsRoute, setTtsProvider, setTtsModel, setTtsRoute)
        restoreExclusive('stt', saved.sttProvider, saved.sttModel, saved.sttRoute, setSttProvider, setSttModel, setSttRoute)
        restoreExclusive('video', saved.vidProvider, saved.vidModel, saved.vidRoute, setVidProvider, setVidModel, setVidRoute)
        setMcpRoutes((cur) => cur.filter((name) => routeNames.has(name)))
        setVkId((cur) => (cur !== undefined && ks.some((k) => k.id === cur) ? cur : undefined))
        setBaseLoaded(true)
      })
      .catch((e: unknown) => message.error(errText(e)))
  }, [])

  // 切换虚拟 key 时按需 reveal 明文（仅驻留内存，不落 localStorage）
  // 首屏是草稿水合出的 key：等基础数据到位并校验通过后才发请求
  useEffect(() => {
    setVkKey('')
    if (!baseLoaded || !vkId) return
    api<{ key_value: string }>('GET', `/api/virtual-keys/${vkId}/reveal-key`)
      .then((d) => setVkKey(d.key_value))
      .catch((e: unknown) => message.error(errText(e)))
  }, [baseLoaded, vkId])

  useEffect(() => {
    listRef.current?.scrollTo({ top: listRef.current.scrollHeight })
  }, [msgs])

  // MCP JSON-RPC 调用。无会话时由调用方先 initialize（响应头带回 MCP-Session-Id）。
  const mcpRpc = async (
    route: string,
    method: string,
    params: unknown,
    signal?: AbortSignal,
  ): Promise<unknown> => {
    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${vkKey}`,
    }
    const sid = mcpSessions.current.get(route)
    if (sid) headers['MCP-Session-Id'] = sid

    const res = await fetch(`/v1/mcp/${encodeURIComponent(route)}`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ jsonrpc: '2.0', id: Date.now() % 1e9, method, params }),
      signal,
    })
    const newSid = res.headers.get('MCP-Session-Id')
    if (newSid) mcpSessions.current.set(route, newSid)
    if (!res.ok) await throwHttpError(res)
    const body: unknown = await res.json()
    if (isRecord(body) && body.error != null) {
      throw new Error(
        isRecord(body.error) && typeof body.error.message === 'string'
          ? body.error.message
          : JSON.stringify(body.error),
      )
    }
    return isRecord(body) ? body.result : undefined
  }

  const ensureMcpSession = async (route: string, signal?: AbortSignal) => {
    if (mcpSessions.current.has(route)) return
    await mcpRpc(
      route,
      'initialize',
      {
        protocolVersion: MCP_PROTOCOL_VERSION,
        capabilities: {},
        clientInfo: { name: 'omnigate-playground', version: '1.0.0' },
      },
      signal,
    )
  }

  const loadTools = async () => {
    if (!vkKey) {
      message.warning('请先选择虚拟密钥')
      return
    }
    if (!mcpRoutes.length) return
    setToolsLoading(true)
    try {
      const found: McpToolInfo[] = []
      for (const route of mcpRoutes) {
        mcpSessions.current.delete(route)
        await ensureMcpSession(route)
        const result = await mcpRpc(route, 'tools/list', {})
        const list = asMcpTools(isRecord(result) ? result.tools : undefined)
        for (const t of list) {
          // 多路由时加路由前缀避免跨路由同名冲突；调用时经 toolMap 映射回原始名
          found.push({
            key: mcpRoutes.length > 1 ? `${route}__${t.name}` : t.name,
            route,
            wireName: t.name,
            description: typeof t.description === 'string' ? t.description : '',
            schema: isRecord(t.inputSchema) ? t.inputSchema : { type: 'object' },
          })
        }
      }
      setTools(found)
      message.success(`已加载 ${found.length} 个工具`)
    } catch (e: unknown) {
      message.error(`加载 MCP 工具失败：${errText(e)}`)
    } finally {
      setToolsLoading(false)
    }
  }

  const execToolCall = async (
    tc: ToolCall,
    signal: AbortSignal,
  ): Promise<{ content: string; is_error: boolean; latency_ms: number }> => {
    const t0 = performance.now()
    const info = toolMap[tc.function.name]
    if (!info) {
      return { content: `工具 ${tc.function.name} 未注册，请重新加载 MCP 工具`, is_error: true, latency_ms: 0 }
    }
    let args: unknown = {}
    if (tc.function.arguments) {
      try {
        args = JSON.parse(tc.function.arguments)
      } catch {
        return { content: `工具参数不是合法 JSON：${tc.function.arguments}`, is_error: true, latency_ms: 0 }
      }
    }
    try {
      await ensureMcpSession(info.route, signal)
      const result = await mcpRpc(info.route, 'tools/call', { name: info.wireName, arguments: args }, signal)
      return {
        content: contentToText(isRecord(result) ? result.content : undefined),
        is_error: isRecord(result) && result.isError === true,
        latency_ms: Math.round(performance.now() - t0),
      }
    } catch (e: unknown) {
      if (isAbortError(e)) throw e
      return { content: errText(e), is_error: true, latency_ms: Math.round(performance.now() - t0) }
    }
  }

  const send = async () => {
    const text = input.trim()
    if (!text || sending) return
    if (!chatTarget) {
      message.warning('请先选择对话路由或提供商/模型')
      return
    }
    if (!vkKey) {
      message.warning('请先选择虚拟密钥')
      return
    }

    const ctrl = new AbortController()
    abortRef.current = ctrl
    setSending(true)
    setInput('')

    const convo: Msg[] = [...msgs, { role: 'user', content: text }]
    setMsgs(convo)

    try {
      for (let round = 0; round < Math.max(1, maxRounds); round++) {
        const apiMsgs = toApiMessages(convo)
        if (systemPrompt.trim()) apiMsgs.unshift({ role: 'system', content: systemPrompt.trim() })
        const body: Record<string, unknown> = { model: chatTarget, stream: true, messages: apiMsgs }
        if (temperature !== null && temperature !== undefined) body.temperature = temperature
        if (openAITools.length) {
          body.tools = openAITools
          body.tool_choice = 'auto'
        }

        const t0 = performance.now()
        const res = await fetch('/v1/chat/completions', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
          body: JSON.stringify(body),
          signal: ctrl.signal,
        })
        if (!res.ok) {
          const errBody: unknown = await res.json().catch(() => null)
          attachAssistantError(convo, await resolveChatError(res, httpErrorMessage(errBody, res)))
          setMsgs([...convo])
          break
        }
        if (!res.body) {
          attachAssistantError(convo, await resolveChatError(res, '上游未返回响应流'))
          setMsgs([...convo])
          break
        }

        // 占位 assistant 消息：随 chunk 到达实时更新（50ms 节流渲染）
        const acc = newStreamAcc()
        const assistant: Extract<Msg, { role: 'assistant' }> = { role: 'assistant', content: '' }
        convo.push(assistant)
        let lastFlush = 0
        const flush = (force = false) => {
          const now = performance.now()
          if (!force && now - lastFlush < 50) return
          assistant.content = acc.content
          if (acc.reasoning) assistant.reasoning = acc.reasoning
          setMsgs([...convo])
          // 组件已卸载（切走菜单）时 setMsgs 不再生效，这里直接把结果写进草稿，后台完成的回答不丢
          queueDraftSave({ ...draftRef.current, msgs: convo }, sessionRef.current)
          lastFlush = now
        }
        await readSSE(res.body, (evt) => {
          applyStreamEvent(evt, acc)
          flush()
        })
        flush(true)
        assistant.usage = acc.usage

        const calls = assembleToolCalls(acc)
        if (!calls.length || acc.finish !== 'tool_calls') {
          setMsgs([...convo])
          break
        }

        // 模型请求调用工具：执行 MCP tools/call 并回填结果继续下一轮
        assistant.tool_calls = calls
        setMsgs([...convo])
        for (const tc of calls) {
          const r = await execToolCall(tc, ctrl.signal)
          convo.push({
            role: 'tool',
            tool_call_id: tc.id,
            name: tc.function.name,
            content: r.content,
            is_error: r.is_error,
            latency_ms: r.latency_ms,
          })
        }
        setMsgs([...convo])
      }
    } catch (e: unknown) {
      if (isAbortError(e)) {
        // 中止：保留已流出的部分内容
        const last = convo[convo.length - 1]
        if (last?.role === 'assistant') last.aborted = true
        setMsgs([...convo])
      } else {
        attachAssistantError(convo, errText(e))
        setMsgs([...convo])
      }
    } finally {
      setSending(false)
      abortRef.current = null
    }
  }

  const clearChat = () => {
    abortRef.current?.abort()
    setMsgs([])
    setReasoningKeys({})
    setInput('')
    for (const [route, sid] of mcpSessions.current) {
      fetch(`/v1/mcp/${encodeURIComponent(route)}`, {
        method: 'DELETE',
        headers: { 'MCP-Session-Id': sid, Authorization: `Bearer ${vkKey}` },
      }).catch(() => {})
    }
    mcpSessions.current.clear()
  }

  const toolResultOf = (id: string): Extract<Msg, { role: 'tool' }> | undefined => {
    for (let i = msgs.length - 1; i >= 0; i--) {
      const m = msgs[i]
      if (m.role === 'tool' && m.tool_call_id === id) return m
    }
    return undefined
  }

  // ---------- Embedding ----------
  const runEmbedding = async () => {
    const inputs = embText.split('\n').map((s) => s.trim()).filter(Boolean)
    if (!embTarget) { message.warning('请先选择向量路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!inputs.length) { message.warning('请输入至少一条文本'); return }
    setEmbBusy(true)
    try {
      const t0 = performance.now()
      const res = await fetch('/v1/embeddings', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
        body: JSON.stringify({ model: embTarget, input: inputs }),
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as EmbeddingResp
      setEmbMs(Math.round(performance.now() - t0))
      setEmbResult({ data: parsed.data ?? [], usage: parsed.usage })
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setEmbBusy(false)
    }
  }

  // ---------- Rerank ----------
  const runRerank = async () => {
    const docs = rrkDocs.split('\n').map((s) => s.trim()).filter(Boolean)
    if (!rrkTarget) { message.warning('请先选择重排路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!rrkQuery.trim() || !docs.length) { message.warning('请输入 query 与候选文档'); return }
    setRrkBusy(true)
    try {
      const t0 = performance.now()
      const body: Record<string, unknown> = { model: rrkTarget, query: rrkQuery.trim(), documents: docs }
      if (rrkTopN) body.top_n = rrkTopN
      const res = await fetch('/v1/rerank', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
        body: JSON.stringify(body),
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as RerankResp
      setRrkMs(Math.round(performance.now() - t0))
      setRrkDocArr(docs)
      setRrkResult({ results: parsed.results ?? [] })
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setRrkBusy(false)
    }
  }

  // ---------- 生图 ----------
  const runImage = async () => {
    const prompt = imgPrompt.trim()
    if (!imgTarget) { message.warning('请先选择生图路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!prompt) { message.warning('请输入生图提示词'); return }
    setImgBusy(true)
    try {
      const t0 = performance.now()
      const body: Record<string, unknown> = { model: imgTarget, prompt, n: imgN }
      if (imgSize) body.size = imgSize
      if (imgRatio) body.ratio = imgRatio
      if (imgImages.length > 0) body.image = imgImages
      const res = await fetch('/v1/images/generations', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
        body: JSON.stringify(body),
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as ImageResp
      setImgMs(Math.round(performance.now() - t0))
      setImgResult({ data: parsed.data ?? [], usage: parsed.usage })
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setImgBusy(false)
    }
  }

  const replaceTtsUrl = (url: string | null) => {
    if (ttsUrlRef.current) URL.revokeObjectURL(ttsUrlRef.current)
    ttsUrlRef.current = url
    setTtsAudioUrl(url)
  }

  useEffect(() => () => {
    if (ttsUrlRef.current) URL.revokeObjectURL(ttsUrlRef.current)
    sttRecorderRef.current?.stop()
    for (const timer of Object.values(vidPollTimers.current)) window.clearTimeout(timer)
    vidPollTimers.current = {}
    for (const preview of Object.values(vidPreviewsRef.current)) URL.revokeObjectURL(preview.url)
  }, [])

  useEffect(() => { vidTasksRef.current = vidTasks }, [vidTasks])
  useEffect(() => { vidPreviewsRef.current = vidPreviews }, [vidPreviews])
  useEffect(() => { vkKeyRef.current = vkKey }, [vkKey])

  useEffect(() => {
    if (!vidTasks.some((t) => VIDEO_ACTIVE[t.status])) return
    const timer = window.setInterval(() => setVidNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [vidTasks])



  const runTts = async () => {
    const text = ttsInput.trim()
    if (!ttsTarget) { message.warning('请先选择语音合成路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!text) { message.warning('请输入要合成的文本'); return }
    setTtsBusy(true)
    try {
      const t0 = performance.now()
      const body: Record<string, unknown> = {
        model: ttsTarget,
        input: text,
        voice: ttsVoice || 'alloy',
        response_format: ttsFormat || 'mp3',
      }
      if (ttsSpeed !== 1) body.speed = ttsSpeed
      const res = await fetch('/v1/audio/speech', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
        body: JSON.stringify(body),
      })
      if (!res.ok) await throwHttpError(res)
      const { blob, mime, durationSec } = await collectTTSAudio(res, ttsFormat || 'mp3')
      setTtsMs(Math.round(performance.now() - t0))
      setTtsAudioType(mime)
      setTtsAudioSec(durationSec ?? null)
      replaceTtsUrl(URL.createObjectURL(blob))
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setTtsBusy(false)
    }
  }

  const runStt = async () => {
    if (!sttTarget) { message.warning('请先选择语音识别路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!sttFile) { message.warning('请上传或录制一段音频'); return }
    setSttBusy(true)
    try {
      const t0 = performance.now()
      const form = new FormData()
      form.append('model', sttTarget)
      form.append('file', sttFile, sttFile.name || 'audio.webm')
      form.append('response_format', 'json')
      if (sttLanguage.trim()) form.append('language', sttLanguage.trim())
      if (sttPrompt.trim()) form.append('prompt', sttPrompt.trim())
      const res = await fetch('/v1/audio/transcriptions', {
        method: 'POST',
        headers: { Authorization: `Bearer ${vkKey}` },
        body: form,
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as SttResp
      setSttMs(Math.round(performance.now() - t0))
      setSttResult({
        text: parsed.text ?? '',
        language: parsed.language,
        duration: parsed.duration,
        usage: parsed.usage,
      })
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setSttBusy(false)
    }
  }

  const patchVidTask = (localId: string, patch: (cur: VideoTask) => VideoTask) => {
    setVidTasks((prev) => prev.map((t) => (t.localId === localId ? patch(t) : t)))
  }

  const stopVidPoll = (localId: string) => {
    const timer = vidPollTimers.current[localId]
    if (timer) {
      window.clearTimeout(timer)
      delete vidPollTimers.current[localId]
    }
    setVidPolling((prev) => {
      if (!prev[localId]) return prev
      const next = { ...prev }
      delete next[localId]
      return next
    })
  }

  const pollVidTask = async (localId: string) => {
    const task = vidTasksRef.current.find((t) => t.localId === localId)
    if (!task) { stopVidPoll(localId); return }
    const key = vkKeyRef.current
    if (!key) {
      patchVidTask(localId, (cur) => ({ ...cur, error: '请先选择虚拟密钥后再轮询', updatedAt: Date.now() }))
      stopVidPoll(localId)
      return
    }
    setVidPolling((prev) => (prev[localId] ? prev : { ...prev, [localId]: true }))
    try {
      const res = await fetch(`/v1/videos/${encodeURIComponent(task.videoId)}`, {
        headers: { Authorization: `Bearer ${key}` },
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as VideoResp
      let nextStatus: VideoTaskStatus = 'unknown'
      patchVidTask(localId, (cur) => {
        const next = applyVideoResp(cur, parsed)
        nextStatus = next.status
        return next
      })
      if (VIDEO_ACTIVE[nextStatus]) {
        vidPollTimers.current[localId] = window.setTimeout(() => { void pollVidTask(localId) }, VIDEO_POLL_MS)
        return
      }
      stopVidPoll(localId)
    } catch (e: unknown) {
      const msg = errText(e)
      patchVidTask(localId, (cur) => ({ ...cur, error: msg, updatedAt: Date.now() }))
      if (/not found|video_not_found|404/i.test(msg)) {
        stopVidPoll(localId)
        return
      }
      vidPollTimers.current[localId] = window.setTimeout(() => { void pollVidTask(localId) }, VIDEO_POLL_MS)
    }
  }

  const startVidPoll = (localId: string, force = false) => {
    if (vidPollTimers.current[localId]) {
      if (!force) return
      window.clearTimeout(vidPollTimers.current[localId])
      delete vidPollTimers.current[localId]
    }
    setVidPolling((prev) => ({ ...prev, [localId]: true }))
    void pollVidTask(localId)
  }

  useEffect(() => {
    if (!vkKey) return
    for (const task of vidTasksRef.current) {
      if (VIDEO_ACTIVE[task.status] && !vidPollTimers.current[task.localId]) startVidPoll(task.localId)
    }
  }, [vkKey])

  const revokeVidPreview = (localId: string) => {
    const prev = vidPreviewsRef.current[localId]
    if (prev) URL.revokeObjectURL(prev.url)
    setVidPreviews((cur) => {
      if (!cur[localId]) return cur
      const next = { ...cur }
      delete next[localId]
      return next
    })
  }

  const removeVidTask = (localId: string) => {
    stopVidPoll(localId)
    revokeVidPreview(localId)
    setVidLoadingContent((prev) => {
      if (!prev[localId]) return prev
      const next = { ...prev }
      delete next[localId]
      return next
    })
    setVidTasks((prev) => prev.filter((t) => t.localId !== localId))
  }

  const loadVidContent = async (task: VideoTask, download: boolean) => {
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    setVidLoadingContent((prev) => ({ ...prev, [task.localId]: true }))
    try {
      const res = await fetch(`/v1/videos/${encodeURIComponent(task.videoId)}/content`, {
        headers: { Authorization: `Bearer ${vkKey}` },
      })
      if (!res.ok) await throwHttpError(res)
      const blob = await res.blob()
      const mime = (res.headers.get('Content-Type') || blob.type || 'video/mp4').split(';')[0]
      revokeVidPreview(task.localId)
      const url = URL.createObjectURL(blob)
      setVidPreviews((prev) => ({ ...prev, [task.localId]: { url, mime } }))
      if (download) {
        const a = document.createElement('a')
        a.href = url
        a.download = `${task.videoId}.${videoExt(mime)}`
        a.click()
      }
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setVidLoadingContent((prev) => {
        const next = { ...prev }
        delete next[task.localId]
        return next
      })
    }
  }

  const runVideo = async () => {
    const prompt = vidPrompt.trim()
    if (!vidTarget) { message.warning('请先选择视频路由或提供商/模型'); return }
    if (!vkKey) { message.warning('请先选择虚拟密钥'); return }
    if (!prompt) { message.warning('请输入视频提示词'); return }
    setVidBusy(true)
    try {
      const t0 = performance.now()
      const body: Record<string, unknown> = {
        model: vidTarget,
        prompt,
        size: vidSize,
        seconds: vidSeconds,
      }
      const res = await fetch('/v1/videos', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${vkKey}` },
        body: JSON.stringify(body),
      })
      if (!res.ok) await throwHttpError(res)
      const parsed = (await res.json()) as VideoResp
      const videoId = typeof parsed.id === 'string' ? parsed.id.trim() : ''
      if (!videoId) throw new Error('上游未返回任务 id')
      const now = Date.now()
      const localId = `vid-${now.toString(36)}-${Math.random().toString(36).slice(2, 8)}`
      const created: VideoTask = applyVideoResp({
        localId,
        videoId,
        target: vidTarget,
        prompt,
        size: vidSize,
        seconds: vidSeconds,
        status: 'queued',
        createdAt: now,
        updatedAt: now,
        submitMs: Math.round(performance.now() - t0),
      }, parsed)
      setVidTasks((prev) => {
        const next = [created, ...prev].slice(0, VIDEO_TASK_CAP)
        const keep: Record<string, true> = {}
        for (const t of next) keep[t.localId] = true
        for (const t of prev) {
          if (keep[t.localId]) continue
          stopVidPoll(t.localId)
          revokeVidPreview(t.localId)
        }
        vidTasksRef.current = next
        return next
      })
      if (VIDEO_ACTIVE[created.status]) startVidPoll(localId)
    } catch (e: unknown) {
      message.error(errText(e))
    } finally {
      setVidBusy(false)
    }
  }


  const toggleSttRecord = async () => {
    if (sttRecording) {
      sttRecorderRef.current?.stop()
      return
    }
    if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined') {
      message.warning('当前浏览器不支持录音，请直接上传音频文件')
      return
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true })
      const mime = MediaRecorder.isTypeSupported('audio/webm;codecs=opus')
        ? 'audio/webm;codecs=opus'
        : MediaRecorder.isTypeSupported('audio/webm') ? 'audio/webm' : ''
      const rec = mime ? new MediaRecorder(stream, { mimeType: mime }) : new MediaRecorder(stream)
      sttChunksRef.current = []
      rec.ondataavailable = (e) => { if (e.data.size) sttChunksRef.current.push(e.data) }
      rec.onstop = () => {
        stream.getTracks().forEach((t) => t.stop())
        const blob = new Blob(sttChunksRef.current, { type: rec.mimeType || 'audio/webm' })
        const ext = (rec.mimeType || '').includes('mp4') ? 'm4a' : 'webm'
        setSttFile(new File([blob], `record.${ext}`, { type: blob.type }))
        setSttRecording(false)
        sttRecorderRef.current = null
      }
      rec.onerror = () => {
        stream.getTracks().forEach((t) => t.stop())
        setSttRecording(false)
        sttRecorderRef.current = null
        message.error('录音失败')
      }
      sttRecorderRef.current = rec
      rec.start()
      setSttRecording(true)
    } catch (e: unknown) {
      message.error(errText(e) || '无法访问麦克风')
    }
  }

  const exclusivePickers = (
    familyLabel: string,
    familyKey: 'chat' | 'embedding' | 'rerank' | 'image' | 'tts' | 'stt' | 'video',
    routeValue: string | undefined,
    setRoute: (v?: string) => void,
    directPath: [string, string] | undefined,
    setProvider: (v?: string) => void,
    setModel: (v?: string) => void,
  ) => (
    <>
      <div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>{familyLabel}路由</Typography.Text>
        <RouteSelect
          routes={routesFor(familyKey)}
          value={routeValue}
          allowClear
          onChange={(v) => {
            setRoute(v)
            if (v) {
              setProvider(undefined)
              setModel(undefined)
            }
          }}
          familyLabel={familyLabel}
        />
      </div>
      <div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>提供商 / 模型</Typography.Text>
        <ProviderModelCascader
          providers={providers}
          models={models}
          family={familyKey}
          value={directPath}
          onChange={(next) => {
            setProvider(next?.[0])
            setModel(next?.[1])
            if (next) setRoute(undefined)
          }}
        />
      </div>
    </>
  )

  // 非 chat 家族的配置侧栏：家族路由 / 直达模型互斥 + 共享虚拟密钥 + 各自参数
  const configCard = (
    familyLabel: string,
    familyKey: 'embedding' | 'rerank' | 'image' | 'tts' | 'stt' | 'video',
    routeValue: string | undefined,
    setRoute: (v?: string) => void,
    directPath: [string, string] | undefined,
    setProvider: (v?: string) => void,
    setModel: (v?: string) => void,
    extra: ReactNode,
  ) => (
    <Card
      title="测试配置"
      size="small"
      style={{ width: 320, flexShrink: 0, overflowY: 'auto' }}
      styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
    >
      {exclusivePickers(familyLabel, familyKey, routeValue, setRoute, directPath, setProvider, setModel)}
      <div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>虚拟密钥</Typography.Text>
        <VkSelect vks={activeVks} value={vkId} onChange={setVkId} />
      </div>
      {extra}
    </Card>
  )

  const chatPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {/* 配置栏 */}
      <Card
        title="测试配置"
        size="small"
        style={{ width: 320, flexShrink: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {exclusivePickers('对话', 'chat', chatRoute, setChatRoute, chatDirectPath, setChatProvider, setChatModel)}
        <div>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>虚拟密钥</Typography.Text>
          <VkSelect vks={activeVks} value={vkId} onChange={setVkId} />
        </div>
        <div>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>MCP 路由（可选，多选）</Typography.Text>
          <Select
            mode="multiple"
            style={{ width: '100%', marginTop: 4 }}
            placeholder="选择要挂载的 MCP 路由"
            value={mcpRoutes}
            onChange={(v: string[]) => {
              setMcpRoutes(v)
              setTools([])
            }}
            options={mcpRouteOptions.map((r) => ({ value: r.name, label: r.name }))}
            notFoundContent={
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                暂无 mcp 路由，<Link to="/routes">去创建</Link>
              </Typography.Text>
            }
          />
        </div>
        <Button
          icon={<ToolOutlined />}
          onClick={loadTools}
          loading={toolsLoading}
          disabled={!mcpRoutes.length}
        >
          加载 MCP 工具{tools.length ? `（${tools.length}）` : ''}
        </Button>
        {tools.length > 0 && (
          <div>
            {tools.map((t) => (
              <Tooltip key={t.key} title={t.description || t.key}>
                <Tag style={{ marginBottom: 4 }}>{t.key}</Tag>
              </Tooltip>
            ))}
          </div>
        )}
        <div>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>System Prompt</Typography.Text>
          <Input.TextArea
            rows={3}
            style={{ marginTop: 4 }}
            placeholder="可选"
            value={systemPrompt}
            onChange={(e) => setSystemPrompt(e.target.value)}
          />
        </div>
        <Space size="middle">
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>Temperature</Typography.Text>
            <InputNumber
              min={0}
              max={2}
              step={0.1}
              style={{ width: 100, marginTop: 4, display: 'block' }}
              placeholder="默认"
              value={temperature}
              onChange={(v) => setTemperature(v)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>工具轮数上限</Typography.Text>
            <InputNumber
              min={1}
              max={10}
              style={{ width: 100, marginTop: 4, display: 'block' }}
              value={maxRounds}
              onChange={(v) => setMaxRounds(v ?? 5)}
            />
          </div>
        </Space>
      </Card>

      {/* 对话区 */}
      <Card
        title={`对话${chatTarget ? ` · ${chatTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column' }}
        styles={{ body: { flex: 1, display: 'flex', flexDirection: 'column', minHeight: 0 } }}
        extra={
          <Button size="small" icon={<ClearOutlined />} onClick={clearChat} disabled={!msgs.length}>
            清空
          </Button>
        }
      >
        <div
          ref={listRef}
          style={{ flex: 1, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 12, paddingRight: 4 }}
        >
          {msgs.length === 0 && (
            <div style={{ margin: 'auto', textAlign: 'center' }}>
              <Typography.Text type="secondary">
                选择路由或提供商/模型，再选密钥后开始对话；挂载 MCP 路由并加载工具后，模型可自动调用工具。
              </Typography.Text>
            </div>
          )}
          {msgs.map((m, i) => {
            if (m.role === 'user') {
              return (
                <div key={i} style={{ display: 'flex', justifyContent: 'flex-end' }}>
                  <div
                    style={{
                      maxWidth: '75%',
                      background: '#171717',
                      color: '#fff',
                      borderRadius: 8,
                      padding: '8px 12px',
                      whiteSpace: 'pre-wrap',
                      wordBreak: 'break-word',
                    }}
                  >
                    {m.content}
                  </div>
                </div>
              )
            }
            if (m.role === 'tool') return null // 工具结果并入对应 tool_calls 折叠面板展示
            const toolPanels = (m.tool_calls ?? []).map((tc) => {
              const tr = toolResultOf(tc.id)
              return {
                key: tc.id,
                label: (
                  <Space size={8}>
                    <ToolOutlined />
                    <Typography.Text code style={{ fontSize: 12 }}>{tc.function.name}</Typography.Text>
                    {tr && (
                      <Tag color={tr.is_error ? 'red' : 'green'} style={{ fontSize: 11 }}>
                        {tr.is_error ? '失败' : '成功'}
                        {tr.latency_ms ? ` ${tr.latency_ms}ms` : ''}
                      </Tag>
                    )}
                  </Space>
                ),
                children: (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                    <div>
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>参数</Typography.Text>
                      <pre style={preStyle}>{prettyJson(tc.function.arguments || '{}')}</pre>
                    </div>
                    {tr && (
                      <div>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>结果</Typography.Text>
                        <pre style={{ ...preStyle, color: tr.is_error ? '#cf1322' : undefined }}>{tr.content || '(空)'}</pre>
                      </div>
                    )}
                  </div>
                ),
              }
            })
            const streaming = sending && i === msgs.length - 1 && !m.error
            const showContent = Boolean(m.content) || Boolean(m.aborted) || streaming
            return (
              <div key={i} style={{ display: 'flex', justifyContent: 'flex-start' }}>
                <div style={{ maxWidth: '85%', minWidth: 0 }}>
                  {m.reasoning && (
                    <Collapse
                      size="small"
                      style={{ marginBottom: 8, background: '#fff' }}
                      activeKey={sending && i === msgs.length - 1 ? ['r'] : (reasoningKeys[i] ?? [])}
                      onChange={(k) => setReasoningKeys((prev) => ({ ...prev, [i]: k as string[] }))}
                      items={[{
                        key: 'r',
                        label: <Typography.Text type="secondary" style={{ fontSize: 12 }}>思考过程</Typography.Text>,
                        children: (
                          <div style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-word', color: '#8f8f8f', fontSize: 12 }}>
                            {m.reasoning}
                          </div>
                        ),
                      }]}
                    />
                  )}
                  {showContent && (
                    <Bubble
                      variant="outlined"
                      loading={streaming && !m.content && !m.reasoning}
                      content={m.content + (m.aborted ? '\n\n*（已中止）*' : '')}
                      messageRender={(c) => (
                        <Typography>
                          <XMarkdown
                            content={String(c)}
                            streaming={streaming ? { hasNextChunk: true, tail: true, enableAnimation: true } : undefined}
                          />
                        </Typography>
                      )}
                      style={{ opacity: m.aborted ? 0.55 : undefined }}
                    />
                  )}
                  {m.error && (
                    <pre style={{
                      whiteSpace: 'pre-wrap',
                      wordBreak: 'break-word',
                      background: '#fff5f5',
                      border: '1px solid #fbd5d5',
                      padding: '8px 12px',
                      borderRadius: 8,
                      fontSize: 12,
                      color: '#cf1322',
                      margin: showContent ? '8px 0 0' : 0,
                    }}>{m.error}</pre>
                  )}
                  {toolPanels.length > 0 && (
                    <Collapse
                      size="small"
                      style={{ marginTop: showContent ? 8 : 0, background: '#fff' }}
                      items={toolPanels}
                    />
                  )}
                  {(m.usage || m.latency_ms !== undefined) && (
                    <Space size={4} style={{ marginTop: 4 }}>
                      {m.latency_ms !== undefined && <Tag style={{ fontSize: 11 }}>{(m.latency_ms / 1000).toFixed(2)}s</Tag>}
                      {m.usage?.total_tokens !== undefined && (
                        <Tag style={{ fontSize: 11 }}>
                          {m.usage.prompt_tokens ?? '?'} + {m.usage.completion_tokens ?? '?'} = {m.usage.total_tokens} tok
                        </Tag>
                      )}
                    </Space>
                  )}
                </div>
              </div>
            )
          })}
        </div>
        <div style={{ marginTop: 12, display: 'flex', gap: 8, alignItems: 'flex-end' }}>
          <Input.TextArea
            placeholder="输入消息，Enter 发送，Shift+Enter 换行"
            autoSize={{ minRows: 1, maxRows: 6 }}
            value={input}
            disabled={sending}
            onChange={(e) => setInput(e.target.value)}
            onPressEnter={(e) => {
              if (!e.shiftKey) {
                e.preventDefault()
                send()
              }
            }}
            style={{ flex: 1 }}
          />
          {sending ? (
            <Button danger icon={<StopOutlined />} onClick={() => abortRef.current?.abort()}>
              停止
            </Button>
          ) : (
            <Button type="primary" icon={<SendOutlined />} onClick={send} disabled={!input.trim()}>
              发送
            </Button>
          )}
        </div>
      </Card>
    </div>
  )

  const embeddingPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('向量', 'embedding', embRoute, setEmbRoute, embDirectPath, setEmbProvider, setEmbModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>输入文本（每行一条）</Typography.Text>
            <Input.TextArea
              rows={6}
              style={{ marginTop: 4 }}
              placeholder={'第一行文本\n第二行文本'}
              value={embText}
              onChange={(e) => setEmbText(e.target.value)}
            />
          </div>
          <Button type="primary" icon={<SendOutlined />} loading={embBusy} disabled={!embText.trim()} onClick={runEmbedding}>
            计算向量
          </Button>
        </>
      ))}
      <Card
        title={`向量结果${embTarget ? ` · ${embTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {!embResult && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">选择路由与密钥后输入文本；每行一条将分别返回向量。</Typography.Text>
          </div>
        )}
        {embResult && (
          <>
            <Space size={4} wrap>
              {embMs !== null && <Tag style={{ fontSize: 11 }}>{(embMs / 1000).toFixed(2)}s</Tag>}
              {embResult.usage?.total_tokens !== undefined && (
                <Tag style={{ fontSize: 11 }}>{embResult.usage.prompt_tokens ?? '?'} tok</Tag>
              )}
            </Space>
            {(embResult.data ?? []).map((item) => {
              const vec = item.embedding ?? []
              return (
                <div key={item.index} style={{ border: '1px solid #ebebeb', borderRadius: 8, padding: '8px 12px' }}>
                  <Space size={8}>
                    <Tag style={{ fontSize: 11 }}>#{item.index}</Tag>
                    <Tag style={{ fontSize: 11 }}>{vec.length} 维</Tag>
                  </Space>
                  <pre style={preStyle}>{vec.slice(0, 8).map((v) => v.toFixed(6)).join(', ')}{vec.length > 8 ? ', …' : ''}</pre>
                </div>
              )
            })}
          </>
        )}
      </Card>
    </div>
  )

  const rerankPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('重排', 'rerank', rrkRoute, setRrkRoute, rrkDirectPath, setRrkProvider, setRrkModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>Query</Typography.Text>
            <Input
              style={{ marginTop: 4 }}
              placeholder="检索问题"
              value={rrkQuery}
              onChange={(e) => setRrkQuery(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>候选文档（每行一条）</Typography.Text>
            <Input.TextArea
              rows={6}
              style={{ marginTop: 4 }}
              value={rrkDocs}
              onChange={(e) => setRrkDocs(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>Top N（可选）</Typography.Text>
            <InputNumber
              min={1}
              max={100}
              style={{ width: '100%', marginTop: 4 }}
              placeholder="默认全部"
              value={rrkTopN}
              onChange={(v) => setRrkTopN(v)}
            />
          </div>
          <Button
            type="primary"
            icon={<SendOutlined />}
            loading={rrkBusy}
            disabled={!rrkQuery.trim() || !rrkDocs.trim()}
            onClick={runRerank}
          >
            重排
          </Button>
        </>
      ))}
      <Card
        title={`重排结果${rrkTarget ? ` · ${rrkTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {!rrkResult && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">输入 query 与候选文档，按相关度重排展示。</Typography.Text>
          </div>
        )}
        {rrkResult && (
          <>
            <Space size={4} wrap>
              {rrkMs !== null && <Tag style={{ fontSize: 11 }}>{(rrkMs / 1000).toFixed(2)}s</Tag>}
              <Tag style={{ fontSize: 11 }}>{rrkResult.results?.length ?? 0} 条</Tag>
            </Space>
            {(rrkResult.results ?? []).map((r, i) => (
              <div key={`${r.index}-${i}`} style={{ border: '1px solid #ebebeb', borderRadius: 8, padding: '8px 12px' }}>
                <Space size={8}>
                  <Tag style={{ fontSize: 11 }}>#{r.index}</Tag>
                  <Tag color="blue" style={{ fontSize: 11 }}>score {Number(r.relevance_score).toFixed(4)}</Tag>
                </Space>
                <div style={{ marginTop: 6, fontSize: 13, whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>
                  {rrkDocArr[r.index] ?? ''}
                </div>
              </div>
            ))}
          </>
        )}
      </Card>
    </div>
  )


  // 生成图片独立组件（支持悬浮下载 + 预览放大）
  function GeneratedImage({ src, index }: { src: string; index: number }) {
    const [isHovered, setIsHovered] = useState(false)
    return (
      <div
        style={{ position: 'relative' }}
        onMouseEnter={() => setIsHovered(true)}
        onMouseLeave={() => setIsHovered(false)}
      >
        <Image
          src={src}
          alt={`generated-${index}`}
          style={{ width: '100%', borderRadius: 8, border: '1px solid #ebebeb' }}
        />
        {isHovered && (
          <Button
            size="small"
            icon={<DownloadOutlined />}
            style={{
              position: 'absolute',
              top: 8,
              right: 8,
              opacity: 0.9,
            }}
            onClick={() => {
              const a = document.createElement('a')
              a.href = src
              a.download = `generated-${Date.now()}-${index}.png`
              a.click()
            }}
          >
            下载
          </Button>
        )}
      </div>
    )
  }

  const imagePane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('生图', 'image', imgRoute, setImgRoute, imgDirectPath, setImgProvider, setImgModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>提示词</Typography.Text>
            <Input.TextArea
              rows={4}
              style={{ marginTop: 4 }}
              placeholder="描述想生成的图像"
              value={imgPrompt}
              onChange={(e) => setImgPrompt(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>图片分辨率</Typography.Text>
            <div style={{ marginTop: 4 }}>
              <Button.Group style={{ width: '100%' }}>
                {['1K', '2K', '3K', '4K'].map((size) => (
                  <Button
                    key={size}
                    type={imgSize === size ? 'primary' : 'default'}
                    style={{ flex: 1 }}
                    onClick={() => setImgSize(size)}
                  >
                    {size}
                  </Button>
                ))}
              </Button.Group>
            </div>
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>宽高比</Typography.Text>
            <div style={{ marginTop: 4, display: 'flex', flexDirection: 'column', gap: 4 }}>
              <Button.Group style={{ width: '100%' }}>
                {['1:1', '3:4', '4:3', '16:9'].map((ratio) => (
                  <Button
                    key={ratio}
                    type={imgRatio === ratio ? 'primary' : 'default'}
                    style={{ flex: 1 }}
                    onClick={() => setImgRatio(ratio)}
                  >
                    {ratio}
                  </Button>
                ))}
              </Button.Group>
              <Button.Group style={{ width: '100%' }}>
                {['9:16', '2:3', '3:2', '21:9'].map((ratio) => (
                  <Button
                    key={ratio}
                    type={imgRatio === ratio ? 'primary' : 'default'}
                    style={{ flex: 1 }}
                    onClick={() => setImgRatio(ratio)}
                  >
                    {ratio}
                  </Button>
                ))}
              </Button.Group>
            </div>
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>参考图(图生图/多图合成)</Typography.Text>
            <Upload
              accept="image/*"
              multiple
              fileList={imgImages.map((url, i) => ({ uid: String(i), name: `image-${i}`, status: 'done' as const, url }))}
              beforeUpload={(file) => {
                const reader = new FileReader()
                reader.onload = (e) => {
                  const dataUrl = e.target?.result as string
                  setImgImages((prev) => [...prev, dataUrl])
                }
                reader.readAsDataURL(file)
                return false
              }}
              onRemove={(file) => {
                const idx = imgImages.findIndex((_, i) => String(i) === file.uid)
                if (idx >= 0) setImgImages((prev) => prev.filter((_, i) => i !== idx))
              }}
              listType="picture-card"
              style={{ marginTop: 4 }}
            >
              {imgImages.length < 5 && <div><Typography.Text type="secondary">+上传</Typography.Text></div>}
            </Upload>
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>张数</Typography.Text>
            <InputNumber
              min={1}
              max={4}
              style={{ width: '100%', marginTop: 4 }}
              value={imgN}
              onChange={(v) => setImgN(v ?? 1)}
            />
          </div>
          <Button type="primary" icon={<SendOutlined />} loading={imgBusy} disabled={!imgPrompt.trim()} onClick={runImage}>
            生成图像
          </Button>
        </>
      ))}
      <Card
        title={`生图结果${imgTarget ? ` · ${imgTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {!imgResult && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">输入提示词生成图像；url 与 b64_json 两种返回均可预览。</Typography.Text>
          </div>
        )}
        {imgResult && (
          <>
            <Space size={4} wrap>
              {imgMs !== null && <Tag style={{ fontSize: 11 }}>{(imgMs / 1000).toFixed(2)}s</Tag>}
              {imgResult.usage?.total_tokens !== undefined && (
                <Tag style={{ fontSize: 11 }}>
                  {imgResult.usage.input_tokens ?? '?'} + {imgResult.usage.output_tokens ?? '?'} = {imgResult.usage.total_tokens} tok
                </Tag>
              )}
            </Space>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(220px, 1fr))', gap: 12 }}>
              {(imgResult.data ?? []).map((d, i) => {
                const src = d.url ?? (d.b64_json ? `data:image/png;base64,${d.b64_json}` : '')
                return src ? <GeneratedImage key={i} src={src} index={i} /> : null
              })}
            </div>
          </>
        )}
      </Card>
    </div>
  )

  const ttsPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('语音合成', 'tts', ttsRoute, setTtsRoute, ttsDirectPath, setTtsProvider, setTtsModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>合成文本</Typography.Text>
            <Input.TextArea
              rows={6}
              style={{ marginTop: 4 }}
              placeholder="输入要合成的文本"
              value={ttsInput}
              onChange={(e) => setTtsInput(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>音色（OpenAI 标准名，可搜索）</Typography.Text>
            <Select
              showSearch
              style={{ width: '100%', marginTop: 4 }}
              value={ttsVoice}
              onChange={setTtsVoice}
              placeholder="选择音色"
              optionFilterProp="value"
              options={TTS_VOICES.map((v) => ({ value: v, label: v }))}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>输出格式</Typography.Text>
            <Select
              style={{ width: '100%', marginTop: 4 }}
              value={ttsFormat}
              onChange={setTtsFormat}
              options={TTS_FORMATS.map((f) => ({ value: f, label: f }))}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>语速</Typography.Text>
            <InputNumber
              min={0.25}
              max={4}
              step={0.05}
              style={{ width: '100%', marginTop: 4 }}
              value={ttsSpeed}
              onChange={(v) => setTtsSpeed(v ?? 1)}
            />
          </div>
          <Button type="primary" icon={<SendOutlined />} loading={ttsBusy} disabled={!ttsInput.trim()} onClick={runTts}>
            合成语音
          </Button>
        </>
      ))}
      <Card
        title={`合成结果${ttsTarget ? ` · ${ttsTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {!ttsAudioUrl && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">选择路由与密钥后输入文本，合成结果可在此播放或下载。</Typography.Text>
          </div>
        )}
        {ttsAudioUrl && (
          <>
            <Space size={4} wrap>
              {ttsMs !== null && <Tag style={{ fontSize: 11 }}>耗时 {(ttsMs / 1000).toFixed(2)}s</Tag>}
              {ttsAudioSec !== null && <Tag style={{ fontSize: 11 }}>音频 {ttsAudioSec.toFixed(2)}s</Tag>}
              <Tag style={{ fontSize: 11 }}>{ttsExt(ttsFormat, ttsAudioType)}</Tag>
              {ttsAudioType ? <Tag style={{ fontSize: 11 }}>{ttsAudioType.split(';')[0]}</Tag> : null}
            </Space>
            <audio controls src={ttsAudioUrl} style={{ width: '100%' }} />
            <Button
              icon={<DownloadOutlined />}
              onClick={() => {
                const a = document.createElement('a')
                a.href = ttsAudioUrl
                a.download = `speech-${Date.now()}.${ttsExt(ttsFormat, ttsAudioType)}`
                a.click()
              }}
            >
              下载音频
            </Button>
          </>
        )}
      </Card>
    </div>
  )

  const sttPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('语音识别', 'stt', sttRoute, setSttRoute, sttDirectPath, setSttProvider, setSttModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>音频文件</Typography.Text>
            <Upload
              accept="audio/*,.mp3,.wav,.m4a,.ogg,.flac,.webm,.mp4"
              maxCount={1}
              beforeUpload={(file) => {
                setSttFile(file)
                return false
              }}
              onRemove={() => setSttFile(null)}
              fileList={sttFile ? [{ uid: 'stt', name: sttFile.name, status: 'done' as const }] : []}
              style={{ marginTop: 4 }}
            >
              <Button icon={<UploadOutlined />} style={{ marginTop: 4 }}>选择文件</Button>
            </Upload>
            <Button
              icon={sttRecording ? <StopOutlined /> : <AudioOutlined />}
              danger={sttRecording}
              onClick={toggleSttRecord}
              style={{ marginTop: 8, width: '100%' }}
            >
              {sttRecording ? '停止录音' : '麦克风录音'}
            </Button>
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>语言（可选）</Typography.Text>
            <Input
              style={{ marginTop: 4 }}
              placeholder="如 zh / en，留空由模型检测"
              value={sttLanguage}
              onChange={(e) => setSttLanguage(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>提示词（可选）</Typography.Text>
            <Input.TextArea
              rows={3}
              style={{ marginTop: 4 }}
              placeholder="专有名词或上下文，帮助识别"
              value={sttPrompt}
              onChange={(e) => setSttPrompt(e.target.value)}
            />
          </div>
          <Button type="primary" icon={<SendOutlined />} loading={sttBusy} disabled={!sttFile} onClick={runStt}>
            识别语音
          </Button>
        </>
      ))}
      <Card
        title={`识别结果${sttTarget ? ` · ${sttTarget}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {!sttResult && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">上传或录制音频后识别；结果文本显示在此。</Typography.Text>
          </div>
        )}
        {sttResult && (
          <>
            <Space size={4} wrap>
              {sttMs !== null && <Tag style={{ fontSize: 11 }}>{(sttMs / 1000).toFixed(2)}s</Tag>}
              {sttResult.language && <Tag style={{ fontSize: 11 }}>{sttResult.language}</Tag>}
              {(sttResult.usage?.seconds ?? sttResult.duration) !== undefined && (
                <Tag style={{ fontSize: 11 }}>{Number(sttResult.usage?.seconds ?? sttResult.duration).toFixed(2)}s 音频</Tag>
              )}
            </Space>
            <div style={{
              border: '1px solid #ebebeb',
              borderRadius: 8,
              padding: '12px 14px',
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-word',
              fontSize: 14,
              lineHeight: 1.6,
            }}>
              {sttResult.text || '（空）'}
            </div>
          </>
        )}
      </Card>
    </div>
  )

  const videoPane = (
    <div style={{ display: 'flex', gap: 16, alignItems: 'stretch', height: 'calc(100vh - 190px)' }}>
      {configCard('视频生成', 'video', vidRoute, setVidRoute, vidDirectPath, setVidProvider, setVidModel, (
        <>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>提示词</Typography.Text>
            <Input.TextArea
              rows={5}
              style={{ marginTop: 4 }}
              placeholder="描述想生成的视频"
              value={vidPrompt}
              onChange={(e) => setVidPrompt(e.target.value)}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>尺寸</Typography.Text>
            <Select
              style={{ width: '100%', marginTop: 4 }}
              value={vidSize}
              onChange={setVidSize}
              options={VIDEO_SIZES.map((s) => ({ value: s, label: s }))}
            />
          </div>
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>时长（秒）</Typography.Text>
            <Button.Group style={{ width: '100%', marginTop: 4 }}>
              {VIDEO_SECONDS.map((sec) => (
                <Button
                  key={sec}
                  type={vidSeconds === sec ? 'primary' : 'default'}
                  style={{ flex: 1 }}
                  onClick={() => setVidSeconds(sec)}
                >
                  {sec}s
                </Button>
              ))}
            </Button.Group>
          </div>
          <Button type="primary" icon={<SendOutlined />} loading={vidBusy} disabled={!vidPrompt.trim()} onClick={runVideo}>
            提交任务
          </Button>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            提交后任务保留在右侧列表，可同时排队多个；刷新页面后未完成任务会继续轮询。
          </Typography.Text>
        </>
      ))}
      <Card
        title={`视频任务${vidTasks.length ? ` · ${vidTasks.length}` : ''}`}
        size="small"
        style={{ flex: 1, minWidth: 0, overflowY: 'auto' }}
        extra={vidTasks.length > 0 ? (
          <Button size="small" onClick={() => {
            for (const t of vidTasks) {
              stopVidPoll(t.localId)
              revokeVidPreview(t.localId)
            }
            setVidTasks([])
          }}>清空列表</Button>
        ) : null}
        styles={{ body: { display: 'flex', flexDirection: 'column', gap: 12 } }}
      >
        {vidTasks.length === 0 && (
          <div style={{ margin: 'auto', textAlign: 'center' }}>
            <Typography.Text type="secondary">提交任务后在此跟踪状态；完成后可预览并下载成片。</Typography.Text>
          </div>
        )}
        {vidTasks.map((task) => {
          const preview = vidPreviews[task.localId]
          const loading = !!vidLoadingContent[task.localId]
          const polling = !!vidPolling[task.localId] || !!VIDEO_ACTIVE[task.status]
          return (
            <div key={task.localId} style={{ border: '1px solid #ebebeb', borderRadius: 8, padding: 12, display: 'flex', flexDirection: 'column', gap: 8 }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, alignItems: 'flex-start' }}>
                <Space size={6} wrap>
                  {videoStatusTag(task.status)}
                  {task.target ? <Tag style={{ fontSize: 11 }}>{task.target}</Tag> : null}
                  <Tag style={{ fontSize: 11 }}>{task.size}</Tag>
                  <Tag style={{ fontSize: 11 }}>{task.seconds}s</Tag>
                  {task.submitMs !== null && <Tag style={{ fontSize: 11 }}>提交 {(task.submitMs / 1000).toFixed(2)}s</Tag>}
                  <Tag style={{ fontSize: 11 }}>{formatVideoElapsed((VIDEO_ACTIVE[task.status] ? vidNow : task.updatedAt) - task.createdAt)}</Tag>
                </Space>
                <Space size={4}>
                  {VIDEO_ACTIVE[task.status] && (
                    <Tooltip title="立即轮询">
                      <Button size="small" icon={<ReloadOutlined />} loading={!!vidPolling[task.localId]} onClick={() => startVidPoll(task.localId, true)} />
                    </Tooltip>
                  )}
                  <Tooltip title="移除任务">
                    <Button size="small" danger icon={<DeleteOutlined />} onClick={() => removeVidTask(task.localId)} />
                  </Tooltip>
                </Space>
              </div>
              <Typography.Text style={{ fontSize: 13 }}>{task.prompt || '（无提示词）'}</Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12 }} copyable={{ text: task.videoId }}>
                {task.videoId}
              </Typography.Text>
              {(polling || task.status === 'completed') && (
                <Progress
                  percent={videoProgressPercent(task)}
                  size="small"
                  status={task.status === 'failed' ? 'exception' : task.status === 'completed' ? 'success' : 'active'}
                />
              )}
              {task.error && (
                <Typography.Text type="danger" style={{ fontSize: 12 }}>{task.error}</Typography.Text>
              )}
              {preview && (
                <video
                  controls
                  src={preview.url}
                  style={{ width: '100%', maxHeight: 320, background: '#000', borderRadius: 6 }}
                />
              )}
              {task.status === 'completed' && (
                <Space>
                  <Button size="small" loading={loading} onClick={() => { void loadVidContent(task, false) }}>
                    {preview ? '重新加载预览' : '加载预览'}
                  </Button>
                  <Button size="small" icon={<DownloadOutlined />} loading={loading} onClick={() => { void loadVidContent(task, true) }}>
                    下载成片
                  </Button>
                </Space>
              )}
            </div>
          )
        })}
      </Card>
    </div>
  )


  return (
    <Tabs
      activeKey={tab}
      onChange={setTab}
      items={[
        { key: 'chat', label: '对话', children: chatPane },
        { key: 'embedding', label: '向量', children: embeddingPane },
        { key: 'rerank', label: '重排', children: rerankPane },
        { key: 'image', label: '生图', children: imagePane },
        { key: 'tts', label: '语音合成', children: ttsPane },
        { key: 'stt', label: '语音识别', children: sttPane },
        { key: 'video', label: '视频生成', children: videoPane },
      ]}
    />
  )
}

const preStyle: CSSProperties = {
  margin: '4px 0 0',
  padding: 8,
  background: '#f5f5f5',
  borderRadius: 6,
  fontSize: 12,
  maxHeight: 240,
  overflow: 'auto',
  whiteSpace: 'pre-wrap',
  wordBreak: 'break-word',
}
