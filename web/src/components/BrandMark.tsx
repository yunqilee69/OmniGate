// 品牌标记：1 路请求进入网关节点（O），再分出主路径与备用路径。
export default function BrandMark({ size = 22 }: { size?: number }) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 64 64"
      width={size}
      height={size}
      aria-hidden
      style={{ flexShrink: 0, display: 'block' }}
    >
      <rect width="64" height="64" rx="14" fill="#0b0b0c" />
      <line x1="5" y1="32" x2="18" y2="32" stroke="#fff" strokeWidth="3.5" strokeLinecap="round" />
      <g stroke="#fff" strokeWidth="3.5" fill="none">
        <line x1="34" y1="26" x2="54" y2="12" strokeLinecap="round" />
        <line x1="36.5" y1="32" x2="58" y2="32" strokeLinecap="round" />
        <line x1="34" y1="38" x2="54" y2="52" strokeLinecap="butt" strokeDasharray="4 6" />
      </g>
      <circle cx="28" cy="32" r="8.5" fill="none" stroke="#fff" strokeWidth="3.5" />
    </svg>
  )
}
