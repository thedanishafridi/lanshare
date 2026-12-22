package transfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"lanshare/internal/security"
	"lanshare/internal/storage"
)

const (
	DefaultMaxRetryAttempts = 4
	DefaultRetryBaseDelay   = 250 * time.Millisecond
	DefaultRetryMaxDelay    = 5 * time.Second
	DefaultRetryJitter      = 0.25
	DefaultMaxHashRestarts  = 1
)

// RetryPolicy controls parent-owned retry limits, exponential backoff with jitter,
// and the one-time full restart on SHA-256 verification failure.
type RetryPolicy struct {
	MaxAttempts     int
	BaseDelay       time.Duration
	MaxDelay        time.Duration
	JitterFraction  float64
	MaxHashRestarts int
}

// Normalized returns a RetryPolicy with safe defaults filled in for unset fields.
func (p RetryPolicy) Normalized() RetryPolicy {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = DefaultMaxRetryAttempts
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = DefaultRetryBaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultRetryMaxDelay
	}
	if p.MaxDelay < p.BaseDelay {
		p.MaxDelay = p.BaseDelay
	}
	if p.JitterFraction < 0 {
		p.JitterFraction = 0
	}
	if p.JitterFraction == 0 {
		p.JitterFraction = DefaultRetryJitter
	}
	if p.JitterFraction > 0.5 {
		p.JitterFraction = 0.5
	}
	if p.MaxHashRestarts <= 0 {
		p.MaxHashRestarts = DefaultMaxHashRestarts
	}
	return p
}

// BackoffDuration computes exponential backoff for retryNumber (1-based: 1, 2, 3...)
// capped at MaxDelay with symmetric random jitter in [1-JitterFraction, 1+JitterFraction].
func (p RetryPolicy) BackoffDuration(retryNumber int) time.Duration {
	norm := p.Normalized()
	if retryNumber < 1 {
		retryNumber = 1
	}

	delay := norm.BaseDelay
	for i := 1; i < retryNumber; i++ {
		if delay >= norm.MaxDelay/2 {
			delay = norm.MaxDelay
			break
		}
		delay *= 2
	}
	if delay > norm.MaxDelay {
		delay = norm.MaxDelay
	}

	if norm.JitterFraction <= 0 {
		return delay
	}
	// Uniform random factor in [-1.0, +1.0] via crypto/rand.
	unit := randomUnitFloat()
	signed := (unit * 2.0) - 1.0
	factor := 1.0 + signed*norm.JitterFraction
	jittered := time.Duration(float64(delay) * factor)
	if jittered < time.Millisecond {
		jittered = time.Millisecond
	}
	return jittered
}

func randomUnitFloat() float64 {
	var b [8]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return 0.5
	}
	v := binary.BigEndian.Uint64(b[:]) >> 11 // 53 bits of precision
	return float64(v) / float64(uint64(1)<<53)
}

// SeedSHA256Prefix reads [0:offset) from filePath through a fresh SHA-256 hasher
// so resumed transfers produce the exact full-file SHA-256 digest.
func SeedSHA256Prefix(filePath string, offset int64) (hash.Hash, error) {
	if offset < 0 {
		return nil, fmt.Errorf("%w: negative offset %d", storage.ErrInvalidOffset, offset)
	}
	h := sha256.New()
	if offset == 0 {
		return h, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open %q for prefix hash: %w", filePath, err)
	}
	defer f.Close()
	if _, err := io.CopyN(h, f, offset); err != nil {
		return nil, fmt.Errorf("seed sha256 prefix [0:%d] from %q: %w", offset, filePath, err)
	}
	return h, nil
}

type resumeCheckResult struct {
	offset          int64
	matched         bool
	sameTransferBad bool
	mismatch        bool
	partPath        string
	metaPath        string
	err             error
}

// inspectResumePart checks downloadsDir for an existing .part + .meta.json matching
// (transferID, size, modTimeUnix) under the dedicated .lock file.
// partOwner is the fingerprint of the device a stopped download came from. Records written
// before devices had keys give "", which matches no device.
func partOwner(metaPath string) string {
	meta, err := loadPartMeta(metaPath)
	if err != nil {
		return ""
	}
	return meta.Peer
}

func inspectResumePart(
	ctx context.Context,
	downloadsDir, fileRelPath, transferID string,
	size, modTimeUnix int64,
) resumeCheckResult {
	safeName, err := security.SanitizeFilename(path.Base(strings.ReplaceAll(fileRelPath, `\`, "/")))
	if err != nil {
		return resumeCheckResult{err: err}
	}
	targetBase, err := security.ResolveSafeFilePath(downloadsDir, safeName)
	if err != nil {
		return resumeCheckResult{err: err}
	}
	partPath := targetBase + ".part"
	metaPath := targetBase + ".meta.json"

	store := storage.NewPartStore(downloadsDir)
	offset, err := store.InspectResume(ctx, safeName, transferID, size, modTimeUnix)
	if err == nil {
		return resumeCheckResult{
			offset:   offset,
			matched:  offset > 0,
			partPath: partPath,
			metaPath: metaPath,
		}
	}
	if errors.Is(err, storage.ErrResumeMetaMismatch) {
		sameTID := false
		if meta, mErr := loadPartMeta(metaPath); mErr == nil && meta.TransferID == transferID {
			sameTID = true
		}
		return resumeCheckResult{
			mismatch:        true,
			sameTransferBad: sameTID,
			partPath:        partPath,
			metaPath:        metaPath,
			err:             err,
		}
	}
	return resumeCheckResult{
		partPath: partPath,
		metaPath: metaPath,
		err:      err,
	}
}

func isHashMismatchError(errStr string) bool {
	lower := strings.ToLower(errStr)
	return strings.Contains(lower, "hash_mismatch") ||
		strings.Contains(lower, "sha256 checksum mismatch") ||
		strings.Contains(lower, "checksum mismatch")
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
