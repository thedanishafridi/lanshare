package security

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lanshare/internal/protocol"
)

func TestResolveWithinRootTraversalAndNonExistentSubpaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "shared")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir shared/sub: %v", err)
	}

	// Valid existing and non-existent nested paths.
	got, err := ResolveWithinRoot(root, "sub/newdir/leaf.txt")
	if err != nil {
		t.Fatalf("ResolveWithinRoot(non-existent nested) error: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(got), strings.ToLower(filepath.Join("shared", "sub", "newdir", "leaf.txt"))) {
		t.Fatalf("unexpected resolved path: %q", got)
	}

	// Blocked traversal and absolute path attacks.
	badPaths := []string{
		"",
		".",
		"..",
		"../secret.txt",
		`..\secret.txt`,
		"sub/../../secret.txt",
		`sub\..\..\secret.txt`,
		"/etc/passwd",
		`\Windows\System32\cmd.exe`,
		`C:\Windows\win.ini`,
		`\\server\share\file.txt`,
		"bad\x00name.txt",
	}
	for _, p := range badPaths {
		if resolved, err := ResolveWithinRoot(root, p); err == nil {
			t.Errorf("expected ResolveWithinRoot(%q) to fail, got %q", p, resolved)
		}
	}
}

func TestResolveWithinRootSymlinksAndJunctions(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "shared")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}

	// 1. Always test NTFS directory junction on Windows (works without admin privileges).
	if runtime.GOOS == "windows" {
		junctionPath := filepath.Join(root, "escape_junction")
		cmd := exec.Command("cmd", "/c", "mklink", "/J", junctionPath, outside)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("failed to create NTFS junction: %v (%s)", err, string(out))
		}
		t.Cleanup(func() { _ = os.Remove(junctionPath) })

		if got, err := ResolveWithinRoot(root, "escape_junction/secret.txt"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for existing file via junction, got path=%q err=%v", got, err)
		}
		if got, err := ResolveWithinRoot(root, "escape_junction/nonexistent_dir/new.txt"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for non-existent leaf via junction, got path=%q err=%v", got, err)
		}

		// A junction pointing strictly INSIDE root is allowed.
		insideDir := filepath.Join(root, "real_inside")
		if err := os.MkdirAll(insideDir, 0o755); err != nil {
			t.Fatalf("mkdir insideDir: %v", err)
		}
		insideJunction := filepath.Join(root, "safe_junction")
		cmdIn := exec.Command("cmd", "/c", "mklink", "/J", insideJunction, insideDir)
		if out, err := cmdIn.CombinedOutput(); err != nil {
			t.Fatalf("failed to create inside NTFS junction: %v (%s)", err, string(out))
		}
		t.Cleanup(func() { _ = os.Remove(insideJunction) })

		if _, err := ResolveWithinRoot(root, "safe_junction/ok.txt"); err != nil {
			t.Fatalf("expected in-root junction to resolve safely, got err=%v", err)
		}
	}

	// 2. Also test OS file/dir symlinks when permitted by the host OS.
	t.Run("os_symlink", func(t *testing.T) {
		linkDir := filepath.Join(root, "escape_symlink")
		if err := os.Symlink(outside, linkDir); err != nil {
			t.Skipf("os.Symlink unavailable without Windows Developer Mode / elevation: %v", err)
		}
		if got, err := ResolveWithinRoot(root, "escape_symlink/secret.txt"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for symlink escape, got path=%q err=%v", got, err)
		}
		if got, err := ResolveWithinRoot(root, "escape_symlink/new_leaf.txt"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for non-existent leaf under symlink escape, got path=%q err=%v", got, err)
		}
	})
}

func TestRelativePathOnlyDirectoryListings(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(shared, "docs", "nested"), 0o755); err != nil {
		t.Fatalf("mkdir shared: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, "readme.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shared, "docs", "nested", "spec.pdf"), []byte("pdfdata"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "private.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	// Add escaping NTFS junction to prove ListSharedFiles does not leak outside files.
	if runtime.GOOS == "windows" {
		junc := filepath.Join(shared, "leak")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, outside).CombinedOutput(); err == nil {
			t.Cleanup(func() { _ = os.Remove(junc) })
		} else {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
	}

	entries, err := ListSharedFiles(shared)
	if err != nil {
		t.Fatalf("ListSharedFiles() error: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 safe shared files, got %d: %+v", len(entries), entries)
	}
	wantRels := []string{"docs/nested/spec.pdf", "readme.txt"}
	for i, e := range entries {
		if e.RelPath != wantRels[i] {
			t.Fatalf("entry[%d].RelPath = %q, want %q", i, e.RelPath, wantRels[i])
		}
		if filepath.IsAbs(e.RelPath) || strings.Contains(e.RelPath, `\`) || strings.Contains(e.RelPath, ":") {
			t.Fatalf("listing leaked non-relative or backslash path: %q", e.RelPath)
		}
	}

	// SanitizeListing normalizes Windows backslashes to forward slashes and rejects absolute paths.
	sanitized, err := SanitizeListing([]protocol.FileMeta{
		{Name: "spec.pdf", RelPath: `docs\nested\spec.pdf`, Size: 7},
	})
	if err != nil {
		t.Fatalf("SanitizeListing(valid) error: %v", err)
	}
	if sanitized[0].RelPath != "docs/nested/spec.pdf" {
		t.Fatalf("normalized RelPath = %q, want %q", sanitized[0].RelPath, "docs/nested/spec.pdf")
	}

	badListings := []string{
		`C:\Users\Alice\secret.txt`,
		`C:/Users/Alice/secret.txt`,
		`/etc/passwd`,
		`\\server\share\a.txt`,
		`../escape.txt`,
		`docs/CON.txt`,
	}
	for _, rel := range badListings {
		if _, err := SanitizeListing([]protocol.FileMeta{{Name: "x", RelPath: rel, Size: 1}}); err == nil {
			t.Errorf("expected SanitizeListing to reject %q", rel)
		}
	}
}

func TestWindowsReservedNamesAndFilenameSanitization(t *testing.T) {
	reserved := []string{
		"CON", "con", "Con.txt", "PRN", "prn.log", "AUX", "aux.tar.gz", "NUL", "nul.bin",
		"COM1", "com5.dat", "COM9", "LPT1", "lpt4.pdf", "LPT9.txt",
		"CON .txt",
	}
	for _, name := range reserved {
		if !IsReservedWindowsName(name) {
			t.Errorf("IsReservedWindowsName(%q) = false, want true", name)
		}
		if err := ValidateFilename(name); !errors.Is(err, ErrReservedName) {
			t.Errorf("ValidateFilename(%q) err = %v, want ErrReservedName", name, err)
		}
		safe, err := SanitizeFilename(name)
		if err != nil {
			t.Errorf("SanitizeFilename(%q) unexpected error: %v", name, err)
		}
		if err := ValidateFilename(safe); err != nil {
			t.Errorf("sanitized reserved name %q -> %q failed ValidateFilename: %v", name, safe, err)
		}
	}

	invalidChars := []string{
		"bad<name>.txt",
		"bad:name.txt",
		`bad"quote.txt`,
		"bad/slash.txt",
		`bad\back.txt`,
		"bad|pipe.txt",
		"bad?q.txt",
		"bad*star.txt",
		"ctrl\x01char.txt",
		"ctrl\x7fchar.txt",
		"trailing_space ",
		"trailing_dot.",
		".",
		"..",
	}
	for _, name := range invalidChars {
		if err := ValidateFilename(name); err == nil {
			t.Errorf("ValidateFilename(%q) expected error, got nil", name)
		}
	}

	// SanitizeFilename cleans illegal chars, control chars, and trailing dots/spaces.
	got, err := SanitizeFilename("my<bad>:file\x07?.txt. ")
	if err != nil {
		t.Fatalf("SanitizeFilename() error: %v", err)
	}
	if got != "my_bad__file__.txt" {
		t.Fatalf("SanitizeFilename() = %q, want %q", got, "my_bad__file__.txt")
	}
	if err := ValidateFilename(got); err != nil {
		t.Fatalf("sanitized name %q failed validation: %v", got, err)
	}

	if _, err := SanitizeFilename("   ...   "); err == nil {
		t.Fatal("expected error when filename reduces to empty after stripping dots/spaces")
	}
}

func TestFileSizeLimitAndNTFSCaseInsensitiveConflictPolicies(t *testing.T) {
	// Max file size checks.
	if err := ValidateFileSize(-1, 1024); !errors.Is(err, ErrNegativeFileSize) {
		t.Fatalf("negative size err = %v, want ErrNegativeFileSize", err)
	}
	if err := ValidateFileSize(1024, 1024); err != nil {
		t.Fatalf("exact limit size err = %v, want nil", err)
	}
	if err := ValidateFileSize(1025, 1024); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversized err = %v, want ErrFileTooLarge", err)
	}

	// NTFS case-insensitive collisions in t.TempDir().
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.pdf"), []byte("v0"), 0o644); err != nil {
		t.Fatalf("write report.pdf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "REPORT (1).PDF"), []byte("v1"), 0o644); err != nil {
		t.Fatalf("write REPORT (1).PDF: %v", err)
	}

	// 1. ConflictReject rejects case-insensitive collision ("Report.PDF" vs "report.pdf").
	if _, err := ResolveConflictPath(dir, "Report.PDF", ConflictReject); !errors.Is(err, ErrFileConflict) {
		t.Fatalf("ConflictReject err = %v, want ErrFileConflict", err)
	}

	// 2. ConflictOverwrite resolves to the existing colliding filename.
	overwritePath, err := ResolveConflictPath(dir, "Report.PDF", ConflictOverwrite)
	if err != nil {
		t.Fatalf("ConflictOverwrite error: %v", err)
	}
	if filepath.Base(overwritePath) != "report.pdf" {
		t.Fatalf("ConflictOverwrite base = %q, want %q", filepath.Base(overwritePath), "report.pdf")
	}

	// 3. ConflictRename skips both "report.pdf" and "REPORT (1).PDF" case-insensitively -> "Report (2).PDF".
	renamePath, err := ResolveConflictPath(dir, "Report.PDF", ConflictRename)
	if err != nil {
		t.Fatalf("ConflictRename error: %v", err)
	}
	if filepath.Base(renamePath) != "Report (2).PDF" {
		t.Fatalf("ConflictRename base = %q, want %q", filepath.Base(renamePath), "Report (2).PDF")
	}

	// 4. Non-colliding filename passes unchanged.
	freshPath, err := ResolveConflictPath(dir, "fresh.txt", ConflictReject)
	if err != nil {
		t.Fatalf("non-colliding file error: %v", err)
	}
	if filepath.Base(freshPath) != "fresh.txt" {
		t.Fatalf("freshPath base = %q, want %q", filepath.Base(freshPath), "fresh.txt")
	}
}

func TestLocalHTTPValidationAndMiddleware(t *testing.T) {
	const uiPort = 8080

	newReq := func(method, target, host, origin, clientHdr string) *http.Request {
		req := httptest.NewRequest(method, target, nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if clientHdr != "" {
			req.Header.Set(ClientHeaderName, clientHdr)
		}
		return req
	}

	// Allowed cases.
	allowed := []struct {
		name string
		req  *http.Request
	}{
		{"get_events_without_client_header", newReq(http.MethodGet, "http://127.0.0.1:8080/api/events", "127.0.0.1:8080", "", "")},
		{"get_state_localhost_with_origin", newReq(http.MethodGet, "http://localhost:8080/api/state", "localhost:8080", "http://localhost:8080", "")},
		{"get_ipv6_loopback", newReq(http.MethodGet, "http://[::1]:8080/api/peers", "[::1]:8080", "http://[::1]:8080", "")},
		{"post_with_client_header_and_loopback_origin", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://127.0.0.1:8080", "1")},
		{"post_with_client_header_no_origin", newReq(http.MethodPost, "http://127.0.0.1:8080/api/transfers/pull", "127.0.0.1:8080", "", "1")},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if err := ValidateLocalRequest(tc.req, uiPort); err != nil {
				t.Fatalf("expected request to be allowed, got error: %v", err)
			}
		})
	}

	// Rejected cases.
	rejected := []struct {
		name    string
		req     *http.Request
		wantErr error
	}{
		{"non_loopback_lan_host", newReq(http.MethodGet, "http://192.168.1.5:8080/api/state", "192.168.1.5:8080", "", ""), ErrNonLoopbackHost},
		{"external_domain_host", newReq(http.MethodGet, "http://evil.example:8080/api/state", "evil.example:8080", "", ""), ErrNonLoopbackHost},
		{"wrong_loopback_port", newReq(http.MethodGet, "http://127.0.0.1:9999/api/state", "127.0.0.1:9999", "", ""), ErrNonLoopbackHost},
		{"cross_origin_site", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://evil.example", "1"), ErrInvalidOrigin},
		{"origin_wrong_port", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://127.0.0.1:3000", "1"), ErrInvalidOrigin},
		{"origin_null", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "null", "1"), ErrInvalidOrigin},
		{"post_missing_client_header", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://127.0.0.1:8080", ""), ErrMissingClientHeader},
		{"post_wrong_client_header", newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://127.0.0.1:8080", "0"), ErrMissingClientHeader},
	}
	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := ValidateLocalRequest(tc.req, uiPort); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateLocalRequest() err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	// Middleware end-to-end status code check.
	handler := LocalHTTPMiddleware(uiPort, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, newReq(http.MethodPost, "http://127.0.0.1:8080/api/peers", "127.0.0.1:8080", "http://127.0.0.1:8080", ""))
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("middleware rejected POST status = %d, want 403", recBad.Code)
	}

	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, newReq(http.MethodGet, "http://127.0.0.1:8080/api/events", "127.0.0.1:8080", "", ""))
	if recOK.Code != http.StatusOK {
		t.Fatalf("middleware GET /api/events status = %d, want 200", recOK.Code)
	}
}
