import { useState, type FormEvent } from 'react'
import { Link, Navigate, useNavigate, useSearchParams } from 'react-router-dom'
import { useAuth } from '../auth-context'
import { safeNext } from '../lib/auth'
import ErrorMessage from '../components/ErrorMessage'

// Same rules as the user service (docs/03-api-design.md); the server checks them again.
const USERNAME_PATTERN = '[A-Za-z0-9_\\-]{3,32}'
const MIN_PASSWORD = 8
const MAX_PASSWORD = 72

export default function RegisterPage() {
  const { session, register } = useAuth()
  const navigate = useNavigate()
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))

  const [username, setUsername] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  if (session && !busy) return <Navigate to={next} replace />

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await register({ username, email, password })
      navigate(next, { replace: true })
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <section className="auth-page">
      <h1>Sign up</h1>
      <form className="panel auth-form" onSubmit={onSubmit}>
        <label>
          Username
          <input
            autoComplete="username"
            required
            pattern={USERNAME_PATTERN}
            title="3 to 32 letters, digits, _ or -"
            value={username}
            onChange={(e) => setUsername(e.target.value)}
          />
        </label>
        <label>
          Email
          <input type="email" autoComplete="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
          <small>Your booking emails go here. Locally they land in Mailpit (localhost:8025).</small>
        </label>
        <label>
          Password
          <input
            type="password"
            autoComplete="new-password"
            required
            minLength={MIN_PASSWORD}
            maxLength={MAX_PASSWORD}
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          <small>
            {MIN_PASSWORD} to {MAX_PASSWORD} characters.
          </small>
        </label>
        <ErrorMessage error={error} />
        <div className="actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? 'Creating your account…' : 'Sign up'}
          </button>
          <span>
            Have an account? <Link to={`/login?next=${encodeURIComponent(next)}`}>Log in</Link>
          </span>
        </div>
      </form>
    </section>
  )
}
