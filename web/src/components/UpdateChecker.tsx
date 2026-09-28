import { useCallback, useEffect, useState } from 'react'
import { Alert, Badge, Button, Descriptions, Modal, Space, Tooltip, Typography, message } from 'antd'
import { CloudDownloadOutlined } from '@ant-design/icons'
import XMarkdown from '@ant-design/x-markdown'
import dayjs from 'dayjs'
import { api } from '../api'

// 与后端 update.Info 对应（internal/update/update.go）。
interface VersionInfo {
  current: string
  commit: string
  build_date: string
  latest: string
  published_at: string
  notes: string
  release_url: string
  update_available: boolean
  checked_at: number
  from_cache: boolean
  error?: string
  install_kind: string
  can_apply: boolean
  apply_hint?: string
  auto_restart: boolean
}

interface ApplyResult {
  updated: boolean
  version: string
  restarting: boolean
  message: string
}

const RESTART_POLL_MS = 1000
const RESTART_TIMEOUT_MS = 90000

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

const stripV = (v: string) => (v.startsWith('v') || v.startsWith('V') ? v.slice(1) : v)

// updateError 把后端的错误串整理成"一句话 + 排查提示"。
const UPDATE_ERROR_HINT =
  '若本机无法访问 GitHub（网络受限、代理未配置或仓库私有），可在设置里关闭自动检查以免每次进页面都失败；手动更新见 GitHub Releases 页面。'

// UpdateChecker 顶栏版本区：显示当前版本，有新版本时打红点；点开可查看最新版本、
// 更新说明，并一键重新安装部署或跳到 GitHub 发布页。
//
// 「一键更新」在后端做真事（下载归档 → 校验 sha256 → 替换可执行文件，npm 安装则走
// npm 全局升级），因此按钮只在后端声明 can_apply 时出现，Windows 等做不到的场景
// 改为展示后端给出的替代方案文案。
export default function UpdateChecker() {
  const [info, setInfo] = useState<VersionInfo | null>(null)
  const [open, setOpen] = useState(false)
  const [checking, setChecking] = useState(false)
  const [applying, setApplying] = useState(false)
  const [restarting, setRestarting] = useState(false)

  const check = useCallback(async (force: boolean) => {
    setChecking(true)
    try {
      // 不带 force 时服务端走 1 小时缓存，并受 update.auto_check 开关约束
      const r = await api<VersionInfo>('GET', `/api/version${force ? '?force=1' : ''}`)
      setInfo(r)
      if (force) {
        if (r.error) message.warning(r.error, 6)
        else if (r.update_available) message.success(`发现新版本 ${r.latest}`)
        else message.success('已是最新版本')
      }
      return r
    } catch (e) {
      if (force) message.error(e instanceof Error ? e.message : String(e))
      return null
    } finally {
      setChecking(false)
    }
  }, [])

  // 进入页面即查一次：服务端有缓存，重复刷新不会反复打 GitHub
  useEffect(() => { void check(false) }, [check])

  // 重启后探测服务是否回来。刻意不用 api()：服务重启会让进程内会话失效，
  // /api/health 会回 401，而 api() 遇到 401 会清 token 并整页跳登录（返回永不 settle 的
  // Promise），把「等待重启」变成「被弹回登录页」。这里只要拿到任何 HTTP 响应就说明
  // 服务已起来——401 也算——再整页刷新加载新前端资源。
  const waitForRestart = async () => {
    setRestarting(true)
    const deadline = Date.now() + RESTART_TIMEOUT_MS
    while (Date.now() < deadline) {
      await sleep(RESTART_POLL_MS)
      try {
        await fetch('/api/health', { method: 'GET' })
        window.location.reload()
        return
      } catch {
        /* 还没起来（网络错误），继续等 */
      }
    }
    setRestarting(false)
    message.warning('服务未在 90 秒内恢复，请查看日志或手动执行 omnigate start', 10)
  }

  const apply = () => {
    Modal.confirm({
      title: `确认更新到 ${info?.latest ?? '最新版本'}？`,
      width: 480,
      content: (
        <div style={{ color: '#4d4d4d', lineHeight: '22px' }}>
          将下载新版本、校验 sha256 后替换当前程序
          {info?.auto_restart ? '，随后自动重启服务（页面会短暂中断）' : '；重启服务后新版本才生效'}。
          <br />
          更新不会改动数据库与配置，旧版本会备份为同名 <code>.bak</code> 文件。
        </div>
      ),
      okText: '立即更新',
      cancelText: '取消',
      onOk: async () => {
        setApplying(true)
        try {
          const res = await api<ApplyResult>('POST', '/api/update/apply')
          message.success(res.message, 8)
          setOpen(false)
          if (res.restarting) {
            await waitForRestart()
          } else {
            void check(false)
          }
        } catch (e) {
          message.error(e instanceof Error ? e.message : String(e), 8)
        } finally {
          setApplying(false)
        }
      },
    })
  }

  const updateReady = !!info?.update_available
  const canApply = !!info?.can_apply
  const tip = !info
    ? '检查更新'
    : updateReady
      ? `发现新版本 ${info.latest}（当前 ${info.current}）`
      : info.error
        ? '检查更新失败，点此查看详情'
        : !info.latest
          // 尚未拿到目标版本（自动检查关闭或还没查过）：不能断言"已是最新"
          ? '检查更新'
          : canApply
            // dev 等不可比的本地版本：拿不到"谁更新"，但有可安装的发布版
            ? `当前为开发构建（${info.current}），最新发布 ${info.latest}，点此可安装发布版`
            : `当前 v${info.current}，已是最新版本`

  return (
    <>
      <Tooltip title={tip}>
        <Space
          size={6}
          onClick={() => setOpen(true)}
          style={{ cursor: 'pointer', flexShrink: 0, lineHeight: 1 }}
        >
          <span style={{ color: '#8f8f8f', fontSize: 12 }}>v{info?.current ?? '…'}</span>
          {updateReady && info?.latest && (
            <span style={{ color: '#ee0000', fontSize: 12 }}>→ v{stripV(info.latest)}</span>
          )}
          <Badge dot={updateReady} color="#ee0000" offset={[-1, 2]}>
            <CloudDownloadOutlined
              style={{ fontSize: 16, color: updateReady ? '#ee0000' : '#4d4d4d' }}
            />
          </Badge>
        </Space>
      </Tooltip>

      <Modal
        title="版本与更新"
        open={open}
        onCancel={() => setOpen(false)}
        width={560}
        footer={
          <Space>
            <Button
              href={info?.release_url || 'https://github.com/yunqilee69/OmniGate/releases'}
              target="_blank"
              rel="noreferrer"
            >
              GitHub 发布页
            </Button>
            <Button loading={checking} onClick={() => check(true)}>
              重新检查
            </Button>
            {canApply && (
              <Button type="primary" loading={applying || restarting} onClick={apply}>
                一键更新
              </Button>
            )}
          </Space>
        }
      >
        <Descriptions column={1} size="small" labelStyle={{ width: 88, color: '#8f8f8f' }}>
          <Descriptions.Item label="当前版本">
            <span style={{ fontFamily: 'monospace' }}>{info?.current ?? '…'}</span>
            {info?.commit && info.commit !== 'none' && (
              <span style={{ color: '#8f8f8f', marginLeft: 8, fontSize: 12 }}>({info.commit.slice(0, 7)})</span>
            )}
          </Descriptions.Item>
          <Descriptions.Item label="最新版本">
            {info?.latest ? (
              <span style={{ fontFamily: 'monospace' }}>{stripV(info.latest)}</span>
            ) : (
              <span style={{ color: '#8f8f8f' }}>未知</span>
            )}
            {info?.published_at && (
              <span style={{ color: '#8f8f8f', marginLeft: 8, fontSize: 12 }}>
                发布于 {dayjs(info.published_at).format('YYYY-MM-DD HH:mm')}
              </span>
            )}
          </Descriptions.Item>
          <Descriptions.Item label="安装方式">
            {info?.install_kind === 'npm' ? 'npm 全局包' : '独立二进制'}
          </Descriptions.Item>
          <Descriptions.Item label="检查时间">
            {info?.checked_at ? (
              <>
                {dayjs(info.checked_at * 1000).format('YYYY-MM-DD HH:mm:ss')}
                {info.from_cache && <span style={{ color: '#8f8f8f', marginLeft: 8, fontSize: 12 }}>缓存结果</span>}
              </>
            ) : (
              <span style={{ color: '#8f8f8f' }}>尚未成功查询</span>
            )}
          </Descriptions.Item>
        </Descriptions>

        {info?.error && (
          <Alert
            type="warning"
            showIcon
            style={{ marginTop: 16 }}
            message="检查更新失败"
            description={
              <>
                <div style={{ wordBreak: 'break-word' }}>{info.error}</div>
                <div style={{ color: '#8f8f8f', marginTop: 6 }}>{UPDATE_ERROR_HINT}</div>
              </>
            }
          />
        )}

        {updateReady && !canApply && (
          <Alert
            type="info"
            showIcon
            style={{ marginTop: 16 }}
            message="此环境不能一键更新"
            description={
              <>
                <div>{info?.apply_hint || '请手动更新。'}</div>
                {info?.apply_hint?.includes('npm install') && (
                  <Typography.Paragraph copyable style={{ margin: '6px 0 0', fontFamily: 'monospace', fontSize: 12 }}>
                    npm install -g @cloudomni/omnigate@latest
                  </Typography.Paragraph>
                )}
              </>
            }
          />
        )}

        {canApply && info?.notes && (
          <div style={{ marginTop: 16 }}>
            <div style={{ color: '#8f8f8f', fontSize: 12, marginBottom: 6 }}>更新说明</div>
            <div
              style={{
                maxHeight: 260,
                overflowY: 'auto',
                border: '1px solid #ebebeb',
                borderRadius: 6,
                padding: '4px 12px',
                background: '#fafafa',
                fontSize: 13,
              }}
            >
              <XMarkdown content={info.notes} />
            </div>
          </div>
        )}

        {restarting && (
          <Alert
            type="info"
            showIcon
            style={{ marginTop: 16 }}
            message="服务正在重启…"
            description="服务恢复后页面会自动刷新。重启会失效登录会话，刷新后请重新登录。若长时间无响应，请查看日志。"
          />
        )}
      </Modal>
    </>
  )
}
