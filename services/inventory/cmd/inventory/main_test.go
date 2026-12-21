//go:build unix

// Unix only: the test stops the service with a real SIGTERM.

package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	inventoryv1 "github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1/inventoryv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// TestRun starts the whole service, calls both ports, then sends SIGTERM and checks
// that run returns cleanly (both servers and the sweeper stopped).
func TestRun(t *testing.T) {
	port, internalPort := freePort(t), freePort(t)
	t.Setenv("DATABASE_URL", testdb.DSN(t))
	t.Setenv("PORT", port)
	t.Setenv("INTERNAL_PORT", internalPort)
	t.Setenv("SWEEP_INTERVAL", "50ms")

	done := make(chan error, 1)
	go func() { done <- run(slog.New(slog.DiscardHandler)) }()

	// Public port: wait until it answers.
	healthz := "http://127.0.0.1:" + port + "/healthz"
	deadline := time.Now().Add(10 * time.Second)
	for {
		res, err := http.Get(healthz)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("public port never became ready: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Internal port: a real gRPC call over h2c.
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	c := inventoryv1connect.NewInventoryServiceClient(
		&http.Client{Transport: &http.Transport{Protocols: p}},
		"http://127.0.0.1:"+internalPort, connect.WithGRPC())
	_, err := c.GetHold(context.Background(), connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: uuid.NewString()}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("GetHold over gRPC: %v, want not_found", err)
	}

	// The internal API must not be reachable on the public port.
	res, err := http.Post("http://127.0.0.1:"+port+"/inventory.v1.InventoryService/GetHold",
		"application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("internal API on the public port answered %d, want 404", res.StatusCode)
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v, want nil after SIGTERM", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("run did not return after SIGTERM")
	}
}
