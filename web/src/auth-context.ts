import { createContext, useContext } from 'react'
import type { Session } from './lib/auth'
import type { Me, RegisterRequest } from './lib/types'

export interface AuthContextValue {
  /** null when signed out. */
  session: Session | null
  /** From GET /api/v1/me; null until it arrives (or when signed out). */
  profile: Me | null
  login: (email: string, password: string) => Promise<void>
  /** Creates the account, then logs in with it. */
  register: (req: RegisterRequest) => Promise<void>
  logout: () => void
}

export const AuthContext = createContext<AuthContextValue | null>(null)

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error('useAuth must be used inside <AuthProvider>')
  return ctx
}

/** The signed-in session. Only for pages behind <RequireAuth>. */
export function useSession(): Session {
  const { session } = useAuth()
  if (!session) throw new Error('useSession needs a signed-in user: wrap the route in <RequireAuth>')
  return session
}
