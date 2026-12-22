package account

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

type fakeTokens struct{ issued []uuid.UUID }

func (f *fakeTokens) Issue(id uuid.UUID) (string, int, error) {
	f.issued = append(f.issued, id)
	return "token-for-" + id.String(), 3600, nil
}

func newService(t *testing.T) (*Service, *fakeTokens) {
	t.Helper()
	tokens := &fakeTokens{}
	s, err := NewService(testdb.Pool(t), tokens, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return s, tokens
}

// unique returns a username and email no other test uses.
func unique() (string, string) {
	n := strings.ReplaceAll(uuid.NewString()[:13], "-", "")
	return "u_" + n, fmt.Sprintf("u_%s@example.com", n)
}

func TestRegisterLoginGet(t *testing.T) {
	ctx := context.Background()
	s, tokens := newService(t)
	name, email := unique()

	id, err := s.Register(ctx, name, "  "+strings.ToUpper(email)+" ", "correct horse")
	if err != nil {
		t.Fatal(err)
	}

	tok, exp, err := s.Login(ctx, email, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if tok != "token-for-"+id.String() || exp != 3600 {
		t.Fatalf("Login = %q, %d", tok, exp)
	}
	if len(tokens.issued) != 1 || tokens.issued[0] != id {
		t.Fatalf("issued = %v", tokens.issued)
	}

	u, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != name || u.Email != email {
		t.Fatalf("Get = %+v, want %s / %s (email stored lowercased)", u, name, email)
	}
}

func TestRegisterDuplicates(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	name, email := unique()
	if _, err := s.Register(ctx, name, email, "password1"); err != nil {
		t.Fatal(err)
	}
	other, otherEmail := unique()

	if _, err := s.Register(ctx, other, strings.ToUpper(email), "password1"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("same email, other case: %v, want ErrEmailTaken", err)
	}
	if _, err := s.Register(ctx, strings.ToUpper(name), otherEmail, "password1"); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("same username, other case: %v, want ErrUsernameTaken", err)
	}
}

func TestRegisterValidates(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	name, email := unique()
	cases := map[string][3]string{
		"short username":   {"ab", email, "password1"},
		"space in name":    {"a b c", email, "password1"},
		"display name":     {name, "Hoa <" + email + ">", "password1"},
		"no domain dot":    {name, "hoa@localhost", "password1"},
		"not an email":     {name, "hoa", "password1"},
		"short password":   {name, email, "short"},
		"73-byte password": {name, email, strings.Repeat("x", 73)},
	}
	for label, c := range cases {
		if _, err := s.Register(ctx, c[0], c[1], c[2]); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v, want ErrInvalidInput", label, err)
		}
	}
}

func TestLoginFailuresLookTheSame(t *testing.T) {
	ctx := context.Background()
	s, tokens := newService(t)
	name, email := unique()
	if _, err := s.Register(ctx, name, email, "password1"); err != nil {
		t.Fatal(err)
	}
	_, unknown := unique()

	for label, c := range map[string][2]string{
		"wrong password": {email, "password2"},
		"unknown email":  {unknown, "password1"},
		"empty":          {"", ""},
	} {
		if _, _, err := s.Login(ctx, c[0], c[1]); err != ErrInvalidCredentials {
			t.Errorf("%s: %v, want exactly ErrInvalidCredentials", label, err)
		}
	}
	if len(tokens.issued) != 0 {
		t.Fatalf("issued tokens on failed logins: %v", tokens.issued)
	}
}

func TestGetUnknown(t *testing.T) {
	s, _ := newService(t)
	if _, err := s.Get(context.Background(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}
