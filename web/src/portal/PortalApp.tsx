import { useEffect, useState } from 'react'
import { Button, ConfigProvider, Layout, Menu, Spin, Tooltip, Typography } from 'antd'
import {
  BranchesOutlined,
  DashboardOutlined,
  FileTextOutlined,
  KeyOutlined,
  LogoutOutlined,
} from '@ant-design/icons'
import { Link, Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { portalMenuTheme } from '../theme'
import { clearPortalKey, getPortalKey, portalApi, portalPath } from './portalApi'
import { MeContext } from './PortalContext'
import type { PortalKeyInfo } from './types'
import PortalLogin from './PortalLogin'
import PortalDashboard from './PortalDashboard'
import PortalModels from './PortalModels'
import PortalKeyInfoPage from './PortalKeyInfo'
import PortalLogs from './PortalLogs'

const items = [
  { key: '/dashboard', icon: <DashboardOutlined />, label: <Link to="/dashboard">用量仪表盘</Link> },
  { key: '/models', icon: <BranchesOutlined />, label: <Link to="/models">模型与路由</Link> },
  { key: '/key', icon: <KeyOutlined />, label: <Link to="/key">密钥信息</Link> },
  { key: '/logs', icon: <FileTextOutlined />, label: <Link to="/logs">请求日志</Link> },
]

type Gate = 'checking' | 'ok' | 'login'

// 门户外壳：无管理台侧边栏与任何写操作入口。密钥有效性由 /portal/api/me 探测，
// 失效（删除/禁用）即回登录页。
export default function PortalApp() {
  const loc = useLocation()
  const [gate, setGate] = useState<Gate>('checking')
  const [me, setMe] = useState<PortalKeyInfo | null>(null)

  useEffect(() => {
    document.title = 'OmniGate 密钥门户'
  }, [])

  const reload = () => {
    portalApi<PortalKeyInfo>('GET', '/portal/api/me').then(setMe).catch(() => {})
  }

  useEffect(() => {
    if (!getPortalKey()) {
      setGate('login')
      return
    }
    portalApi<PortalKeyInfo>('GET', '/portal/api/me')
      .then((r) => {
        setMe(r)
        setGate('ok')
      })
      .catch(() => setGate('login'))
  }, [])

  if (loc.pathname === '/login') {
    return <PortalLogin />
  }
  if (gate === 'checking') {
    return (
      <div style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
        <Spin size="large" />
      </div>
    )
  }
  if (gate === 'login') {
    return <Navigate to="/login" replace />
  }

  const logout = () => {
    clearPortalKey()
    window.location.href = portalPath('/login')
  }
  const selected = '/' + (loc.pathname.split('/')[1] || 'dashboard')

  return (
    <MeContext.Provider value={{ me, reload }}>
      <Layout style={{ minHeight: '100vh' }}>
        <Layout.Header
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 24,
            padding: '0 24px',
            borderBottom: '1px solid #ebebeb',
            position: 'sticky',
            top: 0,
            zIndex: 100,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
            <div style={{ width: 10, height: 10, borderRadius: 2, background: '#171717' }} />
            <Typography.Text strong>OmniGate 密钥门户</Typography.Text>
          </div>
          {/* 全局主题里的 Menu token 是按管理台 inline 侧边栏调的，横向菜单要另说一套
              （见 theme.ts 的 portalMenuTheme）：就近包一层 ConfigProvider，不动全局。 */}
          <ConfigProvider theme={portalMenuTheme}>
            <Menu
              mode="horizontal"
              selectedKeys={[selected]}
              items={items}
              style={{ flex: 1, minWidth: 0, borderBottom: 'none' }}
            />
          </ConfigProvider>
          <Typography.Text type="secondary" style={{ flexShrink: 0 }}>
            {me?.name}
          </Typography.Text>
          <Tooltip title="退出登录">
            <Button
              type="text"
              size="small"
              icon={<LogoutOutlined />}
              onClick={logout}
              aria-label="退出登录"
            />
          </Tooltip>
        </Layout.Header>
        <Layout.Content style={{ padding: 24 }}>
          <Routes>
            <Route path="/" element={<Navigate to="/dashboard" replace />} />
            <Route path="/dashboard" element={<PortalDashboard />} />
            <Route path="/models" element={<PortalModels />} />
            <Route path="/key" element={<PortalKeyInfoPage />} />
            <Route path="/logs" element={<PortalLogs />} />
          </Routes>
        </Layout.Content>
      </Layout>
    </MeContext.Provider>
  )
}
