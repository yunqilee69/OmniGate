// 门户专用 API 客户端：与管理台的 admin_token 完全隔离，独立存储虚拟密钥原文。
// 密钥即凭证——后端 /portal/api 只挂 VKAuthMiddleware，每个请求都以 Bearer 携带。
import { readLocal, removeLocal, writeLocal } from '../utils/storage'

const KEY_STORAGE = 'portal_key'
let key = readLocal(KEY_STORAGE) ?? ''

/** 门户页面路径（window.location 不含 React Router basename）。 */
export function portalPath(path: string): string {
  if (path.startsWith('/')) {
    return '/portal' + path
  }
  return '/portal/' + path
}

export async function portalApi<T = any>(method: string, path: string): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: {
      'Content-Type': 'application/json',
      ...(key ? { Authorization: `Bearer ${key}` } : {}),
    },
  })
  if (!res.ok) {
    // 401/403 = 密钥无效、被禁用或已删除：清掉本地密钥回登录页。登录页自身不跳转，
    // 好让用户看到具体错误（否则会出现"点登录又弹回登录页"的无声失败）。
    if ((res.status === 401 || res.status === 403) && window.location.pathname !== portalPath('/login')) {
      clearPortalKey()
      window.location.href = portalPath('/login')
      return new Promise<T>(() => {})
    }
    let msg = `${res.status} ${res.statusText}`
    try {
      const j = await res.json()
      msg = j.error?.message ?? JSON.stringify(j)
    } catch {
      /* 非 JSON 错误体，保留状态码信息 */
    }
    throw new Error(msg)
  }
  return res.json()
}

export const setPortalKey = (k: string) => {
  key = k
  writeLocal(KEY_STORAGE, k)
}
export const clearPortalKey = () => {
  key = ''
  removeLocal(KEY_STORAGE)
}
export const getPortalKey = () => key
