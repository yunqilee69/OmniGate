import { Button, Card, Descriptions, Progress, Space, Tag, Tooltip, Typography } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { formatCost } from '../utils/format'
import { useMe } from './PortalContext'

const ALERT_COLORS = ['#0070f3', '#fa8c16', '#ee0000']

const fmtTime = (ts: number) =>
  ts > 0
    ? new Date(ts * 1000).toLocaleString('zh-CN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      })
    : '从未使用'

// 密钥自身信息（只读）：名称、脱敏密钥、状态、限流、配额进度与告警档位、允许路由、时间。
export default function PortalKeyInfo() {
  const { me, reload } = useMe()

  return (
    <Card
      title="密钥信息"
      extra={<Button size="small" icon={<ReloadOutlined />} onClick={reload}>刷新</Button>}
    >
      {!me ? (
        <Typography.Text type="secondary">加载中…</Typography.Text>
      ) : (
        <Descriptions column={2} bordered size="middle">
          <Descriptions.Item label="名称">{me.name}</Descriptions.Item>
          <Descriptions.Item label="状态">
            <Tag color={me.status === 'active' ? 'green' : 'default'} style={{ marginInlineEnd: 0 }}>
              {me.status === 'active' ? '启用' : '已禁用'}
            </Tag>
          </Descriptions.Item>
          <Descriptions.Item label="密钥">
            <Typography.Text code>{me.key_value}</Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="RPM 限制">
            {me.rpm_limit > 0 ? `${me.rpm_limit} 请求/分钟` : <span style={{ color: '#999' }}>无限制</span>}
          </Descriptions.Item>
          <Descriptions.Item label="配额">
            {me.total_budget > 0 ? (
              <Space direction="vertical" size={0} style={{ width: 260 }}>
                <Space size={8}>
                  <span>{formatCost(me.used_usd)} / {formatCost(me.total_budget)}</span>
                  {me.alert_level === 2 && <Tag color="red" style={{ marginInlineEnd: 0 }}>已超限</Tag>}
                  {me.alert_level === 1 && <Tag color="orange" style={{ marginInlineEnd: 0 }}>预警</Tag>}
                </Space>
                <Progress
                  percent={Math.min(100, Number(((me.used_usd / me.total_budget) * 100).toFixed(1)))}
                  size="small"
                  strokeColor={ALERT_COLORS[me.alert_level] ?? ALERT_COLORS[0]}
                  showInfo={false}
                  style={{ marginBottom: 0 }}
                />
                <span style={{ fontSize: 11, color: '#666' }}>预警阈值 ≥{me.effective_warn_pct ?? 80}%</span>
              </Space>
            ) : (
              <span style={{ color: '#999' }}>无限制</span>
            )}
          </Descriptions.Item>
          <Descriptions.Item label="累计请求">{me.total_requests || 0} 次</Descriptions.Item>
          <Descriptions.Item label="允许的路由" span={2}>
            {me.allowed_routes_invalid ? (
              <Tooltip title="密钥的路由白名单存储值无法解析，实际调用会被拒绝。请联系管理员重新设置。">
                <Tag color="error">配置异常</Tag>
              </Tooltip>
            ) : me.allowed_routes && me.allowed_routes.length > 0 ? (
              <Space size={[0, 4]} wrap>
                {me.allowed_routes.map((n) => (
                  <Tag key={n}>{n}</Tag>
                ))}
              </Space>
            ) : (
              <span style={{ color: '#999' }}>全部路由</span>
            )}
          </Descriptions.Item>
          <Descriptions.Item label="创建时间">{fmtTime(me.created_at)}</Descriptions.Item>
          <Descriptions.Item label="最近使用">{fmtTime(me.last_used_at)}</Descriptions.Item>
        </Descriptions>
      )}
    </Card>
  )
}
