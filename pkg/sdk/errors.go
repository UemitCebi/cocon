package sdk

import (
	"errors"
	"net"
)

type classified struct {
	err       error
	retryable bool
}

func (c *classified) Error() string { return c.err.Error() }
func (c *classified) Unwrap() error { return c.err }

// Retryable marks err as transient: the engine retries it per the node's retry policy.
func Retryable(err error) error {
	if err == nil {
		return nil
	}
	return &classified{err: err, retryable: true}
}

// Permanent marks err as final: no retries.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &classified{err: err, retryable: false}
}

// IsRetryable reports whether err should be retried. Explicit classification
// wins; otherwise network timeouts are retryable and everything else is not.
func IsRetryable(err error) bool {
	var c *classified
	if errors.As(err, &c) {
		return c.retryable
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
