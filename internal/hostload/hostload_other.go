//go:build !linux && !darwin

package hostload

// System returns a sampler that always reports ErrUnsupported.
func System() Sampler {
	return Fixed{Err: ErrUnsupported}
}
