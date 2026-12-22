import { Link, NavLink, Route, Routes } from 'react-router-dom'
import { useAuth } from './auth-context'
import AuthProvider from './components/AuthProvider'
import RequireAuth from './components/RequireAuth'
import EventListPage from './pages/EventListPage'
import EventPage from './pages/EventPage'
import CheckoutPage from './pages/CheckoutPage'
import BookingStatusPage from './pages/BookingStatusPage'
import MyBookingsPage from './pages/MyBookingsPage'
import LoginPage from './pages/LoginPage'
import RegisterPage from './pages/RegisterPage'
import NotFoundPage from './pages/NotFoundPage'

export default function App() {
  return (
    <AuthProvider>
      <Shell />
    </AuthProvider>
  )
}

function UserBox() {
  const { session, profile, logout } = useAuth()
  if (!session) {
    return (
      <div className="user-box">
        <Link to="/login">Log in</Link>
        <Link to="/register" className="btn btn-small">
          Sign up
        </Link>
      </div>
    )
  }
  return (
    <div className="user-box">
      <span className="user-label" title={profile?.email}>
        Signed in as <strong>{profile?.username ?? '…'}</strong>
      </span>
      <button type="button" className="btn btn-small" onClick={logout}>
        Log out
      </button>
    </div>
  )
}

function Shell() {
  const { session } = useAuth()
  return (
    <>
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
        <UserBox />
      </header>
      {/* key: another user (or signing out) starts every page from scratch. */}
      <main id="main" key={session?.userId ?? 'signed-out'}>
        <Routes>
          <Route path="/" element={<EventListPage />} />
          <Route path="/events/:eventId" element={<EventPage />} />
          <Route path="/login" element={<LoginPage />} />
          <Route path="/register" element={<RegisterPage />} />
          <Route
            path="/bookings"
            element={
              <RequireAuth>
                <MyBookingsPage />
              </RequireAuth>
            }
          />
          <Route
            path="/bookings/:bookingId"
            element={
              <RequireAuth>
                <BookingStatusPage />
              </RequireAuth>
            }
          />
          <Route
            path="/bookings/:bookingId/checkout"
            element={
              <RequireAuth>
                <CheckoutPage />
              </RequireAuth>
            }
          />
          <Route path="*" element={<NotFoundPage />} />
        </Routes>
      </main>
      <footer className="site-footer">
        Prices and availability come from the services; the server decides. Emails land in Mailpit locally.
      </footer>
    </>
  )
}
