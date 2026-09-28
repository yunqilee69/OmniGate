import { useEffect, useState } from 'react'
import { Button, Layout, Menu, Spin, Tooltip, Typography } from 'antd'
import {
  ApiOutlined,
  BranchesOutlined,
  DashboardOutlined,
  FileTextOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
} from '@ant-design/icons'
import { Link, Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { clearPortalKey, getPortalKey, portalApi, portalPath } from './portalApi'
import { readLocal, writeLocal } from '../utils/storage'
import { MeContext } from './PortalContext'
import type { PortalKeyInfo } from './types'
import PortalLogin from './PortalLogin'
import PortalDashboard from './PortalDashboard'
import PortalModels from './PortalModels'
import PortalMcp from './PortalMcp'
import PortalLogs from './PortalLogs'

// title 供侧边栏折叠态作 tooltip：折叠时菜单只留图标，label 是 <Link> 不能被 antd 直接当提示文案用
const items = [
  { key: '/dashboard', icon: <DashboardOutlined />, title: '仪表盘', label: <Link to="/dashboard">仪表盘</Link> },
  { key: '/models', icon: <BranchesOutlined />, title: '模型广场', label: <Link to="/models">模型广场</Link> },
  { key: '/mcp', icon: <ApiOutlined />, title: 'MCP', label: <Link to="/mcp">MCP</Link> },
  { key: '/logs', icon: <FileTextOutlined />, title: '请求日志', label: <Link to="/logs">请求日志</Link> },
]

// 折叠态与管理台分开存：两边布局不同，用户在门户收起菜单不必连带动管理台
const PORTAL_SIDER_COLLAPSED_KEY = 'omnigate_portal_sider_collapsed'

type Gate = 'checking' | 'ok' | 'login'

// 门户外壳：只读侧边栏布局（与管理台同款），无任何写操作入口。密钥有效性由
// /portal/api/me 探测，失效（删除/禁用）即回登录页。
export default function PortalApp() {
  const loc = useLocation()
  const [gate, setGate] = useState<Gate>('checking')
  const [me, setMe] = useState<PortalKeyInfo | null>(null)
  const [collapsed, setCollapsed] = useState(() => {
    const stored = readLocal(PORTAL_SIDER_COLLAPSED_KEY)
    return stored === null ? window.innerWidth < 992 : stored === '1'
  })
  const selected = '/' + (loc.pathname.split('/')[1] || 'dashboard')

  const toggleCollapsed = () => {
    const next = !collapsed
    setCollapsed(next)
    writeLocal(PORTAL_SIDER_COLLAPSED_KEY, next ? '1' : '0')
  }

  useEffect(() => {
    document.title = 'OmniGate'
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

  return (
    <MeContext.Provider value={{ me, reload }}>
      <Layout style={{ minHeight: '100vh' }}>
        <Layout.Sider
          className="app-sider"
          theme="light"
          width={208}
          collapsedWidth={56}
          collapsed={collapsed}
          collapsible
          trigger={null}
          // 视口变窄时自动收到图标栏；变宽不自动展开，避免覆盖用户手动的选择
          breakpoint="lg"
          onBreakpoint={(broken) => {
            if (broken) setCollapsed(true)
          }}
          style={{
            position: 'sticky',
            top: 0,
            height: '100vh',
            borderRight: '1px solid #ebebeb',
          }}
        >
          <div className="app-sider-brand">
            <div style={{ width: 10, height: 10, borderRadius: 2, background: '#171717', flexShrink: 0 }} />
            {!collapsed && <span className="section-title">OmniGate</span>}
          </div>
          <Menu mode="inline" selectedKeys={[selected]} items={items} className="app-sider-menu" />
          <div className="app-sider-footer">
            {/* 折叠开关只留图标：文案改由 Tooltip 承载，两种状态下按钮宽度一致 */}
            <Tooltip title={collapsed ? '展开菜单' : '收起菜单'} placement="right">
              <Button
                type="text"
                block
                icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
                onClick={toggleCollapsed}
                aria-label={collapsed ? '展开菜单' : '收起菜单'}
              />
            </Tooltip>
          </div>
        </Layout.Sider>
        <Layout>
          <Layout.Header
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'flex-end',
              gap: 24,
              padding: '0 24px',
              borderBottom: '1px solid #ebebeb',
              position: 'sticky',
              top: 0,
              zIndex: 100,
            }}
          >
            <Typography.Text type="secondary">{me?.name}</Typography.Text>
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
              <Route path="/mcp" element={<PortalMcp />} />
              {/* 密钥信息已并入仪表盘，旧链接重定向过去，避免书签 404 */}
              <Route path="/key" element={<Navigate to="/dashboard" replace />} />
              <Route path="/logs" element={<PortalLogs />} />
            </Routes>
          </Layout.Content>
        </Layout>
      </Layout>
    </MeContext.Provider>
  )
}
