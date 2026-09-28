import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Card, Col, Empty, Row, Spin, Typography, message } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import ModelCard from './PlazaCard'
import PortalModelDetail from './PortalModelDetail'
import { portalApi } from './portalApi'
import { toPlazaItems, type PlazaItem } from './plaza'
import type { PortalModels as PortalModelsData } from './types'

// MCP 页：把该密钥可调用的 MCP 路由单独列出来。与管理台「MCP」页不同，这里给的是调用侧
// 视角——路由名（即 /v1/mcp/{name} 的路径段）、能调哪些工具、curl 与一键测试；后端地址与
// 密钥仍然不外发。卡片与详情弹窗复用模型广场那一套，只是把端点类型过滤成 mcp。
export default function PortalMcp() {
  const [data, setData] = useState<PortalModelsData | null>(null)
  const [loading, setLoading] = useState(true)
  const [selected, setSelected] = useState<PlazaItem | null>(null)

  const load = () => {
    setLoading(true)
    portalApi<PortalModelsData>('GET', '/portal/api/models')
      .then(setData)
      .catch((e: any) => message.error(e.message))
      .finally(() => setLoading(false))
  }
  useEffect(load, [])

  const items = useMemo(() => toPlazaItems(data).filter((it) => it.endpoint === 'mcp'), [data])
  const toolCount = items.reduce((a, it) => a + (it.mcpTools?.length ?? 0), 0)

  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'flex-end', justifyContent: 'space-between', gap: 16, marginBottom: 16 }}>
        <div>
          <Typography.Title level={4} style={{ margin: 0 }}>
            MCP
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            本密钥可调用 {items.length} 条 MCP 路由、共 {toolCount} 个工具。请求按 JSON-RPC 2.0 发往{' '}
            <code>/v1/mcp/{'{路由名}'}</code>，用本密钥作 <code>Authorization: Bearer</code> 凭证。
          </Typography.Text>
        </div>
        <Button icon={<ReloadOutlined />} loading={loading} onClick={load}>
          刷新
        </Button>
      </div>

      {data?.restricted && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          message="本密钥被限定在部分路由"
          description="这里只列出允许调用的 MCP 路由。"
        />
      )}

      <Spin spinning={loading}>
        {items.length === 0 ? (
          <Card>
            <Empty
              description={
                <span>
                  暂无可调用的 MCP 路由
                  <br />
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    MCP 路由由管理员在管理台创建（端点类型选 MCP 并绑定 MCP 后端），配置好后会出现在这里。
                  </Typography.Text>
                </span>
              }
              image={Empty.PRESENTED_IMAGE_SIMPLE}
            />
          </Card>
        ) : (
          <Row gutter={[16, 16]}>
            {items.map((it) => (
              <Col key={it.key} xs={24} sm={12} xl={8} xxl={6}>
                <ModelCard item={it} onOpen={() => setSelected(it)} />
              </Col>
            ))}
          </Row>
        )}
      </Spin>

      <PortalModelDetail item={selected} onClose={() => setSelected(null)} />
    </div>
  )
}
