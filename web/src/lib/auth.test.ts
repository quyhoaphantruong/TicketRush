import { describe, expect, it, vi } from 'vitest'
import { clearSession, decodeToken, loadSession, notifyUnauthorized, onUnauthorized, safeNext, saveSession } from './auth'

/** A token with these claims. The signature is junk: the browser never checks it. */
function token(claims: Record<string, unknown>): string {
  const b64url = (s: string) =>
    btoa(String.fromCharCode(...new TextEncoder().encode(s)))
      .replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
  return `${b64url(JSON.stringify({ alg: 'EdDSA', kid: 'k1' }))}.${b64url(JSON.stringify(claims))}.c2ln`
}

class MemoryStorage implements Storage {
  private m = new Map<string, string>()
  get length() {
    return this.m.size
  }
  clear() {
    this.m.clear()
  }
  getItem(k: string) {
    return this.m.get(k) ?? null
  }
  key(i: number) {
    return [...this.m.keys()][i] ?? null
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
  setItem(k: string, v: string) {
    this.m.set(k, v)
  }
}

const NOW = Date.UTC(2026, 11, 22, 10, 0, 0)
const USER = '11111111-1111-4111-8111-111111111111'

describe('session', () => {
  it('saves a token and reads the user and expiry back', () => {
    const storage = new MemoryStorage()
    storage.setItem('ticketrush.userId', 'old-fake-login')
    const t = token({ sub: USER, exp: NOW / 1000 + 3600 })

    const s = saveSession(t, storage, NOW)
    expect(s).toEqual({ token: t, userId: USER, expiresAt: NOW + 3600_000 })
    expect(loadSession(storage, NOW + 1000)).toEqual(s)
    expect(storage.getItem('ticketrush.userId')).toBeNull() // the pre-2b fake login is gone

    clearSession(storage)
    expect(loadSession(storage, NOW)).toBeNull()
  })

  it('drops an expired token (a little early, so requests don\u2019t race the expiry)', () => {
    const storage = new MemoryStorage()
    saveSession(token({ sub: USER, exp: NOW / 1000 + 3600 }), storage, NOW)
    expect(loadSession(storage, NOW + 3600_000 - 31_000)).not.toBeNull()
    expect(loadSession(storage, NOW + 3600_000 - 29_000)).toBeNull()
    expect(storage.length).toBe(0)
  })

  it('refuses tokens it can\u2019t read', () => {
    const storage = new MemoryStorage()
    for (const bad of ['', 'abc', 'a.b.c', token({ sub: USER }), token({ exp: NOW / 1000 + 60 }), token({ sub: 1, exp: 'x' })]) {
      expect(saveSession(bad, storage, NOW)).toBeNull()
    }
    expect(saveSession(token({ sub: USER, exp: NOW / 1000 - 1 }), storage, NOW)).toBeNull()
    expect(storage.length).toBe(0)
  })

  it('decodes base64url with - and _ and non-ASCII', () => {
    const t = token({ sub: 'ü?>>?', exp: 1 })
    expect(decodeToken(t)).toEqual({ sub: 'ü?>>?', exp: 1 })
  })
})

describe('safeNext', () => {
  it('keeps paths on this site', () => {
    expect(safeNext('/bookings/b1/checkout')).toBe('/bookings/b1/checkout')
    expect(safeNext('/events/e1?x=1')).toBe('/events/e1?x=1')
  })

  it('refuses anything that could leave the site or loop', () => {
    for (const bad of [null, undefined, '', 'https://evil.example', '//evil.example', '/\\evil.example', 'bookings', '/login', '/register?next=/x']) {
      expect(safeNext(bad)).toBe('/')
    }
  })
})

describe('onUnauthorized', () => {
  it('calls listeners until they unsubscribe', () => {
    const fn = vi.fn()
    const off = onUnauthorized(fn)
    notifyUnauthorized()
    off()
    notifyUnauthorized()
    expect(fn).toHaveBeenCalledTimes(1)
  })
})
