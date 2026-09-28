import { useEffect, useState } from 'react'
import { Space, Table, Select, Button, Typography, message } from 'antd'
import dayjs from 'dayjs'
import StatusTag from '../components/StatusTag'
import { endpointLabel } from '../constants/endpoints'
import { formatCost } from '../utils/format'
import { portalApi } from './portalApi'
import type { PortalLog } from './types'

const statusTag = (s: string) => {
  if (s === 'success') return <StatusTag tone="ok">成功</StatusTag>
  if (s === 'client_error') return <StatusTag tone="mute">客户端错误</StatusTag>
  if (s === 'cooldown') return <StatusTag tone="warn">冷却</StatusTag>
  return <StatusTag tone="error">错误</StatusTag>
}

// 该密钥自己的请求日志（只读，仅元数据）。无上游密钥列、无内容捕获入口。
export default function PortalLogs() {
  const [items, setItems] = useState<PortalLog[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [status, setStatus] = useState<string | undefined>()

  // 固定窗口「最近 7 天（含今天）」，与窗口起止一起发送；每次 load 现算，刷新即覆盖最新日志。
  const load = async (p = page) => {
    const [start, end] = [dayjs().subtract(6, 'day'), dayjs()]
    const q = new URLSearchParams({
      from: String(start.startOf('day').unix()),
      to: String(end.endOf('day').unix()),
      page: String(p),
      size: '50',
    })
    if (status) q.set('status', status)
    try {
      const res = await portalApi<{ total: number; items: PortalLog[] }>('GET', `/portal/api/logs?${q.toString()}`)
      setItems(res.items)
      setTotal(res.total)
    } catch (e: any) {
      message.error(e.message)
    }
  }
  useEffect(() => { setPage(1); load(1) }, [status])

  return (
    <div>
      <Space style={{ marginBottom: 16 }}>
        <Select
          allowClear
          placeholder="状态"
          style={{ width: 150 }}
          value={status}
          onChange={setStatus}
          options={[
            { value: 'success', label: '成功' },
            { value: 'error', label: '错误' },
            { value: 'client_error', label: '客户端错误' },
          ]}
        />
        <Typography.Text type="secondary">最近 7 天</Typography.Text>
        <Button onClick={() => load()}>刷新</Button>
      </Space>
      <Table<PortalLog>
        rowKey="id"
        dataSource={items}
        size="small"
        tableLayout="fixed"
        scroll={{ x: 1400 }}
        rowClassName={(l) => (l.status === 'error' ? 'log-row-error' : '')}
        expandable={{
          rowExpandable: (l) => !!l.error_body,
          expandedRowRender: (l) => (
            <pre style={{ margin: 0, whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12 }}>{l.error_body}</pre>
          ),
        }}
        pagination={{
          current: page,
          total,
          pageSize: 50,
          onChange: (p) => { setPage(p); load(p) },
          showTotal: (t) => `共 ${t} 条`,
        }}
      >
        <Table.Column title="时间" dataIndex="created_at" width={150} fixed="left" render={(v) => dayjs(v * 1000).format('MM-DD HH:mm:ss')} />
        <Table.Column title="路由" dataIndex="route" width={110} render={(v) => <code>{v}</code>} />
        <Table.Column title="类型" dataIndex="endpoint" width={110} render={(v) => endpointLabel(v)} />
        <Table.Column title="提供商/模型" dataIndex="model" width={200} ellipsis render={(_, l) => (l.provider ? `${l.provider}/${l.model}` : l.model)} />
        <Table.Column title="状态" dataIndex="status" width={100} render={(_, l) => statusTag(l.status)} />
        <Table.Column title="错误码" dataIndex="error_code" width={110} />
        <Table.Column
          title="Tokens"
          width={88}
          render={(_, l) => (
            <div style={{ lineHeight: '18px', color: '#666' }}>
              <div>↑ {l.prompt_tokens}</div>
              <div>↓ {l.completion_tokens}</div>
            </div>
          )}
        />
        <Table.Column
          title="首字/总耗时"
          width={120}
          render={(_, l) => (
            <div style={{ lineHeight: '18px', color: '#666' }}>
              <div>{l.ttft_ms}ms</div>
              <div style={{ color: '#8f8f8f' }}>{l.total_ms}ms</div>
            </div>
          )}
        />
        <Table.Column title="速度" width={118} render={(_, l) => (l.tps > 0 ? <code style={{ whiteSpace: 'nowrap' }}>{l.tps.toFixed(1)} tok/s</code> : <span style={{ color: '#8f8f8f' }}>-</span>)} />
        <Table.Column title="费用" dataIndex="cost" width={90} render={(v) => formatCost(Number(v))} />
        <Table.Column title="重试" dataIndex="retries" width={60} />
      </Table>
    </div>
  )
}
