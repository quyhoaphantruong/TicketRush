package mailer

import (
	"bufio"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is a tiny in-process SMTP server: enough of RFC 5321 for net/smtp's client.
type fakeServer struct {
	ln       net.Listener
	rejectAt string // command whose reply is 554, e.g. "RCPT"

	mu   sync.Mutex
	got  []received
	wg   sync.WaitGroup
	hang bool // accept, then never greet
}

type received struct {
	from, to string
	data     string
}

// startFake starts s (its options set) on a free port.
func startFake(t *testing.T, s *fakeServer) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.ln = ln
	s.wg.Go(s.serve)
	t.Cleanup(func() { ln.Close(); s.wg.Wait() })
	return s
}

func (s *fakeServer) addr() string { return s.ln.Addr().String() }

func (s *fakeServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.handle(conn) })
	}
}

func (s *fakeServer) handle(conn net.Conn) {
	defer conn.Close()
	if s.hang {
		io.Copy(io.Discard, conn) // until the client gives up and closes
		return
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(conn)
	reply := func(s string) { io.WriteString(conn, s+"\r\n") }
	reply("220 fake ESMTP")
	var cur received
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		if verb == s.rejectAt {
			reply("554 rejected")
			continue
		}
		switch verb {
		case "EHLO", "HELO":
			reply("250 fake")
		case "MAIL":
			cur = received{from: strings.TrimPrefix(line, "MAIL FROM:")}
			reply("250 ok")
		case "RCPT":
			cur.to = strings.TrimPrefix(line, "RCPT TO:")
			reply("250 ok")
		case "DATA":
			reply("354 go ahead")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, ".")) // undo dot-stuffing
			}
			cur.data = b.String()
			s.mu.Lock()
			s.got = append(s.got, cur)
			s.mu.Unlock()
			reply("250 queued")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("250 ok") // RSET, NOOP
		}
	}
}

func (s *fakeServer) messages() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]received(nil), s.got...)
}

func TestSMTPSend(t *testing.T) {
	srv := startFake(t, &fakeServer{})
	m, err := NewSMTP(srv.addr(), "TicketRush <no-reply@ticketrush.local>")
	if err != nil {
		t.Fatal(err)
	}
	err = m.Send(context.Background(), Message{
		ID:      "abc-123",
		To:      "user-1@example.test",
		Subject: "Your booking is confirmed – 2 seats",
		Text:    "Hello.\n.\nA line with a dot, and a very long line " + strings.Repeat("x", 120),
		HTML:    "<p>Hello &amp; welcome</p>",
	})
	if err != nil {
		t.Fatal(err)
	}

	got := srv.messages()
	if len(got) != 1 {
		t.Fatalf("server got %d messages, want 1", len(got))
	}
	if got[0].from != "<no-reply@ticketrush.local>" || got[0].to != "<user-1@example.test>" {
		t.Fatalf("envelope from %q to %q", got[0].from, got[0].to)
	}

	msg, err := mail.ReadMessage(strings.NewReader(got[0].data))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != "Your booking is confirmed – 2 seats" {
		t.Fatalf("subject %q, %v", subject, err)
	}
	if id := msg.Header.Get("Message-ID"); id != "<abc-123@ticketrush.local>" {
		t.Fatalf("Message-ID %q", id)
	}
	if to := msg.Header.Get("To"); to != "<user-1@example.test>" {
		t.Fatalf("To %q", to)
	}

	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content type %q, %v", mt, err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	parts := map[string]string{}
	for {
		p, err := mr.NextPart() // decodes quoted-printable
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		parts[ct] = strings.ReplaceAll(string(b), "\r\n", "\n") // line breaks travel as CRLF
	}
	if !strings.Contains(parts["text/plain"], "Hello.\n.\nA line with a dot") || !strings.Contains(parts["text/plain"], strings.Repeat("x", 120)) {
		t.Fatalf("text part %q", parts["text/plain"])
	}
	if parts["text/html"] != "<p>Hello &amp; welcome</p>" {
		t.Fatalf("html part %q", parts["text/html"])
	}
}

func TestSMTPRejected(t *testing.T) {
	srv := startFake(t, &fakeServer{rejectAt: "RCPT"})
	m, _ := NewSMTP(srv.addr(), "no-reply@ticketrush.local")
	err := m.Send(context.Background(), Message{To: "a@example.test", Subject: "s", Text: "t", HTML: "h"})
	if err == nil || !strings.Contains(err.Error(), "RCPT") {
		t.Fatalf("err = %v, want a RCPT error", err)
	}
	if n := len(srv.messages()); n != 0 {
		t.Fatalf("server stored %d messages", n)
	}
}

func TestSMTPTimeout(t *testing.T) {
	srv := startFake(t, &fakeServer{hang: true})
	m, _ := NewSMTP(srv.addr(), "no-reply@ticketrush.local")
	m.Timeout = 200 * time.Millisecond
	start := time.Now()
	err := m.Send(context.Background(), Message{To: "a@example.test"})
	if err == nil {
		t.Fatal("want a timeout error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Send took %v, want about the 200ms timeout", d)
	}
}

func TestSMTPConnectionRefused(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	m, _ := NewSMTP(addr, "no-reply@ticketrush.local")
	if err := m.Send(context.Background(), Message{To: "a@example.test"}); err == nil {
		t.Fatal("want a dial error")
	}
}

func TestNewSMTPValidates(t *testing.T) {
	if _, err := NewSMTP("", "a@b.c"); err == nil {
		t.Fatal("empty addr: want error")
	}
	if _, err := NewSMTP("localhost:1025", "not an address"); err == nil {
		t.Fatal("bad From: want error")
	}
}
