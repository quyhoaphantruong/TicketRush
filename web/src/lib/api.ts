import type {
  Availability,
  Booking,
  CancelledBooking,
  CreateHoldRequest,
  CreatedBooking,
  ErrorBody,
  EventDetail,
  EventSummary,
  Hold,
  LoginResponse,
  Me,
  Page,
  RegisterRequest,
  SeatLayout,
} from './types'

/** An error answer from a service, or a network failure (status 0). */
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details: Record<string, unknown>
  /** Seconds, from the Retry-After header (429 and 503). */
  readonly retryAfter?: number

  constructor(
    status: number,
    code: string,
    message: string,
    details: Record<string, unknown> = {},
    retryAfter?: number,
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
    this.retryAfter = retryAfter
  }
}

export function isApiError(err: unknown): err is ApiError {
  return err instanceof ApiError
}

/** A message fit to show the user, for any thrown value. */
export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    return err.status > 0 ? `${err.message} (${err.code})` : err.message
  }
  if (err instanceof Error) return err.message
  return String(err)
}

function isErrorBody(v: unknown): v is ErrorBody {
  return (
    typeof v === 'object' &&
    v !== null &&
    typeof (v as ErrorBody).code === 'string' &&
    typeof (v as ErrorBody).message === 'string'
  )
}

/** Builds an ApiError from a non-2xx response. Proxies answer 5xx without our JSON body. */
export function toApiError(
  service: string,
  status: number,
  body: unknown,
  retryAfterHeader: string | null,
): ApiError {
  const parsed = retryAfterHeader === null ? NaN : Number(retryAfterHeader)
  const retryAfter = Number.isFinite(parsed) ? parsed : undefined
  if (isErrorBody(body)) {
    return new ApiError(status, body.code, body.message, body.details ?? {}, retryAfter)
  }
  const message =
    status >= 500
      ? `The ${service} service did not answer properly (HTTP ${status}). Is it running?`
      : `Unexpected answer from the ${service} service (HTTP ${status})`
  return new ApiError(status, `HTTP_${status}`, message, {}, retryAfter)
}

export interface ApiConfig {
  /** Where the gateway is: "" (same origin, through the Vite proxy) or e.g. https://api.example.com. */
  base: string
  /** The access token, or null when signed out. Sent as Authorization: Bearer. */
  getToken: () => string | null
  /** Called when the gateway refuses the token (401 on a signed-in call). */
  onUnauthorized?: () => void
  fetchFn?: typeof fetch
}

/** Which service a call is for. Only used to word error messages: every call goes to the gateway. */
type Service = 'user' | 'catalog' | 'inventory' | 'booking'

interface RequestOptions {
  method?: string
  body?: unknown
  auth?: boolean
  idempotencyKey?: string
  query?: Record<string, string | number | undefined>
}

function withQuery(path: string, query?: RequestOptions['query']): string {
  if (!query) return path
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== '') params.set(k, String(v))
  }
  const qs = params.toString()
  return qs ? `${path}?${qs}` : path
}

export function createApiClient(config: ApiConfig) {
  const fetchFn = config.fetchFn ?? ((input, init) => fetch(input, init))

  async function request<T>(service: Service, path: string, opts: RequestOptions = {}): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json' }
    if (opts.body !== undefined) headers['Content-Type'] = 'application/json'
    if (opts.auth) {
      // No token: send the call anyway and let the gateway answer 401, so there is one
      // path for "not signed in" and "token expired".
      const token = config.getToken()
      if (token) headers.Authorization = `Bearer ${token}`
    }
    if (opts.idempotencyKey) headers['Idempotency-Key'] = opts.idempotencyKey

    let res: Response
    try {
      res = await fetchFn(config.base + withQuery(path, opts.query), {
        method: opts.method ?? 'GET',
        headers,
        body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
      })
    } catch {
      throw new ApiError(0, 'NETWORK_ERROR', `Could not reach the server. Check your connection.`)
    }
    if (opts.auth && res.status === 401) config.onUnauthorized?.()

    const text = res.status === 204 ? '' : await res.text()
    let body: unknown = undefined
    if (text) {
      try {
        body = JSON.parse(text)
      } catch {
        body = undefined
      }
    }
    if (!res.ok) throw toApiError(service, res.status, body, res.headers.get('Retry-After'))
    return body as T
  }

  return {
    // user
    register: (req: RegisterRequest) =>
      request<{ user_id: string }>('user', '/api/v1/auth/register', { method: 'POST', body: req }),
    login: (email: string, password: string) =>
      request<LoginResponse>('user', '/api/v1/auth/login', { method: 'POST', body: { email, password } }),
    me: () => request<Me>('user', '/api/v1/me', { auth: true }),

    // catalog (public)
    listEvents: (limit?: number, cursor?: string) =>
      request<Page<EventSummary>>('catalog', '/api/v1/events', { query: { limit, cursor } }),
    getEvent: (id: string) => request<EventDetail>('catalog', `/api/v1/events/${encodeURIComponent(id)}`),
    getSeats: (eventId: string) =>
      request<SeatLayout>('catalog', `/api/v1/events/${encodeURIComponent(eventId)}/seats`),

    // inventory
    getAvailability: (eventId: string) =>
      request<Availability>('inventory', `/api/v1/events/${encodeURIComponent(eventId)}/availability`),
    createHold: (req: CreateHoldRequest, idempotencyKey: string) =>
      request<Hold>('inventory', '/api/v1/holds', {
        method: 'POST',
        body: req,
        auth: true,
        idempotencyKey,
      }),
    releaseHold: (holdId: string) =>
      request<void>('inventory', `/api/v1/holds/${encodeURIComponent(holdId)}`, {
        method: 'DELETE',
        auth: true,
      }),

    // booking
    createBooking: (holdId: string, idempotencyKey: string) =>
      request<CreatedBooking>('booking', '/api/v1/bookings', {
        method: 'POST',
        body: { hold_id: holdId },
        auth: true,
        idempotencyKey,
      }),
    listBookings: (opts: { limit?: number; cursor?: string; eventId?: string } = {}) =>
      request<Page<Booking>>('booking', '/api/v1/bookings', {
        auth: true,
        query: { limit: opts.limit, cursor: opts.cursor, event_id: opts.eventId },
      }),
    getBooking: (id: string) =>
      request<Booking>('booking', `/api/v1/bookings/${encodeURIComponent(id)}`, { auth: true }),
    cancelBooking: (id: string) =>
      request<CancelledBooking>('booking', `/api/v1/bookings/${encodeURIComponent(id)}/cancel`, {
        method: 'POST',
        auth: true,
      }),
    /** DEV ONLY: exists when booking runs with DEV_FAKE_PAYMENTS=true (the gateway routes it then). Not under /api/v1. */
    devPayBooking: (id: string) =>
      request<Booking>('booking', `/dev/bookings/${encodeURIComponent(id)}/pay`, {
        method: 'POST',
        auth: true,
      }),
  }
}

export type ApiClient = ReturnType<typeof createApiClient>

export function newIdempotencyKey(): string {
  return crypto.randomUUID()
}
