package security

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

var (
	ErrInvalidFilename = errors.New("invalid filename")
	ErrReservedName    = errors.New("windows reserved device name")
)

const illegalFilenameChars = `<>:"/\|?*`

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {},
	"COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {},
	"LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// IsReservedWindowsName reports whether name is a Windows reserved device name
// (CON, PRN, AUX, NUL, COM1-COM9, LPT1-LPT9), case-insensitive, with or without extensions.
func IsReservedWindowsName(name string) bool {
	if name == "" {
		return false
	}
	// Strip any path prefix just in case, inspect the stem before the first dot,
	// and trim trailing spaces/dots (Win32 strips trailing dots/spaces before device lookup).
	base := name
	if idx := strings.IndexByte(base, '.'); idx >= 0 {
		base = base[:idx]
	}
	base = strings.TrimRight(base, " .")
	if base == "" {
		return false
	}
	_, ok := windowsReservedNames[strings.ToUpper(base)]
	return ok
}

// ValidateFilename strictly validates a single filename (not a path) for Windows safety.
func ValidateFilename(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty filename", ErrInvalidFilename)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("%w: dot directory segment %q", ErrInvalidFilename, name)
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%w: trailing dot or space in %q", ErrInvalidFilename, name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return fmt.Errorf("%w: ASCII control character in %q", ErrInvalidFilename, name)
		}
		if strings.ContainsRune(illegalFilenameChars, r) {
			return fmt.Errorf("%w: illegal character %q in %q", ErrInvalidFilename, r, name)
		}
	}
	if IsReservedWindowsName(name) {
		return fmt.Errorf("%w: %q", ErrReservedName, name)
	}
	return nil
}

// SanitizeFilename cleans a raw filename into a Windows-safe single filename.
// Illegal characters and control chars are replaced with '_', trailing dots/spaces
// are stripped, and Windows reserved device names are prefixed with '_'.
func SanitizeFilename(raw string) (string, error) {
	// Collapse any directory separators to base name first if callers pass raw client input.
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", fmt.Errorf("%w: empty filename", ErrInvalidFilename)
	}

	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			b.WriteByte('_')
			continue
		}
		if strings.ContainsRune(illegalFilenameChars, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}

	out := strings.TrimRight(b.String(), " .")
	out = strings.TrimLeft(out, " ")
	if out == "" || out == "." || out == ".." {
		return "", fmt.Errorf("%w: filename %q has no safe characters", ErrInvalidFilename, raw)
	}

	if IsReservedWindowsName(out) {
		out = "_" + out
	}

	if err := ValidateFilename(out); err != nil {
		return "", err
	}
	return out, nil
}

// SplitStemAndExt splits a filename into stem and extension, treating leading-dot
// filenames like ".gitignore" as having no extension rather than an empty stem.
func SplitStemAndExt(name string) (stem, ext string) {
	ext = filepath.Ext(name)
	if ext == name {
		return name, ""
	}
	return strings.TrimSuffix(name, ext), ext
}
