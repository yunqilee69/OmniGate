// 最多保留 4 位小数，超出直接截断（不四舍五入）。
export function truncateDecimal(n: number, digits = 4): number {
  if (!isFinite(n) || digits < 0) return 0
  const f = 10 ** digits
  return (n < 0 ? Math.ceil(n * f) : Math.floor(n * f)) / f
}

function formatFixed(n: number, digits = 4): string {
  const t = truncateDecimal(n, digits)
  if (Number.isInteger(t)) return String(t)
  return String(t)
}

// 千/百万/十亿/万亿 数字格式化。<1000 原样（最多 4 位小数），>1000 自动加 K/M/B/T 后缀。
export function formatNumber(n: number): string {
  if (!isFinite(n)) return '0'
  const abs = Math.abs(n)
  if (abs < 1000) return formatFixed(n)
  if (abs < 1_000_000) return formatFixed(n / 1000, 2) + 'K'
  if (abs < 1_000_000_000) return formatFixed(n / 1_000_000, 2) + 'M'
  if (abs < 1_000_000_000_000) return formatFixed(n / 1_000_000_000, 2) + 'B'
  return formatFixed(n / 1_000_000_000_000, 2) + 'T'
}

// 费用：统一美元符号，最多 4 位小数。
export function formatCost(v: number): string {
  if (!isFinite(v) || v === 0) return '$0'
  if (Math.abs(v) < 1) return '$' + formatFixed(v)
  return '$' + formatNumber(v)
}

// 维护操作结果计数：把 {表名: 行数} 拼成"表名 N 条，…"，空对象返回空串
export function formatCounts(counts: Record<string, number> | undefined): string {
  return Object.entries(counts ?? {})
    .map(([k, v]) => `${k} ${v} 条`)
    .join('，')
}
