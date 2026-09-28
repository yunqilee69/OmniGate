import { useEffect, useState } from 'react'
import { Button, Layout, Menu, Spin, Tooltip } from 'antd'
import {
  DashboardOutlined,
  DatabaseOutlined,
  BranchesOutlined,
  BarChartOutlined,
  FileTextOutlined,
  SettingOutlined,
  LogoutOutlined,
  KeyOutlined,
  MessageOutlined,
  ApiOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
} from '@ant-design/icons'
import { Routes, Route, Navigate, useLocation, Link } from 'react-router-dom'
import { api, clearToken, uiPath } from './api'
import { readLocal, writeLocal } from './utils/storage'
import McpBackends from './pages/McpBackends'
import Dashboard from './pages/Dashboard'
import ConfigCenter from './pages/ConfigCenter'
import RoutesPage from './pages/Routes'
import VirtualKeys from './pages/VirtualKeys'
import Stats from './pages/Stats'
import Playground from './pages/Playground'
import Logs from './pages/Logs'
import LogDetail from './pages/LogDetail'
import Settings from './pages/Settings'
import Login from './pages/Login'
import NotificationBell from './components/NotificationBell'
import UpdateChecker from './components/UpdateChecker'

// title 供侧边栏折叠态作 tooltip：折叠时菜单只留图标，label 是 <Link> 不能被 antd 直接当提示文案用
const items = [
  { key: '/dashboard', icon: <DashboardOutlined />, title: '仪表盘', label: <Link to="/dashboard">仪表盘</Link> },
  { key: '/config', icon: <DatabaseOutlined />, title: '配置中心', label: <Link to="/config">配置中心</Link> },
  { key: '/routes', icon: <BranchesOutlined />, title: '路由', label: <Link to="/routes">路由</Link> },
  { key: '/keys', icon: <KeyOutlined />, title: '虚拟密钥', label: <Link to="/keys">虚拟密钥</Link> },
  { key: '/mcp-backends', icon: <ApiOutlined />, title: 'MCP', label: <Link to="/mcp-backends">MCP</Link> },
  { key: '/playground', icon: <MessageOutlined />, title: '模型测试', label: <Link to="/playground">模型测试</Link> },
  { key: '/stats', icon: <BarChartOutlined />, title: '统计', label: <Link to="/stats">统计</Link> },
  { key: '/logs', icon: <FileTextOutlined />, title: '请求日志', label: <Link to="/logs">请求日志</Link> },
  { key: '/settings', icon: <SettingOutlined />, title: '设置', label: <Link to="/settings">设置</Link> },
]

// 侧边栏折叠态记在本地：刷新或重启浏览器后保持用户选择
const SIDER_COLLAPSED_KEY = 'omnigate_sider_collapsed'

type Gate = 'checking' | 'ok' | 'login'

export default function App() {
  const loc = useLocation()
  const [gate, setGate] = useState<Gate>('checking')
  const [authMode, setAuthMode] = useState<'' | 'open' | 'password'>('')
  const [collapsed, setCollapsed] = useState(() => {
    const stored = readLocal(SIDER_COLLAPSED_KEY)
    // 没存过偏好时按视口宽度给默认值：208px 的侧边栏在窄屏下会把内容挤成一条。
    // 存过就完全听用户的，不因为窗口大小覆盖他的选择。
    return stored === null ? window.innerWidth < 992 : stored === '1'
  })
  const selected = '/' + (loc.pathname.split('/')[1] || 'dashboard')

  const toggleCollapsed = () => {
    const next = !collapsed
    setCollapsed(next)
    writeLocal(SIDER_COLLAPSED_KEY, next ? '1' : '0')
  }

  useEffect(() => {
    api('GET', '/api/health').then(() => setGate('ok')).catch(() => setGate('login'))
  }, [])

  // 免登录模式（未配置 admin 账号密码）下无会话可注销，隐藏退出入口
  useEffect(() => {
    api<{ mode: 'open' | 'password' }>('GET', '/api/auth-info')
      .then((r) => setAuthMode(r.mode))
      .catch(() => setAuthMode(''))
  }, [])

  if (gate === 'checking') {
    return (
      <div style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
        <Spin size="large" />
      </div>
    )
  }

  // 登录页独立渲染(无导航壳);已登录访问 /login 直接进仪表盘
  if (loc.pathname === '/login') {
    return gate === 'ok' ? <Navigate to="/dashboard" replace /> : <Login />
  }
  if (gate === 'login') {
    return <Navigate to="/login" replace />
  }

  const logout = () => {
    api('POST', '/api/logout').catch(() => {})
    clearToken()
    window.location.href = uiPath('/login')
  }

  return (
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
        <Menu
          mode="inline"
          selectedKeys={[selected]}
          items={items}
          className="app-sider-menu"
        />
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
          <UpdateChecker />
          <NotificationBell />
          {authMode === 'password' && (
            // 用 Button 而不是裸图标：裸图标不可聚焦、键盘用户点不到，也没有可读名称
            <Tooltip title="退出登录">
              <Button
                type="text"
                size="small"
                icon={<LogoutOutlined />}
                onClick={logout}
                aria-label="退出登录"
              />
            </Tooltip>
          )}
        </Layout.Header>
        <Layout.Content style={{ padding: 24 }}>
          <Routes>
            <Route path="/" element={<Navigate to="/dashboard" replace />} />
            <Route path="/login" element={<Login />} />
            <Route path="/dashboard" element={<Dashboard />} />
            <Route path="/config" element={<ConfigCenter />} />
            <Route path="/keys" element={<VirtualKeys />} />
            <Route path="/routes" element={<RoutesPage />} />
            <Route path="/playground" element={<Playground />} />
            <Route path="/stats" element={<Stats />} />
            <Route path="/logs" element={<Logs />} />
            <Route path="/logs/:request_id" element={<LogDetail />} />
            <Route path="/settings" element={<Settings />} />
            <Route path="/mcp-backends" element={<McpBackends />} />
          </Routes>
        </Layout.Content>
      </Layout>
    </Layout>
  )
}
