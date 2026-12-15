package limits

import (
	"context"
	"testing"
)

func TestPool(t *testing.T) {
	t.Setenv("PI_TEST_LIMIT", "1")
	p := make(Pool, Setting("PI_TEST_LIMIT", 8, 16))
	if err := p.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.Acquire(ctx); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	p.Release()
	if err := p.Acquire(ctx); err != context.Canceled || len(p) != 0 {
		t.Fatal("cancelled work claimed a slot")
	}
	t.Setenv("PI_TEST_LIMIT", "0")
	if Setting("PI_TEST_LIMIT", 8, 16) != 8 {
		t.Fatal("expected out-of-range setting to fall back")
	}
}
