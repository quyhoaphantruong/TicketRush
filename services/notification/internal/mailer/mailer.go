// Package mailer sends emails. Mailer is the port the notification handler uses; SMTP is
// the implementation (Mailpit locally, AWS SES's SMTP endpoint later). Tests use a fake.
package mailer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

// Message is one email with a plain-text and an HTML body.
type Message struct {
	// ID becomes the Message-ID header. Use something stable per event (the Kafka event_id),
	// so a duplicate sent after a crash has the same Message-ID as the first copy.
	ID      string
	To      string
	Subject string
	Text    string
	HTML    string
}

// Mailer sends one message. An error means it may not have been sent; the caller retries.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// SMTP sends over plain SMTP, without auth or TLS. That is what Mailpit speaks locally.
// TODO(phase 5): STARTTLS + auth for SES's SMTP endpoint (or the SES API behind Mailer).
type SMTP struct {
	Addr    string        // host:port
	From    string        // header From, e.g. "TicketRush <no-reply@ticketrush.local>"
	Timeout time.Duration // for the whole conversation; default 10s
	Hello   string        // name sent in EHLO; default "localhost"
	now     func() time.Time
}

// NewSMTP checks from and returns a sender.
func NewSMTP(addr, from string) (*SMTP, error) {
	if addr == "" {
		return nil, errors.New("mailer: empty SMTP address")
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("mailer: bad From %q: %w", from, err)
	}
	return &SMTP{Addr: addr, From: from, Timeout: 10 * time.Second, Hello: "localhost"}, nil
}

// Send dials the server and sends m. The whole exchange is bounded by Timeout and by ctx.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	from, err := mail.ParseAddress(s.From)
	if err != nil {
		return fmt.Errorf("mailer: bad From: %w", err)
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("mailer: bad To %q: %w", m.To, err)
	}
	body, err := s.build(from, to, m)
	if err != nil {
		return err
	}

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", s.Addr)
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", s.Addr, err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	// net/smtp doesn't take a context; closing the conn on cancel unblocks it.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	host, _, _ := net.SplitHostPort(s.Addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("smtp greeting: %w", err)
	}
	defer c.Close()
	hello := s.Hello
	if hello == "" {
		hello = "localhost"
	}
	if err := c.Hello(hello); err != nil {
		return fmt.Errorf("smtp EHLO: %w", err)
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("smtp write body: %w", err)
	}
	// Close sends the final "." and returns the server's answer: the mail is accepted only
	// if this succeeds.
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp end of DATA: %w", err)
	}
	_ = c.Quit() // the mail is already accepted; a failed QUIT changes nothing
	return nil
}

// build renders the RFC 5322 message: headers and a multipart/alternative body (text first,
// so clients that can show HTML pick the last part).
func (s *SMTP) build(from, to *mail.Address, m Message) ([]byte, error) {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	hdr := func(k, v string) { fmt.Fprintf(&buf, "%s: %s\r\n", k, v) }
	hdr("From", from.String())
	hdr("To", to.String())
	hdr("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	hdr("Date", now().UTC().Format(time.RFC1123Z))
	if m.ID != "" {
		hdr("Message-ID", "<"+m.ID+"@"+domain(from.Address)+">")
	}
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	buf.WriteString("\r\n")

	for _, part := range []struct{ ctype, body string }{
		{"text/plain; charset=utf-8", m.Text},
		{"text/html; charset=utf-8", m.HTML},
	} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.ctype},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qw := quotedprintable.NewWriter(pw)
		if _, err := qw.Write([]byte(part.body)); err != nil {
			return nil, err
		}
		if err := qw.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func domain(addr string) string {
	if i := strings.LastIndexByte(addr, '@'); i >= 0 {
		return addr[i+1:]
	}
	return "localhost"
}
