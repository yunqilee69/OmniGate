// 模型广场与 MCP 页共用的卡片：两处列的都是「本密钥能调用的东西」，只是过滤出来的
// 端点类型不同（广场全都要，MCP 页只看 endpoint=mcp），卡片形态保持一致。
import { Button, Card, Tag, Tooltip, Typography } from 'antd'
import { endpointLabel } from '../constants/endpoints'
import { routePath } from '../helpers/requestSamples'
import { formatNumber } from '../utils/format'
import { avatarColor, mcpToolCountText, priceText, statusLabel, type PlazaItem } from './plaza'
import StatusTag from '../components/StatusTag'

/** 卡面最多平铺几个工具名，其余折成 +N：卡片是概览，完整清单在详情弹窗里。 */
const MAX_TOOL_TAGS = 4

export function ProviderAvatar({ name, size = 20 }: { name: string; size?: number }) {
  return (
    <span
      style={{
        display: 'inline-flex',
        width: size,
        height: size,
        borderRadius: 6,
        background: avatarColor(name),
        color: '#fff',
        fontSize: Math.round(size * 0.55),
        alignItems: 'center',
        justifyContent: 'center',
        flexShrink: 0,
      }}
    >
      {name.slice(0, 1).toUpperCase()}
    </span>
  )
}

/** 模型卡片：名称 + 价格 + 说明 + 底部端点/用量，整卡可点开详情。 */
export default function ModelCard({ item, onOpen }: { item: PlazaItem; onOpen: () => void }) {
  const u = item.usage
  const tools = item.mcpTools ?? []
  return (
    <Card
      hoverable
      onClick={onOpen}
      styles={{ body: { padding: 16, height: '100%', display: 'flex', flexDirection: 'column' } }}
      style={{ height: '100%' }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 10 }}>
        <ProviderAvatar name={item.providers[0] ?? item.name} />
        <Typography.Text strong style={{ flex: 1, minWidth: 0 }} ellipsis>
          {item.name}
        </Typography.Text>
        <Tag style={{ marginInlineEnd: 0 }} color={item.kind === 'route' ? 'blue' : undefined}>
          {item.kind === 'route' ? '路由' : '模型'}
        </Tag>
        {item.endpoint !== 'mcp' && (
          <Tooltip title="由绑定密钥的熔断状态派生，只读">
            <span>
              <StatusTag tone={item.status === 'active' ? 'ok' : item.status === 'cooldown' ? 'warn' : 'error'}>
                {statusLabel(item.status)}
              </StatusTag>
            </span>
          </Tooltip>
        )}
      </div>

      <div style={{ fontSize: 13, color: '#171717', marginBottom: 8 }}>
        {item.endpoint === 'mcp' ? (
          <span style={{ color: '#8f8f8f' }}>MCP 工具聚合 · {mcpToolCountText(item)}</span>
        ) : (
          <>
            {priceText(item.price)}
            {item.price.weighted && (
              <Tooltip title="该路由有多个目标模型，价格按各目标流量权重加权平均；详情里可见每个目标的占比">
                <span style={{ fontSize: 12, color: '#8f8f8f', marginLeft: 6 }}>加权</span>
              </Tooltip>
            )}
          </>
        )}
      </div>

      {tools.length > 0 && (
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4, marginBottom: 8 }}>
          {tools.slice(0, MAX_TOOL_TAGS).map((t) => (
            <Tag key={t.name} style={{ marginInlineEnd: 0 }}>
              {t.name}
            </Tag>
          ))}
          {tools.length > MAX_TOOL_TAGS && <Tag style={{ marginInlineEnd: 0 }}>+{tools.length - MAX_TOOL_TAGS}</Tag>}
        </div>
      )}

      <div style={{ fontSize: 12, color: '#8f8f8f', marginBottom: 12, minHeight: 32 }}>
        {item.remark || '暂无描述'}
      </div>

      <div style={{ marginTop: 'auto', borderTop: '1px solid #f2f2f2', paddingTop: 10, display: 'flex', alignItems: 'center', gap: 8 }}>
        <Tag style={{ marginInlineEnd: 0 }}>{endpointLabel(item.endpoint)}</Tag>
        <span style={{ fontSize: 12, color: '#8f8f8f', flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
          {u && u.total > 0
            ? `${formatNumber(u.total)} 次调用${u.avg_latency_ms > 0 ? ` · ${Math.round(u.avg_latency_ms)}ms` : ''}`
            : // MCP 路由没有物理模型，「N 个提供商」会恒显示 0；给出实际调用路径更有用
              item.endpoint === 'mcp'
              ? routePath({ name: item.name, endpoint: 'mcp' })
              : `${item.providers.length} 个提供商`}
        </span>
        <Button
          type="text"
          size="small"
          onClick={(e) => {
            // 卡面本身也开详情，这里只是更显式的入口；不 stopPropagation 会触发两次
            e.stopPropagation()
            onOpen()
          }}
        >
          详情
        </Button>
      </div>
    </Card>
  )
}
