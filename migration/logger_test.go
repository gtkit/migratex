package migration

import "testing"

func TestFormatKV(t *testing.T) {
	tests := []struct {
		name string
		kv   []any
		want string
	}{
		{"empty", nil, ""},
		{"single pair", []any{"file", "a.go"}, "file=a.go"},
		{"two pairs", []any{"file", "a.go", "batch", 2}, "file=a.go batch=2"},
		{"odd trailing value", []any{"file", "a.go", "orphan"}, "file=a.go orphan"},
		{"only one value", []any{"orphan"}, "orphan"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatKV(tt.kv); got != tt.want {
				t.Fatalf("formatKV(%v) = %q, want %q", tt.kv, got, tt.want)
			}
		})
	}
}

func TestDefaultLoggerAccessorReturnsUsableLogger(t *testing.T) {
	l := DefaultLogger()
	if l == nil {
		t.Fatal("DefaultLogger must not return nil")
	}
	l.Info("accessor smoke", "k", "v")
}

func TestDefaultLoggerWritesWithoutPanic(t *testing.T) {
	l := &defaultLogger{}
	l.Info("info message")
	l.Info("info message", "key", "value")
	l.Warn("warn message")
	l.Warn("warn message", "key", "value")
	l.Error("error message")
	l.Error("error message", "key", "value")
}

func TestNopLoggerDiscardsEverything(t *testing.T) {
	l := &NopLogger{}
	l.Info("ignored", "k", "v")
	l.Warn("ignored")
	l.Error("ignored")
}
