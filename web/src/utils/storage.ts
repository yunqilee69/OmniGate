// localStorage 的安全封装。
//
// 它在两种常见环境里会直接抛异常而不是返回 null：隐私/无痕模式（Safari 老版本、
// 部分企业策略），以及 iframe 内被禁止存储。而本项目的令牌读取写在模块顶层（api.ts /
// portalApi.ts），那里抛出去会让整份 bundle 加载失败——页面全白，且看不出原因。
// 所有读写一律走这里：存储不可用只退化成「记不住偏好/需每次登录」，不影响功能。

export function readLocal(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

export function writeLocal(key: string, value: string): void {
  try {
    localStorage.setItem(key, value)
  } catch {
    /* 存储不可用：仅丢失持久化，内存态已更新 */
  }
}

export function removeLocal(key: string): void {
  try {
    localStorage.removeItem(key)
  } catch {
    /* 同上 */
  }
}
