import { createContext, useContext } from 'react'

export interface UserContextValue {
  userId: string
  switchUser: () => void
}

export const UserContext = createContext<UserContextValue | null>(null)

export function useUser(): UserContextValue {
  const ctx = useContext(UserContext)
  if (!ctx) throw new Error('useUser must be used inside <UserContext>')
  return ctx
}
