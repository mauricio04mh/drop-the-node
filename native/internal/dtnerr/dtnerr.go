// Package dtnerr defines the error classes shared by clients and stores
// (principle P5). Each class tells the caller what to do next, not just that
// something failed, so every error crossing a process boundary must keep its
// class and its fields.
package dtnerr

import (
	"errors"
	"fmt"
)

// Class names an error class. The names are part of the contract.
type Class string

const (
	ClassInvalid        Class = "Invalid"
	ClassNotFound       Class = "NotFound"
	ClassUnavailable    Class = "Unavailable"
	ClassCorrupt        Class = "Corrupt"
	ClassConflict       Class = "Conflict"
	ClassForbidden      Class = "Forbidden"
	ClassNotImplemented Class = "NotImplemented"
)

// Error is the only error type the system returns across its components.
type Error struct {
	Class   Class
	Message string
	OpID    string
	// Withdrawn tells apart, for a NotFound track, "never existed" from "withdrawn".
	Withdrawn bool
	// Saturated marks an Unavailable from a store at its concurrency limit: the
	// store is alive, so the failure detector must not count it as a failure.
	Saturated bool
}

func (e *Error) Error() string {
	if e.OpID == "" {
		return fmt.Sprintf("%s: %s", e.Class, e.Message)
	}
	return fmt.Sprintf("%s: %s [op %s]", e.Class, e.Message, e.OpID)
}

// Is makes errors.Is(err, dtnerr.Invalid("")) match on the class alone.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.Class == e.Class
}

func newf(class Class, format string, args ...any) *Error {
	return &Error{Class: class, Message: fmt.Sprintf(format, args...)}
}

// Invalid: the request is malformed. Repeating it unchanged fails the same way.
func Invalid(format string, args ...any) *Error { return newf(ClassInvalid, format, args...) }

// NotFound: the object or track does not exist, and the answer is definitive.
func NotFound(format string, args ...any) *Error { return newf(ClassNotFound, format, args...) }

// Unavailable: temporary failure; retry later or elsewhere. On writes the
// outcome is uncertain.
func Unavailable(format string, args ...any) *Error { return newf(ClassUnavailable, format, args...) }

// Saturated: Unavailable because a store is at its concurrency limit.
func Saturated(format string, args ...any) *Error {
	e := newf(ClassUnavailable, format, args...)
	e.Saturated = true
	return e
}

// Corrupt: a stored copy does not match its hash. Discard it and use another
// replica. Internal: the client library never returns it to a user.
func Corrupt(format string, args ...any) *Error { return newf(ClassCorrupt, format, args...) }

// Conflict: the request contradicts the current state.
func Conflict(format string, args ...any) *Error { return newf(ClassConflict, format, args...) }

// Forbidden: the caller's role does not allow the operation. Nothing was applied.
func Forbidden(format string, args ...any) *Error { return newf(ClassForbidden, format, args...) }

// NotImplemented: the operation does not exist yet. Do not retry.
func NotImplemented(format string, args ...any) *Error {
	return newf(ClassNotImplemented, format, args...)
}

// WithOp returns e with its operation id set.
func (e *Error) WithOp(opID string) *Error {
	c := *e
	c.OpID = opID
	return &c
}

// ClassOf returns the class of err, or "" if err is not an *Error.
func ClassOf(err error) Class {
	var e *Error
	if errors.As(err, &e) {
		return e.Class
	}
	return ""
}

// IsSaturated reports whether err is an Unavailable caused by saturation.
func IsSaturated(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Class == ClassUnavailable && e.Saturated
}
