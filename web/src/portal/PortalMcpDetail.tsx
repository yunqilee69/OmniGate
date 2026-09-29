import { useEffect, useState } from 'react'
import { Alert, Button, Descriptions, Drawer, Modal, Space, Table, Tabs, Tag, Typography } from 'antd'
import { CodeBlock } from '../helpers/requestSamples'
import { getPortalKey } from './portalApi'
import { mcpToolCountText, type PlazaItem } from './plaza'
import type { PortalMcpTool } from './types'

function jsonBlock(value: unknown): string {
  return JSON.stringify(value, null, 2)
}

/**
 * 客户端接入配置，不是一次请求的示例。密钥用门户当前持有的原文填好，
 * 复制后即可放进 Claude Code / Cursor 一类客户端的 mcpServers。
 */
function mcpConfig(base: string, route: string, key: string) {
  const url = `${base}/v1/mcp/${encodeURIComponent(route)}`
  return {
    mcpServers: {
      [route]: {
        type: 'http',
        url,
        headers: { Authorization: `Bearer ${key}` },
      },
    },
  }
}

function ToolDetail({ tool, onClose }: { tool: PortalMcpTool | null; onClose: () => void }) {
  return (
    <Drawer
      title={tool?.name ?? '工具'}
      open={!!tool}
      onClose={onClose}
      width={520}
      destroyOnClose
    >
      {tool && (
        <Descriptions column={1} size="small" colon={false} labelStyle={{ width: 72, color: '#8f8f8f' }}>
          <Descriptions.Item label="名称">
            <Typography.Text code copyable={{ text: tool.name }}>
              {tool.name}
            </Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="描述">{tool.description || <span style={{ color: '#8f8f8f' }}>暂无描述</span>}</Descriptions.Item>
          <Descriptions.Item label="Schema">
            {tool.input_schema && Object.keys(tool.input_schema).length > 0 ? (
              <pre
                className="mono"
                style={{
                  margin: 0,
                  width: '100%',
                  background: '#fafafa',
                  border: '1px solid #ebebeb',
                  borderRadius: 8,
                  padding: 12,
                  overflow: 'auto',
                  fontSize: 12,
                  lineHeight: '20px',
                }}
              >
                {jsonBlock(tool.input_schema)}
              </pre>
            ) : (
              <span style={{ color: '#8f8f8f' }}>暂无 schema（清单尚未同步到该工具）</span>
            )}
          </Descriptions.Item>
        </Descriptions>
      )}
    </Drawer>
  )
}

// MCP 路由详情：给的是接入配置和暴露工具，而不是一次 tools/list 的请求示例。
// 工具按列表展示名称、描述，完整 schema 放进单条详情，避免一屏堆满 JSON。
export default function PortalMcpDetail({ item, onClose }: { item: PlazaItem | null; onClose: () => void }) {
  const [tool, setTool] = useState<PortalMcpTool | null>(null)

  useEffect(() => {
    setTool(null)
  }, [item?.key])

  if (!item) return null

  const tools = item.mcpTools ?? []
  const key = getPortalKey() || 'vk-你的虚拟密钥'
  const config = mcpConfig(window.location.origin, item.name, key)

  return (
    <>
      <Modal
        title={
          <Space size={8}>
            <Typography.Text code copyable={{ text: item.name }}>
              {item.name}
            </Typography.Text>
            <Tag style={{ marginInlineEnd: 0 }}>{mcpToolCountText(item)}</Tag>
          </Space>
        }
        open={!!item}
        onCancel={onClose}
        width={760}
        footer={[
          <Button key="close" onClick={onClose}>
            关闭
          </Button>,
        ]}
      >
        {item.remark && (
          <Typography.Paragraph type="secondary" style={{ marginBottom: 16 }}>
            {item.remark}
          </Typography.Paragraph>
        )}

        <div className="eyebrow" style={{ marginBottom: 8 }}>
          配置示例
        </div>
        <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 8 }}>
          把下面这段放进客户端的 MCP 配置（Claude Code、Cursor 等）。地址已填本网关与本路由，凭证是当前密钥。
        </Typography.Paragraph>
        <Tabs
          size="small"
          items={[
            { key: 'json', label: 'JSON', children: <CodeBlock code={jsonBlock(config)} /> },
            {
              key: 'url',
              label: '地址',
              children: (
                <CodeBlock
                  code={[
                    `URL: ${window.location.origin}/v1/mcp/${encodeURIComponent(item.name)}`,
                    `Header: Authorization: Bearer ${key}`,
                    `传输: Streamable HTTP`,
                  ].join('\n')}
                />
              ),
            },
          ]}
        />

        <div className="eyebrow" style={{ margin: '16px 0 8px' }}>
          暴露工具
        </div>
        {tools.length === 0 ? (
          <Alert
            type="info"
            showIcon
            message={item.exposedAll ? '全部工具（清单尚未同步）' : '未暴露任何工具'}
            description={
              item.exposedAll
                ? '管理员还没有探测过这条路由背后的工具，同步后会按名称和描述列在这里。'
                : '这条路由没有放行任何工具。需要使用时请联系管理员调整暴露范围。'
            }
          />
        ) : (
          <Table<PortalMcpTool>
            rowKey="name"
            dataSource={tools}
            size="small"
            pagination={false}
            tableLayout="fixed"
          >
            <Table.Column<PortalMcpTool> title="名称" dataIndex="name" width={220} ellipsis />
            <Table.Column<PortalMcpTool>
              title="描述"
              dataIndex="description"
              ellipsis
              render={(v?: string) => v || <span style={{ color: '#8f8f8f' }}>暂无描述</span>}
            />
            <Table.Column<PortalMcpTool>
              title=""
              width={72}
              render={(_, row) => (
                <Button type="link" size="small" onClick={() => setTool(row)}>
                  详情
                </Button>
              )}
            />
          </Table>
        )}
      </Modal>
      <ToolDetail tool={tool} onClose={() => setTool(null)} />
    </>
  )
}
