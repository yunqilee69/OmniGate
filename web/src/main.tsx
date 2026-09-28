import React from 'react'
import ReactDOM from 'react-dom/client'
import { BrowserRouter } from 'react-router-dom'
import { ConfigProvider } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'
import './index.css'
import App from './App'
import PortalApp from './portal/PortalApp'
import { geistTheme } from './theme'

dayjs.locale('zh-cn')

// 密钥门户（终端用户）与管理台（管理员）共用同一份构建产物，按路径分流：
// /portal* 走只读门户，其余（/manage*）走管理台。两套认证互不相通。
const path = window.location.pathname
const isPortal = path === '/portal' || path.startsWith('/portal/')

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <BrowserRouter basename={isPortal ? '/portal' : '/manage'}>
      <ConfigProvider locale={zhCN} theme={geistTheme}>
        {isPortal ? <PortalApp /> : <App />}
      </ConfigProvider>
    </BrowserRouter>
  </React.StrictMode>,
)
