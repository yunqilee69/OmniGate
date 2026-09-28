import { useEffect, useState } from 'react'
import { Alert, Card, Empty, Space, Table, Typography, message } from 'antd'
import { endpointLabel } from '../constants/endpoints'
import { formatCost } from '../utils/format'
import { portalApi } from './portalApi'
import type { PortalDirect, PortalModels as PortalModelsData, PortalPrice, PortalRoute, PortalTarget } from './types'

// 按计费模式展示价格：token=每百万 token 三档单价，per_call=每次调用价。
function priceText(p: PortalPrice): string {
  if (p.billing_mode === 'per_call') {
    return `${formatCost(p.per_call_price)} / 次`
  }
  const parts = [`输入 ${formatCost(p.input_price)}/M`]
  if (p.cached_price > 0) parts.push(`缓存 ${formatCost(p.cached_price)}/M`)
  parts.push(`输出 ${formatCost(p.output_price)}/M`)
  return parts.join(' · ')
}

export default function PortalModels() {
  const [data, setData] = useState<PortalModelsData | null>(null)

  useEffect(() => {
    portalApi<PortalModelsData>('GET', '/portal/api/models')
      .then(setData)
      .catch((e: any) => message.error(e.message))
  }, [])

  const routes = data?.routes ?? []
  const direct = data?.direct ?? []

  return (
    <div>
      {data?.restricted && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          message="本密钥被限定在部分路由"
          description="下表是允许调用的路由。被限定时不能直接使用 provider/model 形式的模型名。"
        />
      )}

      <Card title="可调用的路由">
        {routes.length === 0 ? (
          <Empty description="暂无可调用的路由" image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : (
          <Table<PortalRoute>
            rowKey="id"
            dataSource={routes}
            size="small"
            pagination={false}
            expandable={{
              expandedRowRender: (r) => (
                <Table<PortalTarget>
                  rowKey={(t) => `${t.provider_name}/${t.model_name}`}
                  dataSource={r.targets}
                  size="small"
                  pagination={false}
                  locale={{ emptyText: r.endpoint === 'mcp' ? 'MCP 路由，见下方工具列表' : '未配置目标模型' }}
                >
                  <Table.Column title="提供商/模型" render={(_, t: PortalTarget) => `${t.provider_name}/${t.model_name}`} />
                  <Table.Column title="权重" dataIndex="weight" width={80} />
                  <Table.Column title="类型" dataIndex="type" width={100} />
                  <Table.Column title="计费" render={(_, t: PortalTarget) => priceText(t)} />
                </Table>
              ),
            }}
          >
            <Table.Column title="模型名（请求的 model 字段）" width={240} render={(_, r: PortalRoute) => <Typography.Text code copyable>{r.name}</Typography.Text>} />
            <Table.Column title="类型" dataIndex="endpoint" width={140} render={(v) => endpointLabel(v)} />
            <Table.Column title="说明" dataIndex="remark" ellipsis />
            <Table.Column
              title="目标"
              width={220}
              render={(_, r: PortalRoute) =>
                r.endpoint === 'mcp'
                  ? `${r.mcp_tools?.length ?? 0} 个工具${r.exposed_all ? '（全部）' : ''}`
                  : r.targets.map((t) => `${t.provider_name}/${t.model_name}`).join('、') || '-'
              }
            />
            <Table.Column title="兜底" width={160} render={(_, r: PortalRoute) => r.fallback_model_name || <span style={{ color: '#999' }}>-</span>} />
            <Table.Column
              title="价格"
              width={220}
              render={(_, r: PortalRoute) =>
                r.targets.length === 0 ? (
                  <span style={{ color: '#999' }}>-</span>
                ) : (
                  <Space direction="vertical" size={0}>
                    {r.targets.map((t) => (
                      <span key={`${t.provider_name}/${t.model_name}`} style={{ fontSize: 12 }}>
                        {t.model_name}: {priceText(t)}
                      </span>
                    ))}
                  </Space>
                )
              }
            />
          </Table>
        )}
      </Card>

      {direct.length > 0 && (
        <Card title="可直达的模型（provider/model）" style={{ marginTop: 16 }}>
          <Table<PortalDirect>
            rowKey="id"
            dataSource={direct}
            size="small"
            pagination={{ pageSize: 20, hideOnSinglePage: true }}
          >
            <Table.Column title="模型名（请求的 model 字段）" width={280} render={(_, d: PortalDirect) => <Typography.Text code copyable>{d.id}</Typography.Text>} />
            <Table.Column title="提供商" dataIndex="provider_name" width={180} />
            <Table.Column title="模型" dataIndex="model_name" width={200} />
            <Table.Column title="类型" dataIndex="type" width={100} />
            <Table.Column title="价格" render={(_, d: PortalDirect) => priceText(d)} />
          </Table>
        </Card>
      )}

      <Card style={{ marginTop: 16 }}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          调用方式：把「模型名」作为 OpenAI 兼容请求的 <code>model</code> 字段，请求发往本网关的 <code>/v1</code> 接口，
          用本密钥作 <code>Authorization: Bearer</code> 凭证。价格为每百万 token 或每次调用的计费单价。
        </Typography.Text>
      </Card>
    </div>
  )
}
