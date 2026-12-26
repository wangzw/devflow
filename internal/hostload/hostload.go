// Package hostload samples local machine load for the ledger and reconcile modules.
package hostload

import (
	"errors"
	"math"
)

// ErrUnsupported is returned on platforms that do not support local load sampling.
var ErrUnsupported = errors.New("host load sampling is unsupported on this platform")

// Sample is one reading of local machine load.
type Sample struct {
	Load1             float64
	CPUs              int
	MemAvailableRatio float64
}

// Sampler reads local machine load.
type Sampler interface {
	Sample() (Sample, error)
}

// Fixed returns Value and Err unchanged.
type Fixed struct {
	Value Sample
	Err   error
}

// Sample returns the fixed reading.
func (f Fixed) Sample() (Sample, error) {
	return f.Value, f.Err
}

func roundLoad(value float64) float64 {
	return math.Round(value*100) / 100
}

func clampRatio(value float64) float64 {
	if value <= 0 {
		return 0
	}
	if value >= 1 {
		return 1
	}
	return math.Round(value*1000) / 1000
}
