//go:build !windows && !darwin && !linux

package keystore

// NewOSSealer returns a fail-closed unavailable sealer on unsupported operating systems.
func NewOSSealer(cfg Config) Sealer {
	return unavailableSealer{err: cfg.unavailableErr()}
}

type unavailableSealer struct {
	err error
}

func (unavailableSealer) Available() bool                 { return false }
func (u unavailableSealer) Seal([]byte) ([]byte, error)   { return nil, u.err }
func (u unavailableSealer) Unseal([]byte) ([]byte, error) { return nil, u.err }
