import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { api } from '../lib/config'
import { isApiError, newIdempotencyKey } from '../lib/api'
import {
  MAX_SEATS_PER_HOLD,
  buildSeatMap,
  formatDateTime,
  formatMoney,
  seatLabel,
  selectionTotal,
  toggleSeat,
} from '../lib/logic'
import { clearHold, loadHold, saveCreatedBooking, saveHold, type StoredHold } from '../lib/session'
import type { Availability, EventDetail, Seat } from '../lib/types'
import { useAuth } from '../auth-context'
import { useNow } from '../lib/hooks'
import ErrorMessage from '../components/ErrorMessage'
import Countdown from '../components/Countdown'
import SeatMap from '../components/SeatMap'

// Availability is display-only and may be a few seconds old; POST /holds decides.
const AVAILABILITY_REFRESH_MS = 5000

export default function EventPage() {
  const { eventId = '' } = useParams()
  // Browsing is public; holding seats needs an account.
  const { session } = useAuth()
  const userId = session?.userId ?? ''
  const navigate = useNavigate()
  const now = useNow(30_000)

  const [event, setEvent] = useState<EventDetail | null>(null)
  const [layout, setLayout] = useState<Seat[]>([])
  const [availability, setAvailability] = useState<Availability | null>(null)
  const [loadError, setLoadError] = useState<unknown>(null)
  const [availabilityError, setAvailabilityError] = useState<unknown>(null)

  const [rawSelected, setSelected] = useState<string[]>([])
  const [hold, setHold] = useState<StoredHold | null>(() => loadHold(userId, eventId))
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState<unknown>(null)
  const [notice, setNotice] = useState<string | null>(null)

  // One key per attempt: a retry of the same selection (say, after a timeout) reuses it,
  // so the server answers with the first hold instead of making a second one.
  const holdKey = useRef<string>(newIdempotencyKey())

  const refreshAvailability = useCallback(async () => {
    try {
      setAvailability(await api.getAvailability(eventId))
      setAvailabilityError(null)
    } catch (err) {
      setAvailabilityError(err)
    }
  }, [eventId])

  useEffect(() => {
    let cancelled = false
    Promise.all([api.getEvent(eventId), api.getSeats(eventId)])
      .then(([ev, seats]) => {
        if (cancelled) return
        setEvent(ev)
        setLayout(seats.seats)
      })
      .catch((err: unknown) => !cancelled && setLoadError(err))
    return () => {
      cancelled = true
    }
  }, [eventId])

  useEffect(() => {
    let cancelled = false
    const tick = () =>
      api.getAvailability(eventId).then(
        (a) => {
          if (cancelled) return
          setAvailability(a)
          setAvailabilityError(null)
        },
        (err: unknown) => !cancelled && setAvailabilityError(err),
      )
    void tick()
    const t = setInterval(() => void tick(), AVAILABILITY_REFRESH_MS)
    return () => {
      cancelled = true
      clearInterval(t)
    }
  }, [eventId])

  const rows = useMemo(() => buildSeatMap(layout, availability), [layout, availability])
  const seatsById = useMemo(() => new Map(layout.map((s) => [s.id, s])), [layout])
  const labels = (ids: readonly string[]) => ids.map((id) => (seatsById.has(id) ? seatLabel(seatsById.get(id)!) : id))

  // A seat someone else took since we selected it can't stay selected.
  const selected = useMemo(() => {
    if (!availability) return rawSelected
    const free = new Set(availability.seats.filter((s) => s.available).map((s) => s.seat_id))
    return rawSelected.filter((id) => free.has(id))
  }, [rawSelected, availability])

  function onToggle(seatId: string) {
    setNotice(null)
    setActionError(null)
    const next = toggleSeat(selected, seatId)
    if (next.length === selected.length && !selected.includes(seatId)) {
      setNotice(`You can hold at most ${MAX_SEATS_PER_HOLD} seats at once.`)
    }
    setSelected(next)
    holdKey.current = newIdempotencyKey()
  }

  async function onHold() {
    if (!session) {
      // The selection is lost on the way to the login page; it is only a few clicks.
      navigate(`/login?next=${encodeURIComponent(`/events/${eventId}`)}`)
      return
    }
    setBusy(true)
    setActionError(null)
    setNotice(null)
    try {
      const h = await api.createHold({ event_id: eventId, seat_ids: selected }, holdKey.current)
      const stored: StoredHold = { ...h, event_id: eventId, booking_key: newIdempotencyKey() }
      saveHold(userId, stored)
      setHold(stored)
      setSelected([])
      holdKey.current = newIdempotencyKey()
    } catch (err) {
      if (isApiError(err) && err.code === 'SEAT_TAKEN') {
        const taken = Array.isArray(err.details.seat_ids) ? (err.details.seat_ids as string[]) : []
        setSelected((prev) => prev.filter((id) => !taken.includes(id)))
        holdKey.current = newIdempotencyKey()
        setNotice(taken.length ? `Just taken by someone else: ${labels(taken).join(', ')}. Pick other seats.` : null)
      } else if (isApiError(err) && err.code === 'ACTIVE_HOLD_EXISTS') {
        setNotice(
          'You already hold seats for this event, perhaps from another tab. Finish or release that hold there, ' +
            'or wait for it to expire (10 minutes).',
        )
      }
      setActionError(err)
      void refreshAvailability()
    } finally {
      setBusy(false)
    }
  }

  async function onRelease() {
    if (!hold) return
    setBusy(true)
    setActionError(null)
    try {
      await api.releaseHold(hold.hold_id)
      clearHold(userId, eventId)
      setHold(null)
      setNotice('Seats released.')
      void refreshAvailability()
    } catch (err) {
      setActionError(err)
    } finally {
      setBusy(false)
    }
  }

  async function onContinue() {
    if (!hold) return
    setBusy(true)
    setActionError(null)
    try {
      const b = await api.createBooking(hold.hold_id, hold.booking_key)
      saveCreatedBooking(userId, { ...b, event_id: eventId, seat_labels: labels(hold.seat_ids) })
      clearHold(userId, eventId)
      navigate(`/bookings/${b.booking_id}/checkout`)
    } catch (err) {
      if (isApiError(err) && (err.code === 'HOLD_EXPIRED' || err.code === 'HOLD_NOT_FOUND')) {
        clearHold(userId, eventId)
        setHold(null)
        void refreshAvailability()
      }
      setActionError(err)
      setBusy(false)
    }
  }

  const onHoldExpired = useCallback(() => {
    clearHold(userId, eventId)
    setHold(null)
    setNotice('Your hold expired and the seats were released. Choose your seats again.')
    void refreshAvailability()
  }, [userId, eventId, refreshAvailability])

  if (loadError) {
    return (
      <section>
        <ErrorMessage error={loadError} title="Could not load this event" />
        <Link to="/">Back to the events</Link>
      </section>
    )
  }
  if (!event) return <p aria-live="polite">Loading…</p>

  const currency = availability?.currency ?? hold?.currency ?? 'USD'
  const salesOpen = Date.parse(event.sales_open_at) <= now

  return (
    <section className="event-page">
      <p>
        <Link to="/">← All events</Link>
      </p>
      <h1>{event.name}</h1>
      <p className="muted">
        {event.venue.name}, {event.venue.city} · <time dateTime={event.starts_at}>{formatDateTime(event.starts_at)}</time>
      </p>
      {!salesOpen && (
        <p className="alert alert-info">Sales open {formatDateTime(event.sales_open_at)}.</p>
      )}

      <div className="event-layout">
        <div>
          <h2>Choose your seats</h2>
          <ErrorMessage error={availabilityError} title="Availability is not up to date" />
          <SeatMap
            rows={rows}
            selected={selected}
            currency={currency}
            disabled={!!hold || busy}
            onToggle={onToggle}
          />
        </div>

        <aside className="panel" aria-labelledby="order-heading">
          <h2 id="order-heading">Your order</h2>
          <div aria-live="polite">
            {notice && <p className="alert alert-info">{notice}</p>}
          </div>
          <ErrorMessage error={actionError} />

          {hold ? (
            <>
              <Countdown expiresAt={hold.expires_at} label="Seats held for" onExpire={onHoldExpired} />
              <p>
                Seats: <strong>{labels(hold.seat_ids).join(', ')}</strong>
              </p>
              <p>
                Total: <strong>{formatMoney(hold.total_cents, hold.currency)}</strong>
              </p>
              <div className="actions">
                <button type="button" className="btn btn-primary" onClick={() => void onContinue()} disabled={busy}>
                  {busy ? 'Working…' : 'Continue to payment'}
                </button>
                <button type="button" className="btn" onClick={() => void onRelease()} disabled={busy}>
                  Release seats
                </button>
              </div>
            </>
          ) : selected.length === 0 ? (
            <p className="muted">Select up to {MAX_SEATS_PER_HOLD} seats on the map.</p>
          ) : (
            <>
              <p>
                Selected: <strong>{labels(selected).join(', ')}</strong>
              </p>
              <p>
                Estimated total: <strong>{formatMoney(selectionTotal(selected, availability), currency)}</strong>
              </p>
              <button type="button" className="btn btn-primary" onClick={() => void onHold()} disabled={busy}>
                {busy
                  ? 'Holding…'
                  : `${session ? 'Hold' : 'Log in to hold'} ${selected.length} seat${selected.length > 1 ? 's' : ''}`}
              </button>
              <p className="muted small">Seats are held for 10 minutes while you pay.</p>
            </>
          )}
        </aside>
      </div>
    </section>
  )
}
