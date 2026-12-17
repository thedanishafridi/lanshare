package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultMaxFileSize caps individual file transfers at 10 GiB by default.
const DefaultMaxFileSize int64 = 10 << 30

var (
	ErrNegativeFileSize = errors.New("file size cannot be negative")
	ErrFileTooLarge     = errors.New("file size exceeds maximum allowed limit")
	ErrFileConflict     = errors.New("destination file already exists (case-insensitive conflict)")
	ErrInvalidPolicy    = errors.New("invalid conflict policy")
)

// ConflictPolicy defines how NTFS case-insensitive filename collisions are handled.
type ConflictPolicy string

const (
	ConflictRename    ConflictPolicy = "rename"
	ConflictOverwrite ConflictPolicy = "overwrite"
	ConflictReject    ConflictPolicy = "reject"
)

// Valid reports whether p is a supported ConflictPolicy.
func (p ConflictPolicy) Valid() bool {
	switch p {
	case ConflictRename, ConflictOverwrite, ConflictReject:
		return true
	default:
		return false
	}
}

// ValidateFileSize ensures 0 <= size <= maxSize (defaulting maxSize to DefaultMaxFileSize if <= 0).
func ValidateFileSize(size, maxSize int64) error {
	if size < 0 {
		return fmt.Errorf("%w: %d", ErrNegativeFileSize, size)
	}
	if maxSize <= 0 {
		maxSize = DefaultMaxFileSize
	}
	if size > maxSize {
		return fmt.Errorf("%w: %d bytes > limit %d bytes", ErrFileTooLarge, size, maxSize)
	}
	return nil
}

// ResolveConflictPath resolves a safe destination path inside dir for filename,
// enforcing NTFS case-insensitive collision handling according to policy.
func ResolveConflictPath(dir, filename string, policy ConflictPolicy) (string, error) {
	if !policy.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidPolicy, policy)
	}
	safeName, err := SanitizeFilename(filename)
	if err != nil {
		return "", err
	}
	target, err := ResolveSafeFilePath(dir, safeName)
	if err != nil {
		return "", err
	}

	resolvedDir := filepath.Dir(target)
	existing, err := readDirNames(resolvedDir)
	if err != nil {
		return "", err
	}

	matchedName, collided := findCaseInsensitiveMatch(existing, safeName)
	if !collided {
		return target, nil
	}

	switch policy {
	case ConflictReject:
		return "", fmt.Errorf("%w: %q conflicts with existing %q", ErrFileConflict, safeName, matchedName)
	case ConflictOverwrite:
		return ResolveWithinRoot(resolvedDir, matchedName)
	case ConflictRename:
		stem, ext := SplitStemAndExt(safeName)
		for i := 1; i <= 10000; i++ {
			candidate := fmt.Sprintf("%s (%d)%s", stem, i, ext)
			if _, exists := findCaseInsensitiveMatch(existing, candidate); !exists {
				return ResolveSafeFilePath(resolvedDir, candidate)
			}
		}
		return "", fmt.Errorf("%w: exhausted numeric suffixes for %q", ErrFileConflict, safeName)
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidPolicy, policy)
	}
}

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read directory %q: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

func findCaseInsensitiveMatch(existing []string, name string) (string, bool) {
	for _, e := range existing {
		if strings.EqualFold(e, name) {
			return e, true
		}
	}
	return "", false
}
