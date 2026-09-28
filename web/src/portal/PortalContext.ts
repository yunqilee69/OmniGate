import { createContext, useContext } from 'react'
import type { PortalKeyInfo } from './types'

// 当前密钥信息在门户内共享：外壳（标题栏显示密钥名）与各页面（配额进度等）都用它，
// 避免每个页面各自重复请求 /portal/api/me。
export const MeContext = createContext<{ me: PortalKeyInfo | null; reload: () => void }>({
  me: null,
  reload: () => {},
})

export const useMe = () => useContext(MeContext)
