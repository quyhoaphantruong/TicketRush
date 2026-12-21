import { useEffect, useRef } from 'react'
import { formatCountdown, msUntil } from '../lib/logic'
import { useNow } from '../lib/hooks'

/** "Seats held for 9:41". Calls onExpire once when it reaches zero. */
export default function Countdown({
  expiresAt,
  label,
  onExpire,
}: {
  expiresAt: string
  label: string
  onExpire?: () => void
}) {
  const now = useNow(1000)
  const left = msUntil(expiresAt, now)
  const expired = left === 0

  const onExpireRef = useRef(onExpire)
  useEffect(() => {
    onExpireRef.current = onExpire
  })
  useEffect(() => {
    if (expired) onExpireRef.current?.()
  }, [expired])

  return (
    <p className={`countdown${left < 60_000 ? ' countdown-urgent' : ''}`}>
      {label}{' '}
      {/* The visible clock ticks every second; screen readers get no per-second chatter. */}
      <time dateTime={expiresAt} aria-hidden="true">
        {expired ? 'expired' : formatCountdown(left)}
      </time>
      <span className="visually-hidden">
        {expired ? 'expired' : `until ${new Date(expiresAt).toLocaleTimeString()}`}
      </span>
    </p>
  )
}
