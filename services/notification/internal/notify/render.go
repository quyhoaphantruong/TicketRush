package notify

import (
	"bytes"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"strings"
	texttemplate "text/template"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/mailer"
)

// Event types on booking.events that get an email. Others are skipped.
const (
	EventBookingConfirmed = "BookingConfirmed"
	EventBookingCancelled = "BookingCancelled"
	EventBookingExpired   = "BookingExpired"
	EventBookingRefunded  = "BookingRefunded"
)

// Payload is the payload of every booking event (booking's bookingPayload).
type Payload struct {
	BookingID  uuid.UUID   `json:"booking_id"`
	UserID     uuid.UUID   `json:"user_id"`
	EventID    uuid.UUID   `json:"event_id"` // the concert/show, not the Kafka message
	HoldID     uuid.UUID   `json:"hold_id"`
	SeatIDs    []uuid.UUID `json:"seat_ids"`
	TotalCents int64       `json:"total_cents"`
	Currency   string      `json:"currency"`
	Status     string      `json:"status"`
	Reason     string      `json:"reason,omitempty"` // BookingCancelled only
	Paid       bool        `json:"paid"`
}

// subjects are text/template strings, one per event type. Being in this map is what makes
// an event type send an email.
var subjects = map[string]string{
	EventBookingConfirmed: "Your tickets are confirmed (booking {{.ShortID}})",
	EventBookingCancelled: "Your booking {{.ShortID}} was cancelled",
	EventBookingExpired:   "Your booking {{.ShortID}} expired",
	EventBookingRefunded:  "Your refund for booking {{.ShortID}}",
}

// reasons turn BookingCancelled's reason code into a sentence for the customer.
var reasons = map[string]string{
	"USER_CANCELLED": "You cancelled it.",
	"SEATS_LOST":     "We couldn't keep your seats: the hold ran out before the payment arrived.",
	"HOLD_RELEASED":  "Your seat hold was released before the payment finished.",
}

//go:embed templates
var templateFS embed.FS

type tmplSet struct {
	subject *texttemplate.Template
	text    *texttemplate.Template
	html    *htmltemplate.Template
}

// templates are parsed once at start; a broken template panics at init, so it can't ship.
var templates = mustParse()

func mustParse() map[string]tmplSet {
	out := make(map[string]tmplSet, len(subjects))
	for typ, subj := range subjects {
		out[typ] = tmplSet{
			subject: texttemplate.Must(texttemplate.New("subject").Option("missingkey=error").Parse(subj)),
			text: texttemplate.Must(texttemplate.New(typ+".txt").Option("missingkey=error").
				ParseFS(templateFS, "templates/"+typ+".txt", "templates/details.txt")),
			html: htmltemplate.Must(htmltemplate.New("layout").Option("missingkey=error").
				ParseFS(templateFS, "templates/layout.html", "templates/"+typ+".html")),
		}
	}
	return out
}

// Recipient is who an email goes to: the booking's user, as the user service knows them.
type Recipient struct {
	Email    string
	Username string
}

// emailData is what the templates see.
type emailData struct {
	Subject   string
	Username  string
	BookingID string
	ShortID   string // first 8 characters of the booking ID, for subjects
	EventID   string
	Seats     int
	Total     string // "125.00 USD"
	Reason    string // a sentence, or "" if the code is unknown
	Paid      bool
}

// Handles reports whether eventType gets an email.
func Handles(eventType string) bool {
	_, ok := templates[eventType]
	return ok
}

// Render builds the email for one event to one recipient. messageID is the Kafka event_id;
// it becomes the email's Message-ID.
func Render(eventType string, messageID uuid.UUID, p Payload, to Recipient) (mailer.Message, error) {
	t, ok := templates[eventType]
	if !ok {
		return mailer.Message{}, fmt.Errorf("no template for %s", eventType)
	}
	if to.Email == "" {
		return mailer.Message{}, fmt.Errorf("render %s: no recipient address", eventType)
	}
	d := emailData{
		Username:  to.Username,
		BookingID: p.BookingID.String(),
		ShortID:   p.BookingID.String()[:8],
		EventID:   p.EventID.String(),
		Seats:     len(p.SeatIDs),
		Total:     FormatMoney(p.TotalCents, p.Currency),
		Reason:    reasons[p.Reason],
		Paid:      p.Paid,
	}
	var subj, text, html bytes.Buffer
	if err := t.subject.Execute(&subj, d); err != nil {
		return mailer.Message{}, fmt.Errorf("render %s subject: %w", eventType, err)
	}
	d.Subject = subj.String()
	if err := t.text.Execute(&text, d); err != nil {
		return mailer.Message{}, fmt.Errorf("render %s text: %w", eventType, err)
	}
	if err := t.html.Execute(&html, d); err != nil {
		return mailer.Message{}, fmt.Errorf("render %s html: %w", eventType, err)
	}
	return mailer.Message{
		ID:      messageID.String(),
		To:      to.Email,
		Subject: d.Subject,
		Text:    tidy(greeting(to.Username) + text.String()),
		HTML:    html.String(),
	}, nil
}

// greeting opens the plain-text email ("Hi hoa,"). The HTML layout has its own.
func greeting(username string) string {
	if username == "" {
		return "Hi,\n\n"
	}
	return "Hi " + username + ",\n\n"
}

// FormatMoney writes minor units as "12.50 USD". Every currency booking uses today has two
// decimals.
func FormatMoney(cents int64, currency string) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d %s", sign, cents/100, cents%100, strings.ToUpper(currency))
}

// tidy trims trailing spaces and squeezes runs of blank lines that {{if}} blocks leave behind.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if l == "" {
			if blank || len(out) == 0 {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}
