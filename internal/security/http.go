package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"lanshare/internal/protocol"
)

const (
	// ClientHeaderName is the anti-CSRF header required on mutating POST requests.
	ClientHeaderName = "X-LANShare-Client"

	// ClientHeaderValue is the expected value of X-LANShare-Client.
	ClientHeaderValue = "1"
)

var (
	ErrNonLoopbackHost     = errors.New("request Host must be loopback")
	ErrInvalidOrigin       = errors.New("request Origin must match loopback UI origin")
	ErrMissingClientHeader = errors.New("mutating POST request requires X-LANShare-Client: 1")
)

// ValidateLocalRequest enforces local UI security rules:
//  1. Host header must be loopback (and match allowedPort when allowedPort > 0).
//  2. Origin header, when present, must use http/https with a loopback host (and matching port).
//  3. Mutating POST requests must include X-LANShare-Client: 1 (not required for GET / EventSource).
func ValidateLocalRequest(r *http.Request, allowedPort int) error {
	if r == nil {
		return errors.New("nil http request")
	}

	// 1. Validate Host header.
	host, port, hasPort, err := splitHostOptionalPort(r.Host)
	if err != nil || !isLoopbackHost(host) {
		return fmt.Errorf("%w: %q", ErrNonLoopbackHost, r.Host)
	}
	if allowedPort > 0 {
		if !hasPort || port != allowedPort {
			return fmt.Errorf("%w: host %q does not match port %d", ErrNonLoopbackHost, r.Host, allowedPort)
		}
	}

	// 2. Validate Origin header when present.
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w: %q", ErrInvalidOrigin, origin)
		}
		oHost, oPort, oHasPort, err := splitHostOptionalPort(u.Host)
		if err != nil || !isLoopbackHost(oHost) {
			return fmt.Errorf("%w: non-loopback origin %q", ErrInvalidOrigin, origin)
		}
		if allowedPort > 0 {
			effectivePort := oPort
			if !oHasPort {
				if u.Scheme == "https" {
					effectivePort = 443
				} else {
					effectivePort = 80
				}
			}
			if effectivePort != allowedPort {
				return fmt.Errorf("%w: origin %q port %d != %d", ErrInvalidOrigin, origin, effectivePort, allowedPort)
			}
		}
	}

	// 3. Require X-LANShare-Client: 1 on mutating POST and DELETE requests (never on GET/EventSource).
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		if strings.TrimSpace(r.Header.Get(ClientHeaderName)) != ClientHeaderValue {
			return ErrMissingClientHeader
		}
	}

	return nil
}

// LocalHTTPMiddleware wraps next with ValidateLocalRequest, rejecting invalid requests with 403 Forbidden.
func LocalHTTPMiddleware(allowedPort int, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ValidateLocalRequest(r, allowedPort); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(protocol.APIErrorResponse{
				Code:  "FORBIDDEN",
				Error: err.Error(),
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func splitHostOptionalPort(hostport string) (host string, port int, hasPort bool, err error) {
	trimmed := strings.TrimSpace(hostport)
	if trimmed == "" {
		return "", 0, false, errors.New("empty host")
	}

	// Bare bracketed IPv6 without port, e.g. "[::1]".
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		return trimmed[1 : len(trimmed)-1], 0, false, nil
	}

	// Try standard host:port split.
	if h, pStr, splitErr := net.SplitHostPort(trimmed); splitErr == nil {
		p, convErr := strconv.Atoi(pStr)
		if convErr != nil || p < 1 || p > 65535 {
			return "", 0, false, fmt.Errorf("invalid port %q", pStr)
		}
		return h, p, true, nil
	}

	// If there is a single colon (unbracketed invalid host:port), reject.
	if strings.Count(trimmed, ":") == 1 {
		return "", 0, false, fmt.Errorf("malformed host:port %q", trimmed)
	}

	return trimmed, 0, false, nil
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil {
		return false
	}
	return addr.IsLoopback()
}
