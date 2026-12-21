import { errorMessage } from '../lib/api'

export default function ErrorMessage({ error, title }: { error: unknown; title?: string }) {
  if (!error) return null
  return (
    <div className="alert alert-error" role="alert">
      {title && <strong>{title}: </strong>}
      {errorMessage(error)}
    </div>
  )
}
