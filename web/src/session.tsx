import { createContext, useContext } from 'react'
import type { Me, MyWorkspace, Role } from './api'

export interface Session {
  me: Me
  workspace: MyWorkspace
  role: Role
  reload: () => void
}

export const SessionContext = createContext<Session | null>(null)

export function useSession(): Session {
  const s = useContext(SessionContext)
  if (!s) throw new Error('useSession 必须在登录后使用')
  return s
}
