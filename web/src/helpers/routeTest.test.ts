import { describe, expect, it } from 'vitest'
import { parseChatTestResponse } from './routeTest'

describe('parseChatTestResponse', () => {
  it.each([
    ['completions', '{"choices":[{"message":{"content":"hello"}}]}', 'hello'],
    ['messages', '{"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"hello"}]}', 'hello'],
    ['responses', '{"output_text":"hello"}', 'hello'],
    ['gemini', '{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}', 'hello'],
  ])('extracts non-empty text from %s', (endpoint, body, expected) => {
    expect(parseChatTestResponse(endpoint, body)).toEqual({ ok: true, text: expected })
  })

  it('treats an HTTP error as a failed test even if its body contains text', () => {
    expect(parseChatTestResponse('completions', '{"choices":[{"message":{"content":"hello"}}]}', false))
      .toEqual({ ok: false, text: 'hello' })
  })

  it.each([
    ['completions', '{"choices":[{"message":{"content":"  "}}]}'],
    ['messages', '{"content":[{"type":"thinking","thinking":"reasoning only"}]}'],
    ['responses', '{"output_text":""}'],
    ['gemini', '{"candidates":[]}'],
    ['completions', '{"error":{"message":"upstream failed"}}'],
    ['completions', 'not json'],
  ])('rejects missing usable content from %s', (endpoint, body) => {
    expect(parseChatTestResponse(endpoint, body).ok).toBe(false)
  })
})
