package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrPathEscape  = errors.New("path escapes allowed root directory")
	ErrInvalidPath = errors.New("invalid relative path")
)

// ResolveWithinRoot resolves relPath beneath root using filepath.EvalSymlinks
// (evaluating the nearest existing ancestor when leaf/subpaths do not exist yet)
// and guarantees the resolved path lies strictly inside the resolved root directory.
func ResolveWithinRoot(root, relPath string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("%w: root directory must not be empty", ErrInvalidPath)
	}
	if strings.ContainsRune(relPath, 0) {
		return "", fmt.Errorf("%w: nul byte in path", ErrInvalidPath)
	}
	if err := validateRelativeInput(relPath); err != nil {
		return "", err
	}

	resolvedRoot, err := evalPathWithExistingAncestor(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}

	cleanedRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanedRel == "." || cleanedRel == "" {
		return "", fmt.Errorf("%w: relative path resolves to root", ErrInvalidPath)
	}
	if filepath.IsAbs(cleanedRel) || filepath.VolumeName(cleanedRel) != "" {
		return "", fmt.Errorf("%w: absolute path %q not allowed", ErrPathEscape, relPath)
	}
	if cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: traversal in %q", ErrPathEscape, relPath)
	}

	candidate := filepath.Join(resolvedRoot, cleanedRel)
	resolvedTarget, err := evalPathWithExistingAncestor(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve target %q: %w", relPath, err)
	}

	if !isStrictlyWithinRoot(resolvedRoot, resolvedTarget) {
		return "", fmt.Errorf("%w: %q resolved outside root", ErrPathEscape, relPath)
	}
	return resolvedTarget, nil
}

// ResolveSafeFilePath resolves relPath within root AND validates every path segment
// against Windows filename rules (illegal chars, control chars, trailing dots/spaces,
// and reserved device names).
func ResolveSafeFilePath(root, relPath string) (string, error) {
	if err := validateRelativeInput(relPath); err != nil {
		return "", err
	}
	normalized := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath)))
	if normalized == "." || normalized == "" {
		return "", fmt.Errorf("%w: empty relative file path", ErrInvalidPath)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if err := ValidateFilename(seg); err != nil {
			return "", err
		}
	}
	return ResolveWithinRoot(root, normalized)
}

func validateRelativeInput(relPath string) error {
	if strings.TrimSpace(relPath) == "" {
		return fmt.Errorf("%w: empty relative path", ErrInvalidPath)
	}
	if filepath.IsAbs(relPath) || filepath.VolumeName(relPath) != "" {
		return fmt.Errorf("%w: absolute path %q not allowed", ErrPathEscape, relPath)
	}
	if strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, `\`) {
		return fmt.Errorf("%w: rooted path %q not allowed", ErrPathEscape, relPath)
	}
	// Check raw segments before Clean collapses "a/../b" or catches ".." explicitly.
	slashPath := strings.ReplaceAll(relPath, `\`, "/")
	for _, seg := range strings.Split(slashPath, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: parent traversal segment in %q", ErrPathEscape, relPath)
		}
	}
	return nil
}

// evalPathWithExistingAncestor resolves symlinks AND Windows NTFS directory junctions
// across all existing path components, runs filepath.EvalSymlinks on the nearest
// existing ancestor, and joins any remaining non-existent segments.
func evalPathWithExistingAncestor(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	expanded, err := expandLinksAndJunctions(absPath)
	if err != nil {
		return "", err
	}

	var tail []string
	cur := expanded
	for {
		_, statErr := os.Lstat(cur)
		if statErr == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", evalErr
			}
			// Re-attach non-existent tail in original order.
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(statErr) {
			return "", statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", statErr
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// expandLinksAndJunctions walks an absolute path component-by-component and
// expands both OS symlinks and Windows NTFS junctions via os.Readlink.
// (On Go 1.23+ on Windows, filepath.EvalSymlinks does not follow NTFS
// IO_REPARSE_TAG_MOUNT_POINT junctions, whereas os.Readlink resolves them.)
func expandLinksAndJunctions(absPath string) (string, error) {
	const maxHops = 64
	cur := filepath.Clean(absPath)

	for hop := 0; hop < maxHops; hop++ {
		vol := filepath.VolumeName(cur)
		rest := strings.TrimPrefix(cur, vol)
		rest = strings.TrimLeft(rest, `/\`)

		rootPrefix := vol + string(filepath.Separator)
		if rest == "" {
			return filepath.Clean(rootPrefix), nil
		}

		parts := strings.Split(filepath.ToSlash(rest), "/")
		prefix := rootPrefix
		restarted := false

		for i, part := range parts {
			if part == "" || part == "." {
				continue
			}
			prefix = filepath.Join(prefix, part)
			target, err := os.Readlink(prefix)
			if err != nil {
				// Not a symlink/junction (or does not exist yet); keep walking.
				if os.IsNotExist(err) {
					return cur, nil
				}
				continue
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(prefix), target)
			}
			remaining := parts[i+1:]
			if len(remaining) > 0 {
				target = filepath.Join(append([]string{target}, remaining...)...)
			}
			cur = filepath.Clean(target)
			restarted = true
			break
		}

		if !restarted {
			return cur, nil
		}
	}

	return "", fmt.Errorf("%w: too many symlink or junction hops", ErrPathEscape)
}

// isStrictlyWithinRoot checks that target is a strict descendant of root
// (using Windows-safe volume and case-insensitive prefix comparison).
func isStrictlyWithinRoot(root, target string) bool {
	rootClean := filepath.Clean(root)
	targetClean := filepath.Clean(target)

	rootVol := filepath.VolumeName(rootClean)
	targetVol := filepath.VolumeName(targetClean)
	if !strings.EqualFold(rootVol, targetVol) {
		return false
	}

	// Normalize volume letter casing so filepath.Rel works consistently on Windows.
	if rootVol != "" {
		targetClean = rootVol + targetClean[len(targetVol):]
	}

	rel, err := filepath.Rel(rootClean, targetClean)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}

	// Double-check case-insensitive path boundary prefix for NTFS safety.
	prefix := rootClean
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if len(targetClean) <= len(prefix) {
		return false
	}
	return strings.EqualFold(targetClean[:len(prefix)], prefix)
}
