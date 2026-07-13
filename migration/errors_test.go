package migration

import (
	"errors"
	"fmt"
	"testing"
)

func TestSentinelErrorsAreDistinct(t *testing.T) {
	sentinels := []error{ErrInvalidArgument, ErrUnsupportedDatabase, ErrLintFailed}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if i != j && errors.Is(a, b) {
				t.Fatalf("sentinel %v must not match %v", a, b)
			}
		}
	}
}

func TestSentinelErrorsSupportWrapping(t *testing.T) {
	wrapped := fmt.Errorf("dialect %q: %w", "sqlite", ErrUnsupportedDatabase)
	if !errors.Is(wrapped, ErrUnsupportedDatabase) {
		t.Fatalf("wrapped error should match ErrUnsupportedDatabase, got %v", wrapped)
	}
}
