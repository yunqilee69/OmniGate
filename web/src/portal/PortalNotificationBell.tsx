import { useCallback, useEffect, useState } from 'react'
import { Badge, Drawer, Empty, List, Tooltip } from 'antd'
import { BellOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { portalApi } from './portalApi'

// 与管理台 NotificationBell 同一份通知事实，但门户是只读面：
// 只拉列表与未读数，没有标记已读、删除、全部已读。subject 跳转指向管理台页面，这里也不给。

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

const LEVEL_COLORS: Record<string, string> = {
  info: '#0070f3',
  warning: '#fa8c16',
  error: '#ee0000',
}

const PAGE_SIZE = 20
const POLL_MS = 30000

export default function PortalNotificationBell() {
  const [unread, setUnread] = useState(0)
  const [open, setOpen] = useState(false)
  const [items, setItems] = useState<Notification[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [loading, setLoading] = useState(false)

  const refreshUnread = useCallback(async () => {
    try {
      const r = await portalApi<{ unread: number }>('GET', '/portal/api/notifications/unread-count')
      setUnread(r.unread)
    } catch {
      /* 角标失败静默，不能打断门户浏览 */
    }
  }, [])

  useEffect(() => {
    refreshUnread()
    const t = setInterval(refreshUnread, POLL_MS)
    return () => clearInterval(t)
  }, [refreshUnread])

  const load = useCallback(async (p: number, append: boolean) => {
    setLoading(true)
    try {
      const r = await portalApi<{ total: number; unread: number; items: Notification[] }>(
        'GET',
        `/portal/api/notifications?page=${p}&size=${PAGE_SIZE}`,
      )
      setItems((prev) => (append ? [...prev, ...r.items] : r.items))
      setTotal(r.total)
      setUnread(r.unread)
      setPage(p)
    } catch {
      /* 抽屉内失败保持原列表，避免把管理台的 message 样式引进来 */
    } finally {
      setLoading(false)
    }
  }, [])

  return (
    <span style={{ flexShrink: 0, display: 'flex', alignItems: 'center' }}>
      <Tooltip title="通知">
        <Badge count={unread} size="small" overflowCount={99} offset={[2, -2]}>
          <BellOutlined
            onClick={() => {
              setOpen(true)
              void load(1, false)
            }}
            style={{ fontSize: 16, color: '#4d4d4d', cursor: 'pointer' }}
          />
        </Badge>
      </Tooltip>
      <Drawer
        title={
          <span>
            通知
            {unread > 0 && <span style={{ color: '#8f8f8f', fontSize: 13, fontWeight: 400, marginLeft: 8 }}>{unread} 条未读</span>}
          </span>
        }
        placement="right"
        width={440}
        open={open}
        onClose={() => setOpen(false)}
        styles={{ body: { paddingTop: 12 } }}
      >
        {items.length === 0 && !loading ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无通知" style={{ marginTop: 48 }} />
        ) : (
          <>
            <List
              loading={loading}
              dataSource={items}
              rowKey={(n) => n.id}
              renderItem={(n) => {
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
                      <div style={{ marginTop: 8, color: '#8f8f8f', fontSize: 12 }}>
                        {dayjs(n.created_at * 1000).format('MM-DD HH:mm')}
                      </div>
                    </div>
                  </List.Item>
                )
              }}
            />
            {items.length < total && (
              <div style={{ textAlign: 'center', marginTop: 8 }}>
                <button
                  type="button"
                  onClick={() => void load(page + 1, true)}
                  style={{ border: 'none', background: 'transparent', color: '#4d4d4d', cursor: 'pointer', fontSize: 13 }}
                >
                  加载更多
                </button>
              </div>
            )}
          </>
        )}
      </Drawer>
    </span>
  )
}
