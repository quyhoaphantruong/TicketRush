// The signed-in session: the access token from POST /api/v1/auth/login, kept in
// localStorage (docs/adr/auth.md). The gateway checks the token; this file only reads the
// user ID and expiry out of it, to know who is signed in and when to ask for a new login.
//
// Never trust these claims for anything that matters: the browser can't check the
// signature. The server decides.

const KEY = 'ticketrush.token'
const LEGACY_USER_KEY = 'ticketrush.userId' // the fake login before Phase 2b

/** Treat a token as expired a little early, so a request doesn't race the expiry. */
const EXPIRY_MARGIN_MS = 30_000

export interface Session {
  token: string
  userId: string
  /** Milliseconds since the epoch. */
  expiresAt: number
}

function base64UrlDecode(s: string): string {
  const b64 = s.replace(/-/g, '+').replace(/_/g, '/')
  const padded = b64 + '='.repeat((4 - (b64.length % 4)) % 4)
  const bytes = Uint8Array.from(atob(padded), (c) => c.charCodeAt(0))
  return new TextDecoder().decode(bytes)
}

/** Reads sub and exp from a JWT, without checking anything. null if it isn't one. */
export function decodeToken(token: string): { sub: string; exp: number } | null {
  const parts = token.split('.')
  if (parts.length !== 3) return null
  try {
    const claims: unknown = JSON.parse(base64UrlDecode(parts[1]))
    if (typeof claims !== 'object' || claims === null) return null
    const { sub, exp } = claims as { sub?: unknown; exp?: unknown }
    if (typeof sub !== 'string' || typeof exp !== 'number') return null
    return { sub, exp }
  } catch {
    return null
  }
}

function toSession(token: string, now: number): Session | null {
  const claims = decodeToken(token)
  if (!claims) return null
  const expiresAt = claims.exp * 1000
  if (expiresAt - EXPIRY_MARGIN_MS <= now) return null
  return { token, userId: claims.sub, expiresAt }
}

/** The saved session, or null if there is none or it has expired (then it is removed). */
export function loadSession(storage: Storage = localStorage, now = Date.now()): Session | null {
  const token = storage.getItem(KEY)
  if (!token) return null
  const s = toSession(token, now)
  if (!s) storage.removeItem(KEY)
  return s
}

/** Saves a token from login. null (and nothing saved) if it is malformed or already expired. */
export function saveSession(token: string, storage: Storage = localStorage, now = Date.now()): Session | null {
  const s = toSession(token, now)
  if (!s) return null
  storage.setItem(KEY, token)
  storage.removeItem(LEGACY_USER_KEY)
  return s
}

export function clearSession(storage: Storage = localStorage) {
  storage.removeItem(KEY)
}

/**
 * Where to go after logging in. Only paths on this site: "?next=https://evil.example"
 * or "//evil.example" would otherwise send the user off-site (an open redirect).
 */
export function safeNext(next: string | null | undefined): string {
  if (!next || !next.startsWith('/') || next.startsWith('//') || next.startsWith('/\\')) return '/'
  if (next.startsWith('/login') || next.startsWith('/register')) return '/'
  return next
}

// The API client calls notifyUnauthorized when the gateway answers 401 to a signed-in
// call (expired or refused token). The AuthProvider listens and signs the user out.
const listeners = new Set<() => void>()

export function onUnauthorized(fn: () => void): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

export function notifyUnauthorized() {
  for (const fn of listeners) fn()
}
