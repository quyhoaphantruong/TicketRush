package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
)

// devHandler is DEV ONLY. It stands in for Stripe + the payment service in Phase 1, so the
// purchase can be driven by hand. It exists only when DEV_FAKE_PAYMENTS=true, and goes
// away with the fake payments in Phase 2.
type devHandler struct {
	bookings Bookings
	payer    FakePayer
	log      *slog.Logger
}

// pay handles POST /dev/bookings/{id}/pay: mark the fake payment paid, then run the
// saga's PaymentSucceeded step (what the payment.events consumer does in Phase 2).
// 200 with the booking, the same body as GET /api/v1/bookings/{id}.
func (d *devHandler) pay(w http.ResponseWriter, r *http.Request) {
	user, id, ok := userAndBooking(w, r)
	if !ok {
		return
	}
	h := &bookingsHandler{log: d.log}
	if _, err := d.bookings.Get(r.Context(), user, id); err != nil {
		if errors.Is(err, booking.ErrBookingNotFound) {
			writeNotFound(w)
		} else {
			h.writeInternal(w, r, "dev pay", err)
		}
		return
	}
	switch err := d.payer.Pay(id); {
	case errors.Is(err, fakepayment.ErrPaymentCancelled), errors.Is(err, fakepayment.ErrNoPayment):
		writeError(w, http.StatusConflict, "PAYMENT_NOT_PAYABLE", err.Error(), nil)
		return
	case err != nil:
		h.writeInternal(w, r, "dev pay", err)
		return
	}
	b, err := d.bookings.PaymentSucceeded(r.Context(), id)
	if err != nil {
		h.writeInternal(w, r, "dev pay", err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(b))
}
