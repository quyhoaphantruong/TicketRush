// Fake login until the user service exists: a random UUID kept in localStorage.
// The services trust X-User-ID (the gateway will set it from a JWT later).

const KEY = 'ticketrush.userId'
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export function isUuid(s: string): boolean {
  return UUID_RE.test(s)
}

export function loadUserId(storage: Storage = localStorage): string {
  const saved = storage.getItem(KEY)
  if (saved && isUuid(saved)) return saved
  return switchUserId(storage)
}

export function switchUserId(storage: Storage = localStorage): string {
  const id = crypto.randomUUID()
  storage.setItem(KEY, id)
  return id
}
