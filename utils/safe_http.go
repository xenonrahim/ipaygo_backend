package utils

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"
)

// ErrBlockedAddress is returned when an outbound request would reach a private,
// loopback or otherwise internal address.
var ErrBlockedAddress = errors.New("destination address is not allowed (private or internal network)")

// IsPublicIP reports whether ip is a normal internet address, i.e. not loopback,
// private (RFC1918/ULA), link-local (incl. cloud metadata 169.254.169.254),
// CGNAT, multicast or unspecified.
func IsPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() {
		return false
	}
	// 100.64.0.0/10 carrier-grade NAT, 0.0.0.0/8, 198.18.0.0/15 benchmarking.
	for _, p := range []string{"100.64.0.0/10", "0.0.0.0/8", "198.18.0.0/15"} {
		if netip.MustParsePrefix(p).Contains(ip) {
			return false
		}
	}
	return true
}

// NewPublicOnlyHTTPClient returns an HTTP client for user-supplied URLs (such
// as merchant webhooks). Every connection — including after redirects and DNS
// changes — is checked at dial time and refused unless it goes to a public IP,
// so the server cannot be used to reach its own internal network (SSRF).
//
// Set ALLOW_PRIVATE_WEBHOOKS=true only for local development.
func NewPublicOnlyHTTPClient(timeout time.Duration) *http.Client {
	allowPrivate := strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_WEBHOOKS")), "true")
	dialer := &net.Dialer{
		Timeout: 3 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			if allowPrivate {
				return nil
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return ErrBlockedAddress
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !IsPublicIP(ip) {
				return ErrBlockedAddress
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil, // a proxy would hide the real destination from the check
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: timeout,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect to unsupported scheme")
			}
			return nil
		},
	}
}
