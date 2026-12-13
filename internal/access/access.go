// Package access verifies each account and limits reads to its authorized project.
package access

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
)

var (
	ErrUnauthorized = errors.New("credentials required")
	ErrForbidden    = errors.New("project access denied")
)

// Scope can only be populated after the membership check. The zero value is invalid.
type Scope struct{ project string }

func (s Scope) Project() string { return s.project }
func (s Scope) Valid() bool     { return s.project == "alpha" || s.project == "beta" }

type account struct {
	project string
	digest  [sha256.Size]byte
}

type Accounts struct{ users map[string]account }

func New(alice, ben string) (*Accounts, error) {
	if alice == "" || ben == "" || alice == ben {
		return nil, errors.New("configure distinct non-empty passwords for alice and ben")
	}
	return &Accounts{users: map[string]account{
		"alice": {"alpha", sha256.Sum256([]byte(alice))},
		"ben":   {"beta", sha256.Sum256([]byte(ben))},
	}}, nil
}

func (a *Accounts) Authorize(user, password, project string) (Scope, error) {
	member, exists := a.users[user]
	digest := sha256.Sum256([]byte(password))
	if subtle.ConstantTimeCompare(digest[:], member.digest[:]) != 1 || !exists {
		return Scope{}, ErrUnauthorized
	}
	if member.project != project {
		return Scope{}, ErrForbidden
	}
	return Scope{project: member.project}, nil
}
