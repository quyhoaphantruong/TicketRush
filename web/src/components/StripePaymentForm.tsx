import { useState, type FormEvent } from 'react'
import { loadStripe, type Stripe } from '@stripe/stripe-js'
import { Elements, PaymentElement, useElements, useStripe } from '@stripe/react-stripe-js'
import { stripePublishableKey } from '../lib/config'

// Loaded once, and only when a key is configured (loadStripe fetches js.stripe.com).
let stripePromise: Promise<Stripe | null> | null = null
function getStripe() {
  stripePromise ??= loadStripe(stripePublishableKey)
  return stripePromise
}

interface Props {
  clientSecret: string
  bookingId: string
  /** Called once Stripe accepted the payment; the booking turns CONFIRMED via the webhook. */
  onPaid: () => void
}

/** Stripe Elements card form. Card details go straight to Stripe, never to our services. */
export default function StripePaymentForm(props: Props) {
  return (
    <Elements stripe={getStripe()} options={{ clientSecret: props.clientSecret, appearance: { theme: 'stripe' } }}>
      <PaymentForm {...props} />
    </Elements>
  )
}

function PaymentForm({ bookingId, onPaid }: Props) {
  const stripe = useStripe()
  const elements = useElements()
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    if (!stripe || !elements) return
    setSubmitting(true)
    setError(null)
    const { error: stripeError } = await stripe.confirmPayment({
      elements,
      // Only used by redirect-based methods (3-D Secure, wallets): Stripe brings the user
      // back to the status page, which polls the booking.
      confirmParams: { return_url: `${window.location.origin}/bookings/${bookingId}` },
      redirect: 'if_required',
    })
    if (stripeError) {
      setError(stripeError.message ?? 'The payment did not go through.')
      setSubmitting(false)
      return
    }
    onPaid()
  }

  return (
    <form onSubmit={(e) => void onSubmit(e)} className="stripe-form">
      <PaymentElement />
      {error && (
        <p className="alert alert-error" role="alert">
          {error}
        </p>
      )}
      <button type="submit" className="btn btn-primary" disabled={!stripe || !elements || submitting}>
        {submitting ? 'Paying…' : 'Pay now'}
      </button>
    </form>
  )
}
