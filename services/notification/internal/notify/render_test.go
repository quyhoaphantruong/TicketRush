package notify

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func samplePayload() Payload {
	return Payload{
		BookingID:  uuid.MustParse("0b7e3c1a-1111-4222-8333-444455556666"),
		UserID:     uuid.MustParse("9f000000-0000-4000-8000-000000000001"),
		EventID:    uuid.MustParse("e0000000-0000-4000-8000-000000000002"),
		HoldID:     uuid.New(),
		SeatIDs:    []uuid.UUID{uuid.New(), uuid.New()},
		TotalCents: 12550,
		Currency:   "usd",
		Status:     "CONFIRMED",
	}
}

func TestRenderEveryEventType(t *testing.T) {
	msgID := uuid.New()
	cases := []struct {
		typ        string
		edit       func(*Payload)
		subject    string
		textHas    []string
		textHasNot []string
		htmlHas    []string
	}{
		{
			typ:     EventBookingConfirmed,
			subject: "Your tickets are confirmed (booking 0b7e3c1a)",
			textHas: []string{"booking for 2 seats is confirmed", "125.50 USD", "0b7e3c1a-1111-4222-8333-444455556666"},
			htmlHas: []string{"<strong>confirmed</strong>", "125.50 USD", "<!DOCTYPE html>"},
		},
		{
			typ:     EventBookingConfirmed,
			edit:    func(p *Payload) { p.SeatIDs = p.SeatIDs[:1] },
			subject: "Your tickets are confirmed (booking 0b7e3c1a)",
			textHas: []string{"booking for 1 seat is confirmed", "Seats:   1"},
		},
		{
			typ:        EventBookingCancelled,
			edit:       func(p *Payload) { p.Reason = "USER_CANCELLED"; p.Status = "CANCELLED" },
			subject:    "Your booking 0b7e3c1a was cancelled",
			textHas:    []string{"cancelled. You cancelled it.", "You were not charged."},
			textHasNot: []string{"refund"},
			htmlHas:    []string{"You were not charged."},
		},
		{
			typ:     EventBookingCancelled,
			edit:    func(p *Payload) { p.Reason = "SEATS_LOST"; p.Paid = true },
			subject: "Your booking 0b7e3c1a was cancelled",
			textHas: []string{"couldn't keep your seats", "You were charged 125.50 USD. A full refund is on its way"},
			htmlHas: []string{"couldn&#39;t keep your seats", "A full refund is on its way"},
		},
		{
			typ:        EventBookingCancelled,
			edit:       func(p *Payload) { p.Reason = "SOMETHING_NEW" },
			subject:    "Your booking 0b7e3c1a was cancelled",
			textHas:    []string{"Your booking was cancelled.\n"},
			textHasNot: []string{"SOMETHING_NEW"},
		},
		{
			typ:     EventBookingExpired,
			subject: "Your booking 0b7e3c1a expired",
			textHas: []string{"expired", "not charged"},
			htmlHas: []string{"<strong>expired</strong>"},
		},
		{
			typ:     EventBookingRefunded,
			subject: "Your refund for booking 0b7e3c1a",
			textHas: []string{"We refunded 125.50 USD"},
			htmlHas: []string{"<strong>refunded</strong> 125.50 USD"},
		},
	}
	for _, c := range cases {
		t.Run(c.typ, func(t *testing.T) {
			p := samplePayload()
			if c.edit != nil {
				c.edit(&p)
			}
			m, err := Render(c.typ, msgID, p, sampleTo)
			if err != nil {
				t.Fatal(err)
			}
			if m.Subject != c.subject {
				t.Errorf("subject %q, want %q", m.Subject, c.subject)
			}
			if m.To != "hoa@example.com" {
				t.Errorf("to %q", m.To)
			}
			if !strings.HasPrefix(m.Text, "Hi hoa,\n\n") || !strings.Contains(m.HTML, "<p>Hi hoa,</p>") {
				t.Errorf("no greeting:\n%s\n%s", m.Text, m.HTML)
			}
			if m.ID != msgID.String() {
				t.Errorf("id %q, want the Kafka event_id", m.ID)
			}
			for _, s := range c.textHas {
				if !strings.Contains(m.Text, s) {
					t.Errorf("text has no %q:\n%s", s, m.Text)
				}
			}
			for _, s := range c.textHasNot {
				if strings.Contains(strings.ToLower(m.Text), strings.ToLower(s)) {
					t.Errorf("text has %q:\n%s", s, m.Text)
				}
			}
			for _, s := range c.htmlHas {
				if !strings.Contains(m.HTML, s) {
					t.Errorf("html has no %q:\n%s", s, m.HTML)
				}
			}
			if strings.Contains(m.Text, "\n\n\n") || strings.Contains(m.Text, "<no value>") || strings.Contains(m.HTML, "<no value>") {
				t.Errorf("untidy output:\n%s\n%s", m.Text, m.HTML)
			}
		})
	}
}

func TestRenderEscapesHTML(t *testing.T) {
	p := samplePayload()
	p.Currency = `<script>alert(1)</script>`
	m, err := Render(EventBookingConfirmed, uuid.New(), p, sampleTo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.HTML, "<SCRIPT>") || strings.Contains(m.HTML, "<script>") {
		t.Fatalf("html not escaped:\n%s", m.HTML)
	}
	if !strings.Contains(m.HTML, "&lt;SCRIPT&gt;") {
		t.Fatalf("want the escaped value in the html:\n%s", m.HTML)
	}
}

var sampleTo = Recipient{Email: "hoa@example.com", Username: "hoa"}

func TestRenderGreetingAndRecipient(t *testing.T) {
	m, err := Render(EventBookingExpired, uuid.New(), samplePayload(), Recipient{Email: "x@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.Text, "Hi,\n\n") || !strings.Contains(m.HTML, "<p>Hi,</p>") {
		t.Fatalf("greeting without a username:\n%s\n%s", m.Text, m.HTML)
	}
	// A username is user input: escaped in HTML like everything else.
	m, err = Render(EventBookingExpired, uuid.New(), samplePayload(), Recipient{Email: "x@example.com", Username: "<b>x</b>"})
	if err != nil || strings.Contains(m.HTML, "<b>x</b>") {
		t.Fatalf("username not escaped: %v\n%s", err, m.HTML)
	}
	if _, err := Render(EventBookingExpired, uuid.New(), samplePayload(), Recipient{}); err == nil {
		t.Fatal("Render with no address: want an error")
	}
}

func TestHandles(t *testing.T) {
	for _, typ := range []string{EventBookingConfirmed, EventBookingCancelled, EventBookingExpired, EventBookingRefunded} {
		if !Handles(typ) {
			t.Errorf("%s: want handled", typ)
		}
	}
	for _, typ := range []string{"SeatsHeld", "PaymentSucceeded", ""} {
		if Handles(typ) {
			t.Errorf("%s: want skipped", typ)
		}
	}
	if _, err := Render("SeatsHeld", uuid.New(), samplePayload(), sampleTo); err == nil {
		t.Fatal("Render of an unknown type: want an error")
	}
}

func TestFormatMoney(t *testing.T) {
	for _, c := range []struct {
		cents int64
		cur   string
		want  string
	}{
		{0, "USD", "0.00 USD"},
		{5, "usd", "0.05 USD"},
		{12550, "EUR", "125.50 EUR"},
		{-250, "USD", "-2.50 USD"},
	} {
		if got := FormatMoney(c.cents, c.cur); got != c.want {
			t.Errorf("FormatMoney(%d, %q) = %q, want %q", c.cents, c.cur, got, c.want)
		}
	}
}
