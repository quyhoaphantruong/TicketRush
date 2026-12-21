package main

import (
	"testing"
	"time"
)

func TestRedriverConfig(t *testing.T) {
	t.Setenv("REDRIVE_INTERVAL", "")
	t.Setenv("REDRIVE_BATCH_SIZE", "")
	if cfg, err := redriverConfig(); err != nil || cfg.Interval != 0 || cfg.BatchSize != 0 {
		t.Fatalf("unset: %+v, %v; want zero values (the defaults)", cfg, err)
	}

	t.Setenv("REDRIVE_INTERVAL", "2s")
	t.Setenv("REDRIVE_BATCH_SIZE", "10")
	if cfg, err := redriverConfig(); err != nil || cfg.Interval != 2*time.Second || cfg.BatchSize != 10 {
		t.Fatalf("set: %+v, %v", cfg, err)
	}

	for _, bad := range [][2]string{{"REDRIVE_INTERVAL", "5"}, {"REDRIVE_INTERVAL", "-1s"}, {"REDRIVE_BATCH_SIZE", "0"}} {
		t.Setenv("REDRIVE_INTERVAL", "5s")
		t.Setenv("REDRIVE_BATCH_SIZE", "10")
		t.Setenv(bad[0], bad[1])
		if _, err := redriverConfig(); err == nil {
			t.Fatalf("%s=%q: want an error", bad[0], bad[1])
		}
	}
}
