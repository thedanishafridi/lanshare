package security

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"lanshare/internal/protocol"
)

// NormalizeListingRelPath converts a filesystem path under sharedRoot into a
// strictly relative, forward-slash path suitable for LIST_RESP and /api/peers/{id}/files.
// It resolves symlinks and rejects any path outside sharedRoot.
func NormalizeListingRelPath(sharedRoot, fullPath string) (string, error) {
	resolvedRoot, err := evalPathWithExistingAncestor(sharedRoot)
	if err != nil {
		return "", fmt.Errorf("resolve shared root %q: %w", sharedRoot, err)
	}
	resolvedTarget, err := evalPathWithExistingAncestor(fullPath)
	if err != nil {
		return "", fmt.Errorf("resolve entry %q: %w", fullPath, err)
	}
	if !isStrictlyWithinRoot(resolvedRoot, resolvedTarget) {
		return "", fmt.Errorf("%w: %q is outside shared root", ErrPathEscape, fullPath)
	}

	// Normalize volume letter case before calling filepath.Rel on Windows.
	rootVol := filepath.VolumeName(resolvedRoot)
	targetVol := filepath.VolumeName(resolvedTarget)
	if rootVol != "" && strings.EqualFold(rootVol, targetVol) {
		resolvedTarget = rootVol + resolvedTarget[len(targetVol):]
	}

	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return "", err
	}
	return ValidateListingRelPath(filepath.ToSlash(rel))
}

// ValidateListingRelPath ensures rel is a clean, forward-slash relative path
// with no absolute prefix, drive letter, UNC prefix, traversal segment, or
// invalid/reserved Windows filename component.
func ValidateListingRelPath(rel string) (string, error) {
	if err := validateRelativeInput(rel); err != nil {
		return "", err
	}
	// Reject Windows drive letters even when supplied with forward slashes (e.g. "C:/foo").
	if len(rel) >= 2 && rel[1] == ':' && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) {
		return "", fmt.Errorf("%w: drive-prefixed path %q not allowed in listing", ErrPathEscape, rel)
	}
	normalized := path.Clean(strings.ReplaceAll(rel, `\`, "/"))
	if normalized == "." || normalized == "" || strings.HasPrefix(normalized, "/") || normalized == ".." || strings.HasPrefix(normalized, "../") {
		return "", fmt.Errorf("%w: invalid normalized listing path %q", ErrInvalidPath, rel)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if err := ValidateFilename(seg); err != nil {
			return "", err
		}
	}
	return normalized, nil
}

// SanitizeListing validates and normalizes a slice of FileMeta for LIST_RESP or
// GET /api/peers/{id}/files, guaranteeing relative forward-slash paths only.
func SanitizeListing(entries []protocol.FileMeta) ([]protocol.FileMeta, error) {
	out := make([]protocol.FileMeta, 0, len(entries))
	for _, e := range entries {
		rel, err := ValidateListingRelPath(e.RelPath)
		if err != nil {
			return nil, fmt.Errorf("invalid listing entry %q: %w", e.RelPath, err)
		}
		if e.Size < 0 {
			return nil, fmt.Errorf("%w: entry %q has size %d", ErrNegativeFileSize, rel, e.Size)
		}
		baseName := path.Base(rel)
		if e.Name != "" {
			if err := ValidateFilename(e.Name); err != nil {
				return nil, fmt.Errorf("invalid listing entry name %q: %w", e.Name, err)
			}
			baseName = e.Name
		}
		out = append(out, protocol.FileMeta{
			Name:        baseName,
			RelPath:     rel,
			Size:        e.Size,
			ModTimeUnix: e.ModTimeUnix,
			SHA256:      e.SHA256,
		})
	}
	return out, nil
}

// ListSharedFiles enumerates regular files inside sharedRoot, skipping any
// symlink or junction pointing outside sharedRoot, and returns FileMeta entries
// with normalized forward-slash relative paths only.
func ListSharedFiles(sharedRoot string) ([]protocol.FileMeta, error) {
	resolvedRoot, err := evalPathWithExistingAncestor(sharedRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve shared root %q: %w", sharedRoot, err)
	}
	info, err := os.Stat(resolvedRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: shared root %q is not a directory", ErrInvalidPath, sharedRoot)
	}

	var results []protocol.FileMeta
	err = filepath.WalkDir(resolvedRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if curr == resolvedRoot {
			return nil
		}

		// Handle symlinks AND Windows NTFS junctions (which Go 1.23+ may mark
		// ModeIrregular rather than ModeSymlink) so escapes are never traversed or exposed.
		if _, rlErr := os.Readlink(curr); rlErr == nil || d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			resolved, err := evalPathWithExistingAncestor(curr)
			if err != nil || !isStrictlyWithinRoot(resolvedRoot, resolved) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			targetInfo, err := os.Stat(resolved)
			if err != nil || targetInfo.IsDir() {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := NormalizeListingRelPath(resolvedRoot, curr)
			if err != nil {
				return nil
			}
			results = append(results, protocol.FileMeta{
				Name:        path.Base(rel),
				RelPath:     rel,
				Size:        targetInfo.Size(),
				ModTimeUnix: targetInfo.ModTime().Unix(),
			})
			return nil
		}

		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := NormalizeListingRelPath(resolvedRoot, curr)
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		results = append(results, protocol.FileMeta{
			Name:        path.Base(rel),
			RelPath:     rel,
			Size:        fi.Size(),
			ModTimeUnix: fi.ModTime().Unix(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].RelPath < results[j].RelPath
	})
	return results, nil
}
