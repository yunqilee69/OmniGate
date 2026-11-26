// 各端点的请求示例生成器：管理台（路由页）与门户（模型广场）共用同一份实现。
// curl / Python 片段与「一键测试」的请求体都从这里取，避免两处各写一份、改一处漏一处。
import { Button, message } from 'antd'
import { ENDPOINT_META } from '../constants/endpoints'

export function endpointPath(ep: string): string {
  return ENDPOINT_META[ep]?.path ?? ENDPOINT_META.completions.path
}

// 路由 → 实际代理路径（mcp 路径含 {route_name} 占位，用别名替换）
export function routePath(route: { name: string; endpoint?: string }): string {
  return endpointPath(route.endpoint || 'completions').replace('{route_name}', route.name)
}

export const VK_KEY = 'vk-你的虚拟密钥'

// 示例请求体（对象形式）。键序即 JSON 输出顺序：model → stream → 端点专有字段。
// maxTokens 只给 chat 类端点用：网关的「一键测试」传一个小值压住输出长度，管理台示例不传、
// 保持原样（messages 端点必须带 max_tokens，故那里有 1024 兜底）。
export function sampleBody(model: string, endpoint: string, stream = false, maxTokens?: number): Record<string, unknown> {
  // mcp 端点是 JSON-RPC（POST /v1/mcp/{route}），不是对话协议：带 model/messages 必被拒。
  if (endpoint === 'mcp') {
    return { jsonrpc: '2.0', id: 1, method: 'tools/list' }
  }
  const body: Record<string, unknown> = { model }
  if (stream) body.stream = true
  if (endpoint === 'messages') {
    body.max_tokens = maxTokens ?? 1024
    body.messages = [{ role: 'user', content: '你好' }]
  } else if (endpoint === 'responses') {
    body.input = '你好'
    if (maxTokens) body.max_output_tokens = maxTokens
  } else if (endpoint === 'gemini') {
    // Gemini 原生 generateContent：流式由路径动作决定，body 不带 stream。
    delete body.stream
    body.contents = [{ role: 'user', parts: [{ text: '你好' }] }]
    if (maxTokens) body.generationConfig = { maxOutputTokens: maxTokens }
  } else if (endpoint === 'tts') {
    body.input = '你好'
    body.voice = 'alloy'
    delete body.stream
  } else if (endpoint === 'embedding') {
    // 向量端点不收 messages：写错的话真实上游直接 400，示例与「一键测试」都会白跑。
    delete body.stream
    body.input = '你好'
  } else if (endpoint === 'rerank') {
    delete body.stream
    body.query = '你好'
    body.documents = ['你好', '世界']
  } else if (endpoint === 'image') {
    delete body.stream
    body.prompt = '一只猫骑摩托车'
    body.size = '1024x1024'
  } else {
    if (maxTokens) body.max_tokens = maxTokens
    body.messages = [{ role: 'user', content: '你好' }]
  }
  return body
}

// 按端点生成示例请求体行（bash 多行美观格式）
function curlBodyLines(model: string, endpoint: string, stream: boolean, maxTokens?: number): string[] {
  if (endpoint === 'mcp') {
    return [`    "jsonrpc": "2.0",`, `    "id": 1,`, `    "method": "tools/list"`]
  }
  const streamLine = stream ? [`    "stream": true,`] : []
  if (endpoint === 'messages') {
    return [
      `    "model": "${model}",`,
      `    "max_tokens": ${maxTokens ?? 1024},`,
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
  if (endpoint === 'gemini') {
    // Gemini 流式由路径 :streamGenerateContent 决定，body 里没有 stream 字段。
    return [
      `    "model": "${model}",`,
      `    "contents": [{"role": "user", "parts": [{"text": "你好"}]}]`,
    ]
  }
  if (endpoint === 'tts') {
    return [
      `    "model": "${model}",`,
      `    "input": "你好",`,
      `    "voice": "alloy"`,
    ]
  }
  if (endpoint === 'embedding') {
    return [`    "model": "${model}",`, `    "input": "你好"`]
  }
  if (endpoint === 'rerank') {
    return [`    "model": "${model}",`, `    "query": "你好",`, `    "documents": ["你好", "世界"]`]
  }
  if (endpoint === 'image') {
    return [`    "model": "${model}",`, `    "prompt": "一只猫骑摩托车",`, `    "size": "1024x1024"`]
  }
  const maxLine = maxTokens ? [`    "max_tokens": ${maxTokens},`] : []
  return [
    `    "model": "${model}",`,
    ...streamLine,
    ...maxLine,
    `    "messages": [{"role": "user", "content": "你好"}]`,
  ]
}

function curlBodyJson(model: string, endpoint: string, stream: boolean, maxTokens?: number): string {
  return JSON.stringify(sampleBody(model, endpoint, stream, maxTokens)).replace(/"/g, '\\"')
}

/** 示例命令里的实际路径：mcp 的 {route_name} 占位要用模型别名替换，否则照抄必 404。 */
function samplePath(model: string, endpoint: string, stream = false): string {
  if (endpoint === 'mcp') return routePath({ name: model, endpoint })
  // Gemini 的流式动作在路径上（:streamGenerateContent），body 无 stream 字段。
  if (endpoint === 'gemini' && stream) return '/v1/gemini:streamGenerateContent'
  return endpointPath(endpoint)
}

export function buildCurl(base: string, model: string, endpoint: string, stream = false, maxTokens?: number): string {
  const path = samplePath(model, endpoint, stream)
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
  lines.push(`  -d '{`, ...curlBodyLines(model, endpoint, stream, maxTokens), `  }'`)
  return lines.join('\n')
}

export function buildCurlCmd(base: string, model: string, endpoint: string, stream = false, maxTokens?: number): string {
  const path = samplePath(model, endpoint, stream)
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
  lines.push(`  -d "${curlBodyJson(model, endpoint, stream, maxTokens)}"`)
  return lines.join('\n')
}

export function buildPython(base: string, model: string, endpoint: string): string {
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
  if (endpoint === 'gemini') {
    return [
      `import requests`,
      ``,
      `# Gemini 原生格式：流式把路径换成 /v1/gemini:streamGenerateContent?alt=sse`,
      `resp = requests.post(`,
      `    "${base}/v1/gemini:generateContent",`,
      `    headers={"Authorization": "Bearer ${VK_KEY}"},`,
      `    json={"model": "${model}", "contents": [{"role": "user", "parts": [{"text": "你好"}]}]},`,
      `)`,
      `print(resp.json()["candidates"][0]["content"]["parts"][0]["text"])`,
    ].join('\n')
  }
  if (endpoint === 'mcp') {
    return [
      `import requests`,
      ``,
      `resp = requests.post(`,
      `    "${base}${routePath({ name: model, endpoint: 'mcp' })}",`,
      `    headers={"Authorization": "Bearer ${VK_KEY}"},`,
      `    json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"},`,
      `)`,
      `print(resp.json()["result"]["tools"])`,
    ].join('\n')
  }
  if (endpoint === 'embedding') {
    return [
      `from openai import OpenAI`,
      ``,
      `client = OpenAI(base_url="${base}/v1", api_key="${VK_KEY}")`,
      ``,
      `resp = client.embeddings.create(`,
      `    model="${model}",`,
      `    input="你好",`,
      `)`,
      `print(len(resp.data[0].embedding))`,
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

export function CodeBlock({ code }: { code: string }) {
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
