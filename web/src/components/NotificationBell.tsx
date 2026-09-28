import { useCallback, useEffect, useState } from 'react'
import { Badge, Button, Drawer, Empty, List, Popconfirm, Space, Switch, Tooltip, message } from 'antd'
import { BellOutlined, CheckOutlined, DeleteOutlined, UndoOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { Link } from 'react-router-dom'
import { api } from '../api'

// 与后端 store.Notification 对应。type 是自由字符串（model.disabled / quota.warn …），
// 前端不枚举类型，只按 level 上色，新增事件类型无需改这里。
interface Notification {
  id: number
  type: string
  level: string
  title: string
  body: string
  subject: string
  read_at: number
  created_at: number
}

// 级别配色：与虚拟密钥列表的档位配色同一套（正常蓝 / 预警橙 / 超限红）
const LEVEL_COLORS: Record<string, string> = {
  info: '#0070f3',
  warning: '#fa8c16',
  error: '#ee0000',
}

const PAGE_SIZE = 20
const POLL_MS = 30000

// subjectLink 把事件主体映射到管理台对应页面，便于从通知直接跳到处理现场。
function subjectLink(subject: string): { to: string; label: string } | null {
  const kind = subject.split(':')[0]
  if (kind === 'vk') return { to: '/keys', label: '前往虚拟密钥' }
  if (kind === 'model') return { to: '/routes', label: '查看路由' }
  if (kind === 'channel') return { to: '/settings', label: '前往设置' }
  return null
}

// NotificationBell 顶栏通知中心：铃铛 + 未读角标，点开抽屉查看/标记/删除。
// 契约见 internal/store/notification.go —— 通知是系统产生的事实记录，前端只能读与标记。
export default function NotificationBell() {
  const [unread, setUnread] = useState(0)
  const [open, setOpen] = useState(false)
  const [items, setItems] = useState<Notification[]>([])
  const [total, setTotal] = useState(0)
  const [unreadOnly, setUnreadOnly] = useState(false)
  const [page, setPage] = useState(1)
  const [loading, setLoading] = useState(false)

  // 角标轮询：失败静默，不能让后台的角标刷新弹出错误提示打断用户操作
  const refreshUnread = useCallback(async () => {
    try {
      const r = await api<{ unread: number }>('GET', '/api/notifications/unread-count')
      setUnread(r.unread)
    } catch {
      /* ignore */
    }
  }, [])

  useEffect(() => {
    refreshUnread()
    const t = setInterval(refreshUnread, POLL_MS)
    return () => clearInterval(t)
  }, [refreshUnread])

  const load = useCallback(
    async (p: number, append: boolean, onlyUnread: boolean) => {
      setLoading(true)
      try {
        const r = await api<{ total: number; unread: number; items: Notification[] }>(
          'GET',
          `/api/notifications?page=${p}&size=${PAGE_SIZE}${onlyUnread ? '&unread=1' : ''}`,
        )
        setItems((prev) => (append ? [...prev, ...r.items] : r.items))
        setTotal(r.total)
        setUnread(r.unread)
        setPage(p)
      } catch (e) {
        message.error(e instanceof Error ? e.message : String(e))
      } finally {
        setLoading(false)
      }
    },
    [],
  )

  const openDrawer = () => {
    setOpen(true)
    load(1, false, unreadOnly)
  }

  const toggleUnreadOnly = (v: boolean) => {
    setUnreadOnly(v)
    load(1, false, v)
  }

  const setRead = async (n: Notification, read: boolean) => {
    try {
      await api('POST', `/api/notifications/${n.id}/${read ? 'read' : 'unread'}`)
      const readAt = read ? Math.floor(Date.now() / 1000) : 0
      // 只看未读时，标记已读后该条应从列表消失
      setItems((prev) => (unreadOnly && read ? prev.filter((x) => x.id !== n.id) : prev.map((x) => (x.id === n.id ? { ...x, read_at: readAt } : x))))
      if (unreadOnly && read) setTotal((t) => Math.max(0, t - 1))
      await refreshUnread()
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const remove = async (n: Notification) => {
    try {
      await api('DELETE', `/api/notifications/${n.id}`)
      setItems((prev) => prev.filter((x) => x.id !== n.id))
      setTotal((t) => Math.max(0, t - 1))
      await refreshUnread()
      message.success('已删除')
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const readAll = async () => {
    try {
      const r = await api<{ updated: number }>('POST', '/api/notifications/read-all')
      message.success(r.updated > 0 ? `已标记 ${r.updated} 条为已读` : '没有未读通知')
      await load(1, false, unreadOnly)
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  const clearRead = async () => {
    try {
      const r = await api<{ deleted: number }>('DELETE', '/api/notifications/read')
      message.success(`已清除 ${r.deleted} 条已读通知`)
      await load(1, false, unreadOnly)
    } catch (e) {
      message.error(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <span style={{ flexShrink: 0, display: 'flex', alignItems: 'center' }}>
      <Tooltip title="通知">
        <Badge count={unread} size="small" overflowCount={99} offset={[2, -2]}>
          <BellOutlined
            onClick={openDrawer}
            style={{ fontSize: 16, color: '#4d4d4d', cursor: 'pointer' }}
          />
        </Badge>
      </Tooltip>

      <Drawer
        title={
          <Space size={8}>
            <span>通知</span>
            {unread > 0 && <span style={{ color: '#8f8f8f', fontSize: 13, fontWeight: 400 }}>{unread} 条未读</span>}
          </Space>
        }
        placement="right"
        width={440}
        open={open}
        onClose={() => setOpen(false)}
        styles={{ body: { paddingTop: 12 } }}
        extra={
          <Space size={8}>
            <Button size="small" onClick={readAll} disabled={unread === 0}>
              全部已读
            </Button>
            <Popconfirm title="清除全部已读通知？" okText="清除" cancelText="取消" onConfirm={clearRead}>
              <Button size="small" danger ghost>
                清除已读
              </Button>
            </Popconfirm>
          </Space>
        }
      >
        <div style={{ marginBottom: 12, display: 'flex', alignItems: 'center', gap: 8 }}>
          <Switch size="small" checked={unreadOnly} onChange={toggleUnreadOnly} />
          <span style={{ color: '#4d4d4d', fontSize: 13 }}>只看未读</span>
        </div>

        {items.length === 0 && !loading ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={unreadOnly ? '没有未读通知' : '暂无通知'}
            style={{ marginTop: 48 }}
          />
        ) : (
          <>
            <List
              loading={loading}
              dataSource={items}
              rowKey={(n) => n.id}
              renderItem={(n) => {
                const link = subjectLink(n.subject)
                const unreadItem = n.read_at === 0
                return (
                  <List.Item
                    style={{
                      padding: '12px 12px 12px 10px',
                      borderRadius: 6,
                      background: unreadItem ? '#fafafa' : undefined,
                      borderLeft: `3px solid ${LEVEL_COLORS[n.level] ?? LEVEL_COLORS.info}`,
                      marginBottom: 8,
                      alignItems: 'flex-start',
                    }}
                  >
                    <div style={{ width: '100%' }}>
                      <div style={{ fontWeight: unreadItem ? 600 : 400, color: '#171717', marginBottom: 4 }}>{n.title}</div>
                      {n.body && (
                        <div style={{ color: '#666', fontSize: 13, lineHeight: '20px', whiteSpace: 'pre-wrap' }}>{n.body}</div>
                      )}
                      <div style={{ marginTop: 8, display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                        <span style={{ color: '#8f8f8f', fontSize: 12 }}>
                          {dayjs(n.created_at * 1000).format('MM-DD HH:mm')}
                        </span>
                        {link && (
                          <Link to={link.to} style={{ fontSize: 12 }} onClick={() => setOpen(false)}>
                            {link.label}
                          </Link>
                        )}
                        <Space size={0} style={{ marginLeft: 'auto' }}>
                          <Tooltip title={unreadItem ? '标记已读' : '标记未读'}>
                            <Button
                              type="text"
                              size="small"
                              icon={unreadItem ? <CheckOutlined /> : <UndoOutlined />}
                              onClick={() => setRead(n, unreadItem)}
                            />
                          </Tooltip>
                          <Popconfirm title="删除这条通知？" okText="删除" cancelText="取消" onConfirm={() => remove(n)}>
                            <Button type="text" size="small" danger icon={<DeleteOutlined />} />
                          </Popconfirm>
                        </Space>
                      </div>
                    </div>
                  </List.Item>
                )
              }}
            />
            {items.length < total && (
              <div style={{ textAlign: 'center', marginTop: 8 }}>
                <Button size="small" loading={loading} onClick={() => load(page + 1, true, unreadOnly)}>
                  加载更多
                </Button>
              </div>
            )}
          </>
        )}
      </Drawer>
    </span>
  )
}
