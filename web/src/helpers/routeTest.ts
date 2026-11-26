export const CHAT_TEST_ENDPOINTS = new Set(['completions', 'messages', 'responses', 'gemini'])

export interface ChatTestParseResult {
  ok: boolean
  text: string
}

const MAX_RESPONSE_TEXT = 400

function preview(value: unknown): string {
  if (typeof value === 'string') return value.trim().slice(0, MAX_RESPONSE_TEXT)
  try {
    return JSON.stringify(value).slice(0, MAX_RESPONSE_TEXT)
  } catch {
    return String(value).slice(0, MAX_RESPONSE_TEXT)
  }
}

function textFromContent(value: unknown): string {
  if (typeof value === 'string') return value.trim()
  if (!Array.isArray(value)) return ''
  return value
    .map((part) => {
      if (typeof part === 'string') return part
      if (!part || typeof part !== 'object') return ''
      const item = part as Record<string, unknown>
      return typeof item.text === 'string' ? item.text : ''
    })
    .join('')
    .trim()
}

function responseText(endpoint: string, body: Record<string, unknown>): string {
  if (endpoint === 'completions') {
    const choices = Array.isArray(body.choices) ? body.choices : []
    const first = choices[0]
    if (!first || typeof first !== 'object') return ''
    return textFromContent((first as Record<string, unknown>).message &&
      typeof (first as Record<string, unknown>).message === 'object'
      ? ((first as Record<string, unknown>).message as Record<string, unknown>).content
      : undefined)
  }
  if (endpoint === 'messages') {
    return textFromContent(body.content)
  }
  if (endpoint === 'responses') {
    const direct = textFromContent(body.output_text)
    if (direct) return direct
    const output = Array.isArray(body.output) ? body.output : []
    return output
      .map((item) => {
        if (!item || typeof item !== 'object') return ''
        return textFromContent((item as Record<string, unknown>).content)
      })
      .join('')
      .trim()
  }
  if (endpoint === 'gemini') {
    const candidates = Array.isArray(body.candidates) ? body.candidates : []
    return candidates
      .map((candidate) => {
        if (!candidate || typeof candidate !== 'object') return ''
        const content = (candidate as Record<string, unknown>).content
        if (!content || typeof content !== 'object') return ''
        return textFromContent((content as Record<string, unknown>).parts)
      })
      .join('')
      .trim()
  }
  return ''
}

/**
 * Parse a non-streaming chat response for the route tester.
 * A successful HTTP status alone is insufficient: the response must contain
 * usable model text so a JSON error page or empty upstream response is caught.
 */
export function parseChatTestResponse(
  endpoint: string,
  raw: string,
  httpOK = true,
): ChatTestParseResult {
  const trimmed = raw.trim()
  let body: unknown
  try {
    body = JSON.parse(trimmed)
  } catch {
    return { ok: false, text: trimmed.slice(0, MAX_RESPONSE_TEXT) || '响应不是合法 JSON' }
  }

  if (!body || typeof body !== 'object' || Array.isArray(body)) {
    return { ok: false, text: preview(body) || '响应不是对象' }
  }

  const object = body as Record<string, unknown>
  if (object.error !== undefined) {
    const error = object.error
    const errorText = error && typeof error === 'object' && typeof (error as Record<string, unknown>).message === 'string'
      ? (error as Record<string, unknown>).message as string
      : preview(error)
    return { ok: false, text: errorText || '上游返回错误' }
  }

  const text = responseText(endpoint, object)
  if (!text) {
    return { ok: false, text: `未返回可用文本内容：${preview(object) || '空响应'}`.slice(0, MAX_RESPONSE_TEXT) }
  }
  return { ok: httpOK, text }
}
