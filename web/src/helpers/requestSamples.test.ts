import { describe, expect, it } from 'vitest'
import { sampleBody } from './requestSamples'

describe('sampleBody output limits', () => {
  it('caps Responses output when maxTokens is supplied', () => {
    expect(sampleBody('alpha', 'responses', false, 32)).toMatchObject({ max_output_tokens: 32 })
  })

  it('caps Gemini output when maxTokens is supplied', () => {
    expect(sampleBody('alpha', 'gemini', false, 32)).toMatchObject({
      generationConfig: { maxOutputTokens: 32 },
    })
  })
})
