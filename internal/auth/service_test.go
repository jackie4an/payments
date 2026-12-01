package auth_test

import (
	"crypto/ed25519"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackie4an/payments/internal/auth"
	"github.com/jackie4an/payments/internal/platform/authn"
	"github.com/jackie4an/payments/internal/platform/postgres"
)

// newService returns a Service on the database in AUTH_TEST_DATABASE_URL,
// with a new key pair, and a verifier for its access tokens. Without the
// database the test is skipped
func newService(t *testing.T) (*auth.Service, *authn.Verifier) {
	t.Helper()

	dsn := os.Getenv("AUTH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("AUTH_TEST_DATABASE_URL not set, skipping integration test")
	}

	pool, err := postgres.NewPool(t.Context(), dsn, 4)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	pub, key, _ := ed25519.GenerateKey(nil)
	svc := auth.NewService(pool, auth.NewSigner(key, 15*time.Minute), 24*time.Hour)

	return svc, authn.NewVerifier(pub)
}

// newUser registers a user with a new email address, and returns it
func newUser(t *testing.T, svc *auth.Service) string {
	t.Helper()

	email := uuid.NewString() + "@example.com"
	if _, err := svc.Register(t.Context(), email, password); err != nil {
		t.Fatalf("register: %v", err)
	}

	return email
}

// login logs the user in, and returns the tokens
func login(t *testing.T, svc *auth.Service, email string) auth.Tokens {
	t.Helper()

	tokens, err := svc.Login(t.Context(), email, password)
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	return tokens
}

func TestLogin(t *testing.T) {
	t.Parallel()

	svc, verifier := newService(t)
	email := newUser(t, svc)

	tests := []struct {
		name     string
		email    string
		password string
		err      error
	}{
		{
			"right password",
			email,
			password,
			nil,
		},
		{
			"email in capitals",
			strings.ToUpper(email),
			password,
			nil,
		},
		{
			"wrong password",
			email,
			password + "1",
			auth.ErrInvalidCredentials,
		},
		{
			"wrong email",
			"a" + email,
			password,
			auth.ErrInvalidCredentials,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens, err := svc.Login(t.Context(), tt.email, tt.password)
			if !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if err == nil {
				if _, err := verifier.Verify(tokens.Access); err != nil {
					t.Errorf("access token: %v", err)
				}
			}
		})
	}
}

func TestRefreshRotation(t *testing.T) {
	t.Parallel()

	svc, _ := newService(t)
	t1 := login(t, svc, newUser(t, svc))

	t2, err := svc.Refresh(t.Context(), t1.Refresh)
	if err != nil || t1.Refresh == t2.Refresh {
		t.Fatalf("refresh: %v, or the refresh token wasn't rotated", err)
	}
	t3, err := svc.Refresh(t.Context(), t2.Refresh)
	if err != nil {
		t.Fatalf("second refresh: %v", err)
	}

	// Logging out end the chain
	if err := svc.Logout(t.Context(), t3.Refresh); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if _, err := svc.Refresh(
		t.Context(),
		t3.Refresh,
	); !errors.Is(
		err,
		auth.ErrInvalidRefreshToken,
	) {
		t.Errorf("refresh after logout: err = %v, want ErrInvalidRefreshToken", err)
	}
}

func TestRefreshReuse(t *testing.T) {
	t.Parallel()

	svc, _ := newService(t)
	email := newUser(t, svc)
	stolen := login(t, svc, email)
	laptop := login(t, svc, email)

	// The real client refreshes. Then the thief tries the old token
	current, err := svc.Refresh(t.Context(), stolen.Refresh)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := svc.Refresh(
		t.Context(),
		stolen.Refresh,
	); !errors.Is(
		err,
		auth.ErrInvalidRefreshToken,
	) {
		t.Errorf("reused token: err = %v, want ErrInvalidRefreshToken", err)
	}

	// The reuse revoked the whole family, so the current token is dead too
	if _, err := svc.Refresh(
		t.Context(),
		current.Refresh,
	); !errors.Is(
		err,
		auth.ErrInvalidRefreshToken,
	) {
		t.Errorf("current token after reuse: err = %v, want ErrInvalidRefreshToken", err)
	}

	// But only that family: the laptop's session is fine
	if _, err := svc.Refresh(t.Context(), laptop.Refresh); err != nil {
		t.Errorf("other session: %v", err)
	}
}
