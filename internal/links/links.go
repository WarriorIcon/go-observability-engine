// Package links creates and resolves short codes in one project's PostgreSQL database.
package links

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var (
	ErrNotFound    = errors.New("link not found")
	ErrDestination = errors.New("destination is not allowed on this listener")
)

type Store struct {
	DB *sql.DB
	// AllowPublicDomains is enabled only on the loopback browser listener.
	AllowPublicDomains bool
}

func (s Store) Ready(ctx context.Context) error {
	return s.DB.PingContext(ctx)
}

// Require ASCII DNS labels and a letter-only suffix. This excludes literal IPs,
// numeric host aliases, single-label names and explicit ports.
var domain = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$`)

// Apply the same policy on writes and reads since both listeners share a table.
// These checks only validate syntax. The browser resolves and visits the host.
func (s Store) allowed(destination string) bool {
	u, err := url.Parse(destination)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	for _, r := range destination {
		if r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	if !s.AllowPublicDomains {
		return strings.EqualFold(u.Host, "example.com")
	}
	if len(u.Host) > 253 || !domain.MatchString(u.Host) {
		return false
	}
	suffix := u.Host[strings.LastIndexByte(u.Host, '.')+1:]
	switch strings.ToLower(suffix) {
	case "localhost", "local", "localdomain", "internal", "home", "lan", "arpa",
		"invalid", "test", "example", "onion", "alt":
		return false
	}
	return true
}

func (s Store) Create(ctx context.Context, destination string) (string, error) {
	if !s.allowed(destination) {
		return "", ErrDestination
	}
	for range 3 {
		var raw [9]byte
		rand.Read(raw[:])
		code := base64.RawURLEncoding.EncodeToString(raw[:])
		result, err := s.DB.ExecContext(ctx,
			"INSERT INTO links (code, destination) VALUES ($1, $2) ON CONFLICT (code) DO NOTHING",
			code, destination)
		if err != nil {
			return "", err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return "", err
		}
		if n == 1 {
			return code, nil
		}
	}
	return "", errors.New("could not allocate a unique code")
}

func (s Store) Lookup(ctx context.Context, code string) (string, error) {
	var destination string
	err := s.DB.QueryRowContext(ctx, "SELECT destination FROM links WHERE code = $1", code).Scan(&destination)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrNotFound
	case err != nil:
		return "", err
	case !s.allowed(destination):
		return "", ErrDestination
	}
	return destination, nil
}
