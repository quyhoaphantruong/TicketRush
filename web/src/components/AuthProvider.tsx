import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { AuthContext } from '../auth-context'
import { clearSession, loadSession, onUnauthorized, saveSession, type Session } from '../lib/auth'
import { api } from '../lib/config'
import type { Me, RegisterRequest } from '../lib/types'

export default function AuthProvider({ children }: { children: ReactNode }) {
  const [session, setSession] = useState<Session | null>(() => loadSession())
  const [profile, setProfile] = useState<Me | null>(null)

  const logout = useCallback(() => {
    clearSession()
    setSession(null)
    setProfile(null)
  }, [])

  // The gateway refused our token (expired, or the signing key changed): sign out, so
  // protected pages send the user to the login page.
  useEffect(() => onUnauthorized(logout), [logout])

  // Sign out when the token expires, even if no request notices.
  useEffect(() => {
    if (!session) return
    const t = setTimeout(logout, Math.max(0, session.expiresAt - Date.now()))
    return () => clearTimeout(t)
  }, [session, logout])

  // Load the username and email for the header.
  useEffect(() => {
    if (!session) return
    let cancelled = false
    api.me().then(
      (me) => !cancelled && setProfile(me),
      () => {}, // a 401 signs out through onUnauthorized; anything else just leaves no name
    )
    return () => {
      cancelled = true
    }
  }, [session])

  const login = useCallback(async (email: string, password: string) => {
    const res = await api.login(email, password)
    const s = saveSession(res.access_token)
    if (!s) throw new Error('The server sent a token this app cannot read.')
    setProfile(null)
    setSession(s)
  }, [])

  const register = useCallback(
    async (req: RegisterRequest) => {
      await api.register(req)
      await login(req.email, req.password)
    },
    [login],
  )

  const value = useMemo(
    () => ({
      session,
      // Never show the previous user's name for a moment after switching accounts.
      profile: profile && session && profile.user_id === session.userId ? profile : null,
      login,
      register,
      logout,
    }),
    [session, profile, login, register, logout],
  )
  return <AuthContext value={value}>{children}</AuthContext>
}
