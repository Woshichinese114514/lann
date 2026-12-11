// Package clock provides the time source injected into lann components.
package clock

import "time"

// Clock is the minimal time source used by the engine and discovery manager.
type Clock interface {
	Now() time.Time
}

// Real is the wall clock.
type Real struct{}

// Now returns the current time.
func (Real) Now() time.Time { return time.Now() }
