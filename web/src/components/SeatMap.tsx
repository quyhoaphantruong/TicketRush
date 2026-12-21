import { formatMoney, seatLabel, type SeatRow } from '../lib/logic'

interface Props {
  rows: SeatRow[]
  selected: readonly string[]
  currency: string
  disabled: boolean
  onToggle: (seatId: string) => void
}

export default function SeatMap({ rows, selected, currency, disabled, onToggle }: Props) {
  if (rows.length === 0) return <p className="muted">No seats in this venue.</p>
  return (
    <div className="seat-map">
      <div className="stage" aria-hidden="true">
        Stage
      </div>
      <div role="group" aria-label="Seat map">
        {rows.map((row) => (
          <div className="seat-row" key={row.row_label}>
            <span className="row-label" aria-hidden="true">
              {row.row_label}
            </span>
            {row.seats.map((seat) => {
              const isSelected = selected.includes(seat.id)
              const price = seat.price_cents === null ? 'no price' : formatMoney(seat.price_cents, currency)
              const state = isSelected ? 'selected' : seat.available ? 'available' : 'taken'
              return (
                <button
                  key={seat.id}
                  type="button"
                  className={`seat seat-${state} seat-type-${seat.seat_type.toLowerCase()}`}
                  aria-pressed={isSelected}
                  aria-label={`Seat ${seatLabel(seat)}, ${seat.seat_type}, ${price}, ${state}`}
                  title={`${seatLabel(seat)} · ${seat.seat_type} · ${price}`}
                  disabled={disabled || (!seat.available && !isSelected)}
                  onClick={() => onToggle(seat.id)}
                >
                  {seat.seat_number}
                </button>
              )
            })}
          </div>
        ))}
      </div>
      <ul className="legend" aria-label="Legend">
        <li>
          <span className="seat seat-available" aria-hidden="true" /> Available
        </li>
        <li>
          <span className="seat seat-available seat-type-vip" aria-hidden="true" /> VIP
        </li>
        <li>
          <span className="seat seat-selected" aria-hidden="true" /> Selected
        </li>
        <li>
          <span className="seat seat-taken" aria-hidden="true" /> Taken
        </li>
      </ul>
    </div>
  )
}
