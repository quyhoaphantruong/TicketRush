import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../lib/config'
import { formatDateTime } from '../lib/logic'
import type { EventSummary, Page } from '../lib/types'
import ErrorMessage from '../components/ErrorMessage'

export default function EventListPage() {
  const [events, setEvents] = useState<EventSummary[]>([])
  const [cursor, setCursor] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<unknown>(null)

  function apply(page: Page<EventSummary>, append: boolean) {
    setEvents((prev) => (append ? [...prev, ...page.items] : page.items))
    setCursor(page.next_cursor)
  }

  useEffect(() => {
    let cancelled = false
    api
      .listEvents(20)
      .then((page) => !cancelled && apply(page, false))
      .catch((err: unknown) => !cancelled && setError(err))
      .finally(() => !cancelled && setLoading(false))
    return () => {
      cancelled = true
    }
  }, [])

  async function loadMore(after: string) {
    setLoading(true)
    setError(null)
    try {
      apply(await api.listEvents(20, after), true)
    } catch (err) {
      setError(err)
    } finally {
      setLoading(false)
    }
  }

  return (
    <section>
      <h1>Upcoming events</h1>
      <ErrorMessage error={error} title="Could not load events" />
      {!loading && !error && events.length === 0 && <p>No events yet. Did the catalog seed run?</p>}
      <ul className="event-list">
        {events.map((ev) => (
          <li key={ev.id} className="card">
            <h2>
              <Link to={`/events/${ev.id}`}>{ev.name}</Link>
            </h2>
            <p className="muted">
              {ev.venue_name} · <time dateTime={ev.starts_at}>{formatDateTime(ev.starts_at)}</time>
            </p>
          </li>
        ))}
      </ul>
      {loading && <p aria-live="polite">Loading…</p>}
      {cursor && !loading && (
        <button type="button" className="btn" onClick={() => void loadMore(cursor)}>
          Load more
        </button>
      )}
    </section>
  )
}
