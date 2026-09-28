import { Tooltip } from 'antd'
import StatusTag from '../components/StatusTag'
import type { Item } from '../fixtures/statsFixtures'

type ModelDimRow = Pick<Item, 'dim' | 'unresolved_route'>

/**
 * 「未选中后端」行：provider/model 都是空串，说明请求在选出任何上游模型之前就失败了
 * （该路由当时没有可用后端，或服务重启中断了飞行中的请求），因此不归属任何提供商/模型。
 *
 * provider 与 model 都不可能含 '/'，所以 dim === '/' 恰好等价于二者皆空；后端另外按路由
 * 拆开分组并回传 unresolved_route（路由名），拿到就一并显示，老响应没有该字段也能识别。
 */
export function isUnresolvedModel(item: ModelDimRow): boolean {
  return Boolean(item.unresolved_route) || item.dim === '/'
}

/** 图表坐标轴、下拉选项等纯文本场景的标签。 */
export function modelDimText(item: ModelDimRow): string {
  if (!isUnresolvedModel(item)) return item.dim
  return item.unresolved_route ? `未选中后端 · ${item.unresolved_route}` : '未选中后端'
}

/** 表格 rowKey：未选中后端的行 dim 恒为 '/'，必须带上路由名才唯一。 */
export function modelDimRowKey(item: ModelDimRow): string {
  return isUnresolvedModel(item) ? `unresolved:${item.unresolved_route || item.dim}` : item.dim
}

/** 表格单元格：语义标签 + 路由名，悬停说明这类行没有落点模型的原因。 */
export function ModelDimCell({ item }: { item: ModelDimRow }) {
  if (!isUnresolvedModel(item)) return <>{item.dim}</>
  return (
    <Tooltip title="该请求在选出任何上游模型之前就失败了：路由下当时没有可用后端，或服务重启中断了飞行中的请求。它不属于任何提供商/模型，可到请求日志按错误码进一步定位。">
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, cursor: 'help' }}>
        <StatusTag tone="warn">未选中后端</StatusTag>
        {item.unresolved_route && <span style={{ color: '#8f8f8f' }}>{item.unresolved_route}</span>}
      </span>
    </Tooltip>
  )
}
