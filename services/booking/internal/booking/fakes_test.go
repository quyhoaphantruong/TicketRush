package booking_test

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
)

var errBoom = errors.New("boom: connection refused")

// faults injects failures into a fake. failBefore: the call fails and does nothing.
// failAfter: the call does its work, then the reply is lost (what booking sees when it
// crashes between the call and the record).
type faults struct {
	mu         sync.Mutex
	calls      map[string]int
	failBefore map[string]int // method -> how many more calls fail
	failAfter  map[string]int
	delay      time.Duration // every call sleeps this long (to make races overlap)
}

func newFaults() *faults {
	return &faults{calls: map[string]int{}, failBefore: map[string]int{}, failAfter: map[string]int{}}
}

// enter counts the call (by method and by method:id) and says whether it must fail now.
func (f *faults) enter(method string, id uuid.UUID) (before, after bool) {
	f.mu.Lock()
	f.calls[method]++
	f.calls[method+":"+id.String()]++
	if f.failBefore[method] > 0 {
		f.failBefore[method]--
		before = true
	} else if f.failAfter[method] > 0 {
		f.failAfter[method]--
		after = true
	}
	d := f.delay
	f.mu.Unlock()
	time.Sleep(d)
	return before, after
}

func (f *faults) count(method string, id ...uuid.UUID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(id) > 0 {
		return f.calls[method+":"+id[0].String()]
	}
	return f.calls[method]
}

func (f *faults) failNext(method string, n int) { f.mu.Lock(); f.failBefore[method] = n; f.mu.Unlock() }
func (f *faults) loseNextReply(method string, n int) {
	f.mu.Lock()
	f.failAfter[method] = n
	f.mu.Unlock()
}

// ---------- inventory ----------

type fakeHold struct {
	hold        booking.Hold
	confirmedBy uuid.UUID
	seatsLost   bool // ConfirmHold answers SEATS_LOST
}

// fakeInventory behaves like inventory's internal API, in memory.
type fakeInventory struct {
	*faults
	mu    sync.Mutex
	holds map[uuid.UUID]*fakeHold
}

var _ booking.Inventory = (*fakeInventory)(nil)

func newFakeInventory() *fakeInventory {
	return &fakeInventory{faults: newFaults(), holds: map[uuid.UUID]*fakeHold{}}
}

// addHold makes an ACTIVE hold of n seats at 5000 cents each, expiring in 10 minutes.
func (f *fakeInventory) addHold(user uuid.UUID, seats int) booking.Hold {
	h := booking.Hold{
		ID: uuid.New(), UserID: user, EventID: uuid.New(), Status: booking.HoldActive,
		ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Truncate(time.Microsecond), Currency: "USD",
	}
	for i := range seats {
		price := int64(5000 + i*100)
		h.Seats = append(h.Seats, booking.Item{SeatID: uuid.New(), PriceCents: price})
		h.TotalCents += price
	}
	f.mu.Lock()
	f.holds[h.ID] = &fakeHold{hold: h}
	f.mu.Unlock()
	return h
}

func (f *fakeInventory) set(id uuid.UUID, fn func(h *fakeHold)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.holds[id])
}

func (f *fakeInventory) get(id uuid.UUID) fakeHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.holds[id]
}

func (f *fakeInventory) GetHold(_ context.Context, holdID uuid.UUID) (booking.Hold, error) {
	if before, _ := f.enter("GetHold", holdID); before {
		return booking.Hold{}, errBoom
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.holds[holdID]
	if !ok {
		return booking.Hold{}, booking.ErrHoldNotFound
	}
	return h.hold, nil
}

func (f *fakeInventory) ConfirmHold(_ context.Context, holdID, bookingID uuid.UUID) (booking.ConfirmResult, error) {
	before, after := f.enter("ConfirmHold", holdID)
	if before {
		return 0, errBoom
	}
	f.mu.Lock()
	h, ok := f.holds[holdID]
	var res booking.ConfirmResult
	switch {
	case !ok:
		f.mu.Unlock()
		return 0, booking.ErrHoldNotFound
	case h.seatsLost, h.confirmedBy != uuid.Nil && h.confirmedBy != bookingID:
		res = booking.SeatsLost
	default:
		h.hold.Status = booking.HoldConfirmed
		h.confirmedBy = bookingID
		res = booking.Confirmed
	}
	f.mu.Unlock()
	if after {
		return 0, errBoom
	}
	return res, nil
}

func (f *fakeInventory) ReleaseHold(_ context.Context, holdID, userID uuid.UUID) error {
	before, after := f.enter("ReleaseHold", holdID)
	if before {
		return errBoom
	}
	f.mu.Lock()
	h, ok := f.holds[holdID]
	var err error
	switch {
	case !ok || h.hold.UserID != userID:
		err = booking.ErrHoldNotFound
	case h.hold.Status == booking.HoldConfirmed:
		err = booking.ErrHoldConfirmed
	case h.hold.Status == booking.HoldActive:
		h.hold.Status = booking.HoldReleased
	}
	f.mu.Unlock()
	if after && err == nil {
		return errBoom
	}
	return err
}

// ---------- payments ----------

// testPayments is the real fakepayment with call counting and failures on top.
type testPayments struct {
	*faults
	*fakepayment.Payments
}

var _ booking.Payments = (*testPayments)(nil)

func newTestPayments() *testPayments {
	return &testPayments{faults: newFaults(), Payments: fakepayment.New()}
}

func (p *testPayments) CreatePayment(ctx context.Context, bookingID uuid.UUID, amount int64, currency string) (string, error) {
	before, after := p.enter("CreatePayment", bookingID)
	if before {
		return "", errBoom
	}
	s, err := p.Payments.CreatePayment(ctx, bookingID, amount, currency)
	if after {
		return "", errBoom
	}
	return s, err
}

func (p *testPayments) CancelPayment(ctx context.Context, bookingID uuid.UUID) (booking.CancelResult, error) {
	before, after := p.enter("CancelPayment", bookingID)
	if before {
		return 0, errBoom
	}
	r, err := p.Payments.CancelPayment(ctx, bookingID)
	if after {
		return 0, errBoom
	}
	return r, err
}

func (p *testPayments) RefundPayment(ctx context.Context, bookingID uuid.UUID) error {
	before, after := p.enter("RefundPayment", bookingID)
	if before {
		return errBoom
	}
	err := p.Payments.RefundPayment(ctx, bookingID)
	if after {
		return errBoom
	}
	return err
}

func (p *testPayments) status(bookingID uuid.UUID) string {
	pay, _ := p.Get(bookingID)
	return pay.Status
}
