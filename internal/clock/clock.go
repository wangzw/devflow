// Package clock provides the time source and local timezone conversion for service modules.
package clock

import "time"

// Clock reads the current time and waits for a duration.
type Clock interface {
	// Now returns the current time in UTC without a monotonic clock reading.
	Now() time.Time
	// After returns a channel ready after d; d <= 0 is ready immediately.
	// The value returned on the channel is only a signal and its timezone is unspecified; take the time from Now().
	After(d time.Duration) <-chan time.Time
}

// Real returns a clock that reads the system time.
func Real() Clock {
	return realClock{}
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC().Round(0)
}

func (realClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

// Local converts t to the local timezone for responses; a zero time is returned unchanged.
func Local(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.In(time.Local)
}
