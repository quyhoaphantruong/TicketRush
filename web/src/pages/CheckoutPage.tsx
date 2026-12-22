import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { api, devFakePayments, stripePublishableKey } from '../lib/config'
import { formatMoney, paymentMode } from '../lib/logic'
import { loadCreatedBooking } from '../lib/session'
import type { Booking } from '../lib/types'
import { useSession } from '../auth-context'
import Countdown from '../components/Countdown'
import ErrorMessage from '../components/ErrorMessage'
import StripePaymentForm from '../components/StripePaymentForm'

export default function CheckoutPage() {
  const { bookingId = '' } = useParams()
  const { userId } = useSession()
  const navigate = useNavigate()
  const created = loadCreatedBooking(userId, bookingId)

  const [booking, setBooking] = useState<Booking | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const statusPage = `/bookings/${bookingId}`

  useEffect(() => {
    let cancelled = false
    api
      .getBooking(bookingId)
      .then((b) => {
        if (cancelled) return
        // Nothing left to pay: the status page explains what happened.
        if (b.status !== 'PENDING_PAYMENT') navigate(statusPage, { replace: true })
        else setBooking(b)
      })
      .catch((err: unknown) => !cancelled && setError(err))
    return () => {
      cancelled = true
    }
  }, [bookingId, navigate, statusPage])

  async function onSimulatePay() {
    setBusy(true)
    setError(null)
    try {
      await api.devPayBooking(bookingId)
      navigate(statusPage)
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  async function onCancel() {
    setBusy(true)
    setError(null)
    try {
      await api.cancelBooking(bookingId)
      navigate(statusPage)
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  if (!booking) {
    return (
      <section>
        <h1>Checkout</h1>
        {error ? <ErrorMessage error={error} title="Could not load the booking" /> : <p aria-live="polite">Loading…</p>}
        <Link to="/bookings">My bookings</Link>
      </section>
    )
  }

  const mode = paymentMode(created?.client_secret, stripePublishableKey, devFakePayments)

  return (
    <section className="checkout">
      <h1>Checkout</h1>
      <div className="panel">
        <Countdown
          expiresAt={booking.expires_at}
          label="Pay within"
          onExpire={() => navigate(statusPage)}
        />
        {created?.seat_labels?.length ? (
          <p>
            Seats: <strong>{created.seat_labels.join(', ')}</strong>
          </p>
        ) : null}
        <p>
          Total: <strong>{formatMoney(booking.total_cents, booking.currency)}</strong>
        </p>
      </div>

      <ErrorMessage error={error} />

      <div className="panel">
        <h2>Payment</h2>
        {mode === 'stripe' && created?.client_secret && (
          <>
            <p className="muted small">
              Stripe test mode: card <code>4242 4242 4242 4242</code>, any future date, any CVC.
            </p>
            <StripePaymentForm
              clientSecret={created.client_secret}
              bookingId={bookingId}
              onPaid={() => navigate(statusPage)}
            />
          </>
        )}
        {mode === 'stripe-not-configured' && (
          <p className="alert alert-error" role="alert">
            Stripe is not configured: set <code>VITE_STRIPE_PUBLISHABLE_KEY</code> (a <code>pk_test_…</code> key) in{' '}
            <code>web/.env.local</code> and restart the dev server.
          </p>
        )}
        {mode === 'fake' && (
          <div className="dev-box">
            <p>
              <strong>Dev mode:</strong> the booking service fakes payments (<code>DEV_FAKE_PAYMENTS=true</code>), so
              there is no card form.
            </p>
            <button type="button" className="btn btn-primary" onClick={() => void onSimulatePay()} disabled={busy}>
              Simulate successful payment
            </button>
          </div>
        )}
        {mode === 'none' && (
          <p className="alert alert-info">
            The payment details for this booking are kept only in the browser tab that created it. Open{' '}
            <Link to={statusPage}>the booking status</Link>, or cancel and book again.
          </p>
        )}
      </div>

      <div className="actions">
        <Link to={statusPage}>Booking status</Link>
        <button type="button" className="btn" onClick={() => void onCancel()} disabled={busy}>
          Cancel booking
        </button>
      </div>
    </section>
  )
}
