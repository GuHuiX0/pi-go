// Package limits provides process-wide, cancellation-aware concurrency pools.
package limits

import (
	"context"
	"log"
	"os"
	"strconv"
)

// Setting reads a positive integer env var at startup, falling back to fallback on invalid or out-of-range values.
func Setting(name string, fallback, maximum int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maximum {
		log.Printf("%s must be between 1 and %d, using %d", name, maximum, fallback)
		return fallback
	}
	return n
}

// Pool bounds concurrent operations across an entire process.
type Pool chan struct{}

// Acquire claims a slot unless ctx is cancelled first.
func (p Pool) Acquire(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case p <- struct{}{}:
		if err := ctx.Err(); err != nil {
			p.Release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release frees one claimed slot.
func (p Pool) Release() { <-p }
