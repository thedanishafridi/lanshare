package model

import (
	"errors"
	"testing"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("csprng unavailable")
}

func TestNewUUIDv4FormatAndUniqueness(t *testing.T) {
	const count = 1000
	seen := make(map[string]struct{}, count)

	for i := 0; i < count; i++ {
		id, err := NewUUID()
		if err != nil {
			t.Fatalf("NewUUID() unexpected error: %v", err)
		}
		if !IsValidUUIDv4(id) {
			t.Fatalf("generated UUID %q is not a valid RFC 4122 v4 UUID", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate UUID generated: %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestMustNewUUID(t *testing.T) {
	id := MustNewUUID()
	if !IsValidUUIDv4(id) {
		t.Fatalf("MustNewUUID() returned invalid UUID: %q", id)
	}
}

func TestNewUUIDReaderError(t *testing.T) {
	if _, err := newUUIDFromReader(errReader{}); err == nil {
		t.Fatal("expected error when random reader fails, got nil")
	}
}

func TestIsValidUUIDv4(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"valid_variant_8", "550e8400-e29b-41d4-8716-446655440000", true},
		{"valid_variant_9", "550e8400-e29b-41d4-9716-446655440000", true},
		{"valid_variant_a", "550e8400-e29b-41d4-a716-446655440000", true},
		{"valid_variant_b", "550e8400-e29b-41d4-b716-446655440000", true},
		{"wrong_version_1", "550e8400-e29b-11d4-a716-446655440000", false},
		{"wrong_variant_c", "550e8400-e29b-41d4-c716-446655440000", false},
		{"wrong_variant_7", "550e8400-e29b-41d4-7716-446655440000", false},
		{"uppercase_rejected", "550E8400-E29B-41D4-A716-446655440000", false},
		{"wrong_length", "550e8400-e29b-41d4-a716", false},
		{"bad_hyphens", "550e8400_e29b-41d4-a716-446655440000", false},
		{"non_hex", "550e8400-e29b-41d4-a716-44665544000z", false},
		{"empty", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValidUUIDv4(tc.in); got != tc.want {
				t.Fatalf("IsValidUUIDv4(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
