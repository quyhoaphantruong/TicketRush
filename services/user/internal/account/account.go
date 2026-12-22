// Package account is the user service's domain: sign-up, login and profile lookup.
package account

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/db"
)

// DefaultCost is the bcrypt cost for new passwords: about 250 ms per hash on a laptop,
// slow enough to make guessing expensive, fast enough for a login.
const DefaultCost = 12

// Limits on input (docs/03-api-design.md, POST /auth/register).
const (
	MinPassword = 8
	MaxPassword = 72 // bcrypt reads only the first 72 bytes; refuse more rather than ignore it
	maxEmail    = 254
)

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{3,32}$`)

var (
	// ErrInvalidInput wraps a message that is safe to show the client.
	ErrInvalidInput = errors.New("invalid input")
	// ErrEmailTaken / ErrUsernameTaken: another account already has it (ignoring case).
	ErrEmailTaken    = errors.New("email already registered")
	ErrUsernameTaken = errors.New("username already taken")
	// ErrInvalidCredentials is the same for an unknown email and a wrong password, so a
	// login can't be used to find out who has an account.
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrNotFound: no user has this ID.
	ErrNotFound = errors.New("user not found")
)

// The unique indexes from db/migrations/000001_init.up.sql.
const (
	usernameIndex = "users_username_lower_key"
	emailIndex    = "users_email_lower_key"
)

// User is an account without its password hash.
type User struct {
	ID       uuid.UUID
	Username string
	Email    string
}

// Tokens issues access tokens. *token.Signer implements it.
type Tokens interface {
	Issue(userID uuid.UUID) (token string, expiresIn int, err error)
}

// Service holds the accounts.
type Service struct {
	q      *db.Queries
	tokens Tokens
	cost   int
	// dummyHash is compared against when the email is unknown, so that path costs the
	// same bcrypt work as a wrong password.
	dummyHash []byte
}

// NewService returns a Service. cost is the bcrypt cost (DefaultCost in production; tests
// use bcrypt.MinCost to stay fast).
func NewService(pool *pgxpool.Pool, tokens Tokens, cost int) (*Service, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte("not-a-real-password"), cost)
	if err != nil {
		return nil, err
	}
	return &Service{q: db.New(pool), tokens: tokens, cost: cost, dummyHash: dummy}, nil
}

// Register creates an account and returns its ID.
func (s *Service) Register(ctx context.Context, username, email, password string) (uuid.UUID, error) {
	username = strings.TrimSpace(username)
	email, err := normalizeEmail(email)
	if err != nil {
		return uuid.Nil, err
	}
	if !usernameRE.MatchString(username) {
		return uuid.Nil, fmt.Errorf("%w: username must be 3-32 letters, digits, _ or -", ErrInvalidInput)
	}
	if len(password) < MinPassword || len(password) > MaxPassword {
		return uuid.Nil, fmt.Errorf("%w: password must be %d-%d bytes", ErrInvalidInput, MinPassword, MaxPassword)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return uuid.Nil, fmt.Errorf("hash password: %w", err)
	}
	id := uuid.New()
	err = s.q.CreateUser(ctx, db.CreateUserParams{ID: id, Username: username, Email: email, PasswordHash: string(hash)})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
		switch pgErr.ConstraintName {
		case emailIndex:
			return uuid.Nil, ErrEmailTaken
		case usernameIndex:
			return uuid.Nil, ErrUsernameTaken
		}
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("create user: %w", err)
	}
	return id, nil
}

// Login checks the password and returns an access token and its lifetime in seconds.
func (s *Service) Login(ctx context.Context, email, password string) (string, int, error) {
	// A malformed email can't be registered, but it still takes the slow path below, so
	// "bad format" and "no such user" look the same from outside.
	email = strings.ToLower(strings.TrimSpace(email))
	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password))
		return "", 0, ErrInvalidCredentials
	}
	if err != nil {
		return "", 0, fmt.Errorf("get user: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return "", 0, ErrInvalidCredentials
	}
	return s.tokens.Issue(u.ID)
}

// Get returns a user's profile.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (User, error) {
	u, err := s.q.GetUser(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return User{ID: u.ID, Username: u.Username, Email: u.Email}, nil
}

// normalizeEmail accepts a bare address ("a@b.c", no display name) and lowercases it.
// Lowercasing the local part is technically wrong (RFC 5321), but no mail provider people
// use treats case as different, and it stops "A@x.com" and "a@x.com" being two accounts.
func normalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || len(s) > maxEmail || !strings.Contains(s[strings.LastIndexByte(s, '@')+1:], ".") {
		return "", fmt.Errorf("%w: email is not valid", ErrInvalidInput)
	}
	return strings.ToLower(s), nil
}
