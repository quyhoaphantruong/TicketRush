package main

import "testing"

func TestLoadConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("KAFKA_BROKERS", "a:9092,b:9092")
	t.Setenv("SMTP_ADDR", "")
	t.Setenv("MAIL_FROM", "")
	t.Setenv("PORT", "")
	t.Setenv("USER_URL", "http://user:9090")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.smtpAddr != "localhost:1025" || c.port != "8080" || c.mailFrom == "" || len(c.brokers) != 2 {
		t.Fatalf("defaults: %+v", c)
	}

	t.Setenv("KAFKA_BROKERS", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("no KAFKA_BROKERS: want an error")
	}
	t.Setenv("KAFKA_BROKERS", "a:9092")
	t.Setenv("USER_URL", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("no USER_URL: want an error")
	}
	t.Setenv("USER_URL", "http://user:9090")
	t.Setenv("DATABASE_URL", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("no DATABASE_URL: want an error")
	}
}
