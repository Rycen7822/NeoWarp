//go:build !windows && !darwin && !linux

package channels

// DefaultSealer fails closed on platforms without OS keystore support.
func DefaultSealer() Sealer {
	return unavailableSealer{}
}

type unavailableSealer struct{}

func (unavailableSealer) Available() bool               { return false }
func (unavailableSealer) Seal([]byte) ([]byte, error)   { return nil, ErrKeystoreUnavailable }
func (unavailableSealer) Unseal([]byte) ([]byte, error) { return nil, ErrKeystoreUnavailable }
