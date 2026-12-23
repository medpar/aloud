package social

import (
	"errors"
	"fmt"
	"time"
)

// Kind says what the core should do about an error.
type Kind string

const (
	// Invalid: the request can never work as is. Not retried.
	Invalid Kind = "invalid"
	// Auth: the token is dead or lacks permission. The account needs reconnecting.
	Auth Kind = "auth"
	// RateLimit: try again after RetryAfter.
	RateLimit Kind = "rate_limit"
	// Transient: the network failed. Retried with backoff.
	Transient Kind = "transient"
	// Uncertain: the request was sent but no answer came back, so the post may
	// be live. Never retried automatically: a person must look first.
	Uncertain Kind = "uncertain"
	// Unsupported: this network or connection type cannot do it.
	Unsupported Kind = "unsupported"
)

// Error is what adapters return. Message is shown to people as is, so it says
// what went wrong in plain words; Fix says what to do about it.
type Error struct {
	Kind       Kind
	Message    string
	Fix        string
	Status     int    // HTTP status, when there was one
	Code       string // the network's own error code
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	if e.Fix != "" {
		return e.Message + " " + e.Fix
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// Errf builds an Error.
func Errf(k Kind, format string, args ...any) *Error {
	return &Error{Kind: k, Message: fmt.Sprintf(format, args...)}
}

// WithFix adds advice.
func (e *Error) WithFix(fix string) *Error { e.Fix = fix; return e }

// KindOf returns the kind of err. Unknown errors count as Transient.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return Transient
}

// ErrUnsupported is returned when a connection type lacks a feature its
// network has, for example DMs on an account connected through a relay.
func ErrUnsupported(what string) *Error {
	return Errf(Unsupported, "%s is not available for this account.", what)
}

// UseOAuth is returned by Login when the given fields are only parameters for
// the consent screen (for example a server address), so AuthURL comes next.
var UseOAuth = errors.New("continue with the consent screen")
