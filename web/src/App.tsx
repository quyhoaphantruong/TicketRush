import { useCallback, useMemo, useState } from 'react'
import { Link, NavLink, Route, Routes } from 'react-router-dom'
import { loadUserId, switchUserId } from './lib/user'
import { UserContext } from './user-context'
import EventListPage from './pages/EventListPage'
import EventPage from './pages/EventPage'
import CheckoutPage from './pages/CheckoutPage'
import BookingStatusPage from './pages/BookingStatusPage'
import MyBookingsPage from './pages/MyBookingsPage'
import NotFoundPage from './pages/NotFoundPage'

export default function App() {
  const [userId, setUserId] = useState(() => loadUserId())
  const switchUser = useCallback(() => setUserId(switchUserId()), [])
  const user = useMemo(() => ({ userId, switchUser }), [userId, switchUser])

  return (
    <UserContext value={user}>
      <a className="skip-link" href="#main">
        Skip to content
      </a>
      <header className="site-header">
        <Link to="/" className="brand">
          TicketRush
        </Link>
        <nav aria-label="Main">
          <NavLink to="/" end>
            Events
          </NavLink>
          <NavLink to="/bookings">My bookings</NavLink>
        </nav>
        <div className="user-box">
          <span className="user-label">
            Signed in as <code title={userId}>{userId.slice(0, 8)}</code>
          </span>
          <button type="button" className="btn btn-small" onClick={switchUser}>
            Switch user
          </button>
        </div>
      </header>
      {/* key: a new user starts every page from scratch. */}
      <main id="main" key={userId}>
        <Routes>
          <Route path="/" element={<EventListPage />} />
          <Route path="/events/:eventId" element={<EventPage />} />
          <Route path="/bookings" element={<MyBookingsPage />} />
          <Route path="/bookings/:bookingId" element={<BookingStatusPage />} />
          <Route path="/bookings/:bookingId/checkout" element={<CheckoutPage />} />
          <Route path="*" element={<NotFoundPage />} />
        </Routes>
      </main>
      <footer className="site-footer">
        Fake login: your user is a random ID kept in this browser. Prices and availability come from the
        services; the server decides.
      </footer>
    </UserContext>
  )
}
