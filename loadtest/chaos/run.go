package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// What a purchase does after the booking exists.
const (
	actPay       = "pay"        // pay, keep the ticket
	actPayCancel = "pay-cancel" // pay, then cancel (refund path, inventory frees BOOKED seats)
	actUnpaid    = "unpaid"     // never pay: the 10-minute timer must expire it
	actCancel    = "cancel"     // cancel before paying
)

type runConfig struct {
	inventoryURL, bookingURL string
	inventoryDB              string
	composeFile              string
	purchases, concurrency   int
	seats                    int
	mix                      map[string]int
	kill                     []string
	killEvery                time.Duration
	downMin, downMax         time.Duration
	stepBudget               time.Duration
	expectOut                string
	eventOut                 string
}

func runCmd(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var c runConfig
	fs.StringVar(&c.inventoryURL, "inventory-url", "http://localhost:8080", "inventory public API")
	fs.StringVar(&c.bookingURL, "booking-url", "http://localhost:8082", "booking public API (with DEV_FAKE_PAYMENTS=true)")
	fs.StringVar(&c.inventoryDB, "inventory-db", env("INVENTORY_DB_URL", "postgres://ticketrush:ticketrush@localhost:5432/inventory?sslmode=disable"), "inventory database, to seed a fresh event for this run")
	fs.StringVar(&c.composeFile, "compose-file", "docker-compose.yml", "the compose file whose services are killed")
	fs.IntVar(&c.purchases, "purchases", 200, "number of purchases")
	fs.IntVar(&c.concurrency, "concurrency", 20, "purchases in flight at once")
	fs.IntVar(&c.seats, "seats", 0, "seats in the event (default: same as -purchases, so buyers compete for seats)")
	mix := fs.String("mix", "pay=50,pay-cancel=15,unpaid=20,cancel=15", "weights of what each purchase does after booking")
	kill := fs.String("kill", "payment,booking,inventory", "compose services to kill and restart (empty: no chaos)")
	fs.DurationVar(&c.killEvery, "kill-every", 15*time.Second, "average time between kills (randomised ±50%)")
	fs.DurationVar(&c.downMin, "down-min", 2*time.Second, "shortest time a killed service stays down")
	fs.DurationVar(&c.downMax, "down-max", 10*time.Second, "longest time a killed service stays down")
	fs.DurationVar(&c.stepBudget, "step-budget", 90*time.Second, "how long one step (hold, book, pay, cancel) is retried while services are down")
	fs.StringVar(&c.expectOut, "expect-out", "chaos-expectations.jsonl", "where to write what the driver saw, for `check -expect`")
	fs.StringVar(&c.eventOut, "event-out", "", "also write the seeded event ID to this file")
	_ = fs.Parse(args)

	var err error
	if c.mix, err = parseMix(*mix); err != nil {
		fmt.Fprintf(os.Stderr, "-mix: %v\n", err)
		return exitError
	}
	if c.seats <= 0 {
		c.seats = c.purchases
	}
	if *kill != "" {
		c.kill = strings.Split(*kill, ",")
	}
	if err := drive(ctx, c); err != nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		return exitError
	}
	return exitOK
}

func drive(ctx context.Context, c runConfig) error {
	client := &http.Client{Timeout: 10 * time.Second}
	for _, u := range []string{c.inventoryURL, c.bookingURL} {
		if err := healthy(ctx, client, u); err != nil {
			return fmt.Errorf("%s is not answering (is `docker compose --profile app up` running?): %w", u, err)
		}
	}

	eventID, seats, err := seedEvent(ctx, c.inventoryDB, c.seats)
	if err != nil {
		return fmt.Errorf("seed event: %w", err)
	}
	fmt.Printf("seeded event %s with %d seats\n", eventID, len(seats))
	if c.eventOut != "" {
		if err := os.WriteFile(c.eventOut, []byte(eventID.String()+"\n"), 0o644); err != nil {
			return err
		}
	}

	victims, err := killable(ctx, c.composeFile, c.kill)
	if err != nil {
		return err
	}

	// The chaos monkey runs while purchases are in flight.
	monkeyCtx, stopMonkey := context.WithCancel(ctx)
	var monkey sync.WaitGroup
	if len(victims) > 0 {
		fmt.Printf("chaos: killing %s about every %s\n", strings.Join(victims, ", "), c.killEvery)
		monkey.Go(func() { chaosMonkey(monkeyCtx, c, victims) })
	}

	d := &driver{cfg: c, http: client, eventID: eventID, seats: seats, outcomes: map[string]int{}}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range c.concurrency {
		workers.Go(func() {
			for range jobs {
				d.purchase(ctx)
			}
		})
	}
	start := time.Now()
	for i := range c.purchases {
		select {
		case jobs <- i:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	workers.Wait()
	stopMonkey()
	monkey.Wait()
	// Whatever happened, leave every service running.
	for _, s := range victims {
		compose(context.Background(), c.composeFile, "start", s)
	}

	fmt.Printf("\n%d purchases in %s\n", c.purchases, time.Since(start).Round(time.Second))
	keys := make([]string, 0, len(d.outcomes))
	for k := range d.outcomes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("  %-40s %d\n", k, d.outcomes[k])
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range d.expect {
		_ = enc.Encode(e)
	}
	if err := os.WriteFile(c.expectOut, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d expectations to %s\n", len(d.expect), c.expectOut)
	return ctx.Err()
}

type driver struct {
	cfg     runConfig
	http    *http.Client
	eventID uuid.UUID
	seats   []uuid.UUID

	mu       sync.Mutex
	outcomes map[string]int
	expect   []Expectation
}

func (d *driver) outcome(name string) {
	d.mu.Lock()
	d.outcomes[name]++
	d.mu.Unlock()
}

func (d *driver) expectFinal(booking uuid.UUID, why string, allowed ...string) {
	d.mu.Lock()
	d.expect = append(d.expect, Expectation{BookingID: booking, EventID: d.eventID, Why: why, AllowedFinal: allowed})
	d.mu.Unlock()
}

// purchase is one buyer: hold → booking → pay / cancel / walk away. Each step is retried
// with the same Idempotency-Key while services are down; a step that is refused ends it.
func (d *driver) purchase(ctx context.Context) {
	user := uuid.New()
	act := pickWeighted(d.cfg.mix)
	n := 1 + rand.IntN(2)
	seats := make([]uuid.UUID, 0, n)
	for _, i := range rand.Perm(len(d.seats))[:min(n, len(d.seats))] {
		seats = append(seats, d.seats[i])
	}

	// 1. Hold.
	var hold struct {
		HoldID uuid.UUID `json:"hold_id"`
	}
	st, code, err := d.call(ctx, http.MethodPost, d.cfg.inventoryURL+"/api/v1/holds", user, uuid.NewString(),
		map[string]any{"event_id": d.eventID, "seat_ids": seats}, &hold)
	if err != nil {
		d.outcome("hold: gave up (" + shortErr(err) + ")")
		return
	}
	if st != http.StatusCreated && st != http.StatusOK {
		d.outcome("hold: " + code)
		return
	}
	pause(1500 * time.Millisecond)

	// 2. Booking.
	var bk struct {
		BookingID uuid.UUID `json:"booking_id"`
		Status    string    `json:"status"`
	}
	st, code, err = d.call(ctx, http.MethodPost, d.cfg.bookingURL+"/api/v1/bookings", user, uuid.NewString(),
		map[string]any{"hold_id": hold.HoldID}, &bk)
	if err != nil {
		d.outcome("booking: gave up (" + shortErr(err) + ")")
		return
	}
	if st != http.StatusCreated && st != http.StatusOK {
		d.outcome("booking: " + code)
		return
	}
	pause(3 * time.Second)

	switch act {
	case actUnpaid:
		d.outcome("unpaid: left to expire")
		d.expectFinal(bk.BookingID, "never paid", "EXPIRED", "CANCELLED")
		return
	case actCancel:
		d.cancel(ctx, user, bk.BookingID, "unpaid", "CANCELLED")
		return
	}

	// 3. Pay (dev endpoint: plays a successful Stripe payment).
	var paid struct {
		Status string `json:"status"`
	}
	st, code, err = d.call(ctx, http.MethodPost, d.cfg.bookingURL+"/dev/bookings/"+bk.BookingID.String()+"/pay", user, "", nil, &paid)
	switch {
	case err != nil:
		d.outcome("pay: gave up (" + shortErr(err) + ")")
		return
	case st == http.StatusConflict:
		// The payment was cancelled (timer, hold gone) or forgotten (booking restarted with fake payments).
		d.outcome("pay: " + code)
		d.expectFinal(bk.BookingID, "pay refused with "+code, "EXPIRED", "CANCELLED")
		return
	case st != http.StatusOK:
		d.outcome("pay: " + code)
		return
	}
	switch paid.Status {
	case "CONFIRMED":
	case "CANCELLED", "REFUNDED": // paid, but the seats were lost: refund
		d.outcome("pay: seats lost, refunded")
		d.expectFinal(bk.BookingID, "pay answered "+paid.Status, "CANCELLED", "REFUNDED")
		return
	default:
		d.outcome("pay: answered " + paid.Status)
		return
	}

	if act == actPay {
		d.outcome("pay: CONFIRMED")
		d.expectFinal(bk.BookingID, "pay answered CONFIRMED", "CONFIRMED")
		return
	}
	pause(3 * time.Second)
	d.cancel(ctx, user, bk.BookingID, "paid", "CANCELLED", "REFUNDED")
}

func (d *driver) cancel(ctx context.Context, user, booking uuid.UUID, label string, allowed ...string) {
	var res struct {
		Status string `json:"status"`
	}
	st, code, err := d.call(ctx, http.MethodPost, d.cfg.bookingURL+"/api/v1/bookings/"+booking.String()+"/cancel", user, "", nil, &res)
	switch {
	case err != nil:
		d.outcome("cancel " + label + ": gave up (" + shortErr(err) + ")")
	case st == http.StatusAccepted:
		d.outcome("cancel " + label + ": " + res.Status)
		d.expectFinal(booking, "cancel ("+label+") answered 202 "+res.Status, allowed...)
	default:
		d.outcome("cancel " + label + ": " + code)
	}
}

// call sends one request and retries it while the service is down or answers 5xx, for at
// most the step budget. It returns the last status and error code; err only if it gave up.
func (d *driver) call(ctx context.Context, method, url string, user uuid.UUID, idemKey string, body, out any) (int, string, error) {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	deadline := time.Now().Add(d.cfg.stepBudget)
	backoff := 250 * time.Millisecond
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("X-User-ID", user.String())
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		resp, err := d.http.Do(req)
		if err == nil {
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode < 500 {
				var e struct {
					Code string `json:"code"`
				}
				if resp.StatusCode >= 300 {
					_ = json.Unmarshal(data, &e)
					if e.Code == "" {
						e.Code = strconv.Itoa(resp.StatusCode)
					}
				} else if out != nil {
					_ = json.Unmarshal(data, out)
				}
				return resp.StatusCode, e.Code, nil
			}
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		if ctx.Err() != nil {
			return 0, "", ctx.Err()
		}
		if time.Now().Add(backoff).After(deadline) {
			return 0, "", lastErr
		}
		time.Sleep(backoff)
		backoff = min(backoff*2, 2*time.Second)
	}
}

func healthy(ctx context.Context, c *http.Client, base string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: HTTP %d", resp.StatusCode)
	}
	return nil
}

// seedEvent creates a fresh event with n seats in inventory, so each run has its own seats
// and the check can be limited to them (-event).
func seedEvent(ctx context.Context, dbURL string, n int) (uuid.UUID, []uuid.UUID, error) {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return uuid.Nil, nil, err
	}
	defer conn.Close(context.Background())
	event := uuid.New()
	rows, err := conn.Query(ctx, `
		INSERT INTO tickets (event_id, seat_id, price_cents, currency)
		SELECT $1, gen_random_uuid(), 5000, 'USD' FROM generate_series(1, $2)
		RETURNING seat_id`, event, n)
	if err != nil {
		return uuid.Nil, nil, err
	}
	seats, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	return event, seats, err
}

// killable keeps the requested services that the compose file defines (with the app profile),
// so the script works before every Phase 2 service exists.
func killable(ctx context.Context, file string, want []string) ([]string, error) {
	if len(want) == 0 {
		return nil, nil
	}
	out, err := exec.CommandContext(ctx, "docker", "compose", "-f", file, "--profile", "app", "config", "--services").Output()
	if err != nil {
		return nil, fmt.Errorf("docker compose config --services: %w", err)
	}
	defined := strings.Fields(string(out))
	var got []string
	for _, s := range want {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !slices.Contains(defined, s) {
			fmt.Printf("chaos: compose has no service %q, not killing it\n", s)
			continue
		}
		got = append(got, s)
	}
	return got, nil
}

func chaosMonkey(ctx context.Context, c runConfig, victims []string) {
	for {
		wait := time.Duration(float64(c.killEvery) * (0.5 + rand.Float64()))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		s := victims[rand.IntN(len(victims))]
		down := c.downMin + time.Duration(rand.Int64N(int64(c.downMax-c.downMin)+1))
		fmt.Printf("%s chaos: kill %s for %s\n", time.Now().Format("15:04:05"), s, down.Round(time.Second))
		compose(context.Background(), c.composeFile, "kill", s)
		select {
		case <-ctx.Done():
		case <-time.After(down):
		}
		// Always start it again, even when the run is ending.
		compose(context.Background(), c.composeFile, "start", s)
		fmt.Printf("%s chaos: started %s\n", time.Now().Format("15:04:05"), s)
	}
}

func compose(ctx context.Context, file string, verb, service string) {
	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", file, "--profile", "app", verb, service)
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "docker compose %s %s: %v\n%s", verb, service, err, out)
	}
}

func parseMix(s string) (map[string]int, error) {
	m := map[string]int{}
	for part := range strings.SplitSeq(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, fmt.Errorf("%q is not name=weight", part)
		}
		if !slices.Contains([]string{actPay, actPayCancel, actUnpaid, actCancel}, k) {
			return nil, fmt.Errorf("unknown action %q (pay, pay-cancel, unpaid, cancel)", k)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("weight of %s must be a number >= 0", k)
		}
		m[k] = n
	}
	total := 0
	for _, n := range m {
		total += n
	}
	if total == 0 {
		return nil, errors.New("all weights are 0")
	}
	return m, nil
}

func pickWeighted(m map[string]int) string {
	keys := make([]string, 0, len(m))
	total := 0
	for k, n := range m {
		keys = append(keys, k)
		total += n
	}
	sort.Strings(keys)
	r := rand.IntN(total)
	for _, k := range keys {
		if r < m[k] {
			return k
		}
		r -= m[k]
	}
	return keys[len(keys)-1]
}

func pause(max time.Duration) {
	time.Sleep(time.Duration(rand.Int64N(int64(max))))
}

func shortErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "connection refused"):
		return "connection refused"
	case strings.Contains(s, "Timeout"), strings.Contains(s, "deadline"):
		return "timeout"
	case strings.Contains(s, "EOF"), strings.Contains(s, "reset"):
		return "connection dropped"
	}
	return s
}
