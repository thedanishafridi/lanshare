package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRetryPolicyExponentialBackoffWithJitter(t *testing.T) {
	policy := RetryPolicy{
		MaxAttempts:     5,
		BaseDelay:       100 * time.Millisecond,
		MaxDelay:        350 * time.Millisecond,
		JitterFraction:  0.25,
		MaxHashRestarts: 1,
	}

	checkRange := func(retry int, base time.Duration) {
		minWant := time.Duration(float64(base) * 0.75)
		maxWant := time.Duration(float64(base) * 1.25)
		for i := 0; i < 30; i++ {
			got := policy.BackoffDuration(retry)
			if got < minWant || got > maxWant {
				t.Fatalf("BackoffDuration(retry=%d) = %v, want within [%v, %v]", retry, got, minWant, maxWant)
			}
		}
	}

	checkRange(1, 100*time.Millisecond)
	checkRange(2, 200*time.Millisecond)
	checkRange(3, 350*time.Millisecond) // capped at MaxDelay
	checkRange(4, 350*time.Millisecond) // stays capped
}

func TestSeedSHA256PrefixMatchesFullFileHash(t *testing.T) {
	payload := bytes.Repeat([]byte("prefix-sha256-seed-test-0123456789"), 2000)
	fullSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(fullSum[:])

	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}

	const split = 25000
	h, err := SeedSHA256Prefix(path, split)
	if err != nil {
		t.Fatalf("SeedSHA256Prefix: %v", err)
	}
	h.Write(payload[split:])
	gotHex := hex.EncodeToString(h.Sum(nil))
	if gotHex != wantHex {
		t.Fatalf("seeded SHA-256 = %q, want %q", gotHex, wantHex)
	}
}
