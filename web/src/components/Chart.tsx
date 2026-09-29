import { useEffect, useRef } from 'react'
import * as echarts from 'echarts'

export default function Chart({ option, height = 320 }: { option: any; height?: number }) {
  const divRef = useRef<HTMLDivElement>(null)
  const chartRef = useRef<echarts.ECharts>()

  useEffect(() => {
    if (!divRef.current) return
    const el = divRef.current
    chartRef.current = echarts.init(el)
    // 抽屉打开时容器宽度还是 0，只听 window resize 的话图会停在一条挤在左边的轴上。
    // 容器自己的尺寸变化（抽屉滑入、侧栏收起）都要重新量。
    const observer = new ResizeObserver(() => chartRef.current?.resize())
    observer.observe(el)
    return () => {
      observer.disconnect()
      chartRef.current?.dispose()
    }
  }, [])

  useEffect(() => {
    chartRef.current?.setOption(option, true)
  }, [option])

  return <div ref={divRef} style={{ height, width: '100%' }} />
}
