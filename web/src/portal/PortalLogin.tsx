import { useEffect, useState } from 'react'
import { Button, Card, Input, Typography, message } from 'antd'
import { clearPortalKey, portalApi, portalPath, setPortalKey } from './portalApi'
import type { PortalKeyInfo } from './types'

// 登录即校验虚拟密钥：能取到 /portal/api/me 才算有效。密钥原文存本地，后续请求以 Bearer 携带。
export default function PortalLogin() {
  const [key, setKey] = useState('')
  const [loading, setLoading] = useState(false)

  useEffect(() => {
    document.title = '登录 · OmniGate'
  }, [])

  const submit = async () => {
    const v = key.trim()
    if (!v) {
      message.warning('请输入虚拟密钥')
      return
    }
    setLoading(true)
    try {
      setPortalKey(v)
      await portalApi<PortalKeyInfo>('GET', '/portal/api/me')
      // 整页跳转，让门户外壳重新探测会话
      window.location.href = portalPath('/dashboard')
    } catch (e: any) {
      clearPortalKey()
      message.error(`登录失败:${e.message}`)
    } finally {
      setLoading(false)
    }
  }

  return (
    <div style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center', background: '#fafafa' }}>
      <Card style={{ width: 400 }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginBottom: 24 }}>
          <div style={{ width: 10, height: 10, borderRadius: 2, background: '#171717' }} />
          <span className="page-title" style={{ fontSize: 18 }}>OmniGate</span>
        </div>
        {/* 密钥即凭证，不能明文上屏；同时给个可见性切换，方便核对粘贴进去的值 */}
        <Input.Password
          placeholder="虚拟密钥（vk-...）"
          value={key}
          onChange={(e) => setKey(e.target.value)}
          onPressEnter={submit}
          size="large"
          autoFocus
        />
        <div style={{ color: '#8f8f8f', fontSize: 12, marginTop: 8 }}>
          密钥由管理员分发。登录后仅可查看该密钥自己的用量、可用模型、配额与请求日志，不能修改任何配置。
        </div>
        <Button type="primary" block size="large" style={{ marginTop: 16 }} loading={loading} onClick={submit}>
          登录
        </Button>
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 16 }}>
          管理员请访问 <a href="/manage/">管理台</a>
        </Typography.Text>
      </Card>
    </div>
  )
}
