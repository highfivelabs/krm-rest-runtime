// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Endpoints is which hosts a Client may reach.
type Endpoints string

const (
	// EndpointsAny reaches whatever a Connection names, over http or
	// https, through the environment's proxy: a cluster's own services
	// too (a Vault at vault.vault.svc). The default.
	EndpointsAny Endpoints = "any"
	// EndpointsPublic reaches only public addresses, over https, with no
	// proxy, never following a redirect to another host, and only the
	// vendor's own API hosts where it names them (Vendor.AllowedHosts).
	// For a manager many tenants share, as in a hosted cluster.
	EndpointsPublic Endpoints = "public"
)

// ParseEndpoints reads a --endpoints value.
func ParseEndpoints(s string) (Endpoints, error) {
	switch e := Endpoints(strings.ToLower(strings.TrimSpace(s))); e {
	case "", EndpointsAny:
		return EndpointsAny, nil
	case EndpointsPublic:
		return e, nil
	}
	return "", fmt.Errorf("endpoints %q: want any or public", s)
}

// DefaultMaxResponseBytes is the largest response body a Client reads.
const DefaultMaxResponseBytes int64 = 4 << 20

// DefaultRequestTimeout bounds one request, the reading of its answer
// included.
const DefaultRequestTimeout = 60 * time.Second

// Policy is what bounds a Client: the hosts it may reach, how much of an
// answer it reads, and for how long it waits.
type Policy struct {
	Endpoints Endpoints
	// MaxResponseBytes is the largest response body read; a larger one is
	// an error (0: DefaultMaxResponseBytes).
	MaxResponseBytes int64
	// RequestTimeout is each request's deadline (0: DefaultRequestTimeout).
	RequestTimeout time.Duration
}

// DefaultPolicy is the Policy New gives a Client. The manager sets it from
// its flags (--endpoints, --max-response-bytes, --request-timeout) before
// any controller starts.
var DefaultPolicy = Policy{Endpoints: EndpointsAny, MaxResponseBytes: DefaultMaxResponseBytes, RequestTimeout: DefaultRequestTimeout}

// MaxResponse is the largest response body p reads.
func (p Policy) MaxResponse() int64 {
	if p.MaxResponseBytes <= 0 {
		return DefaultMaxResponseBytes
	}
	return p.MaxResponseBytes
}

// Timeout is each request's deadline under p.
func (p Policy) Timeout() time.Duration {
	if p.RequestTimeout <= 0 {
		return DefaultRequestTimeout
	}
	return p.RequestTimeout
}

// ErrEndpointPolicy is a request the endpoint policy refuses: a URL that
// is not https, a host the vendor does not name, a redirect to another
// host, or an address that is not public. The Connection is the caller's
// to fix.
var ErrEndpointPolicy = errors.New("endpoint policy")

// ErrResponseTooLarge is a response body larger than the Policy's
// MaxResponseBytes.
var ErrResponseTooLarge = errors.New("response too large")

// CheckURL says whether p lets a request to u be sent for vendor v: under
// EndpointsPublic, only https, and only to a host v.AllowedHosts names
// (any host, if it names none). The address the host resolves to is
// checked when it is dialed.
func CheckURL(v *Vendor, p Policy, u *url.URL) error {
	if p.Endpoints != EndpointsPublic {
		return nil
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%w: %s is not https", ErrEndpointPolicy, u.Redacted())
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return fmt.Errorf("%w: %s names no host", ErrEndpointPolicy, u.Redacted())
	}
	if v != nil && len(v.AllowedHosts) > 0 && !HostAllowed(v.AllowedHosts, host) {
		return fmt.Errorf("%w: %s is not one of %s's API hosts (%s)", ErrEndpointPolicy, host, v.Name, strings.Join(v.AllowedHosts, ", "))
	}
	return nil
}

// HostAllowed says whether host matches one of patterns: a host name
// exactly, or "*.example.com" for any name under example.com (not
// example.com itself).
func HostAllowed(patterns []string, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, p := range patterns {
		p = strings.ToLower(p)
		if suffix, ok := strings.CutPrefix(p, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == p {
			return true
		}
	}
	return false
}

// HTTPClient is an *http.Client that keeps to p, for vendor v: the one New
// gives a Client, and the one a vendor's own calls (an OAuth token
// exchange in AuthorizeE) should use, with CheckURL before each request.
// Under EndpointsAny it is the client of before: the default transport,
// its proxy, redirects followed.
func HTTPClient(v *Vendor, p Policy) *http.Client {
	c := &http.Client{Timeout: p.Timeout()}
	if p.Endpoints == EndpointsPublic {
		c.Transport = publicTransport()
		c.CheckRedirect = checkRedirect(v, p)
	}
	return c
}

// checkRedirect follows a redirect only to the same host, and only where
// CheckURL allows it.
func checkRedirect(v *Vendor, p Policy) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if from := via[0].URL; !strings.EqualFold(req.URL.Host, from.Host) {
			return fmt.Errorf("%w: a redirect from %s to another host, %s", ErrEndpointPolicy, from.Host, req.URL.Host)
		}
		return CheckURL(v, p, req.URL)
	}
}

var (
	publicOnce sync.Once
	publicRT   *http.Transport
)

// publicTransport is the transport every EndpointsPublic client shares, so
// that they share its connections.
func publicTransport() *http.Transport {
	publicOnce.Do(func() { publicRT = newPublicTransport(nil, nil) })
	return publicRT
}

// newPublicTransport is a transport that dials only public addresses and
// uses no proxy. lookup resolves a host (nil: the system resolver);
// control, if set, runs after the address check passes (tests).
func newPublicTransport(lookup func(ctx context.Context, host string) ([]netip.Addr, error), control func(network, address string, c syscall.RawConn) error) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	d := &guardedDialer{
		lookup: lookup,
		dialer: &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				if err := checkDial(address); err != nil {
					return err
				}
				if control != nil {
					return control(network, address, c)
				}
				return nil
			},
		},
	}
	t.DialContext = d.DialContext
	t.DialTLSContext = nil
	return t
}

// guardedDialer resolves a host and dials its addresses one by one; the
// dialer's Control checks each address as it is dialed, so the address
// checked is the address connected to, whatever the name resolved to
// before.
type guardedDialer struct {
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	dialer *net.Dialer
}

func (g *guardedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	if a, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{a}
	} else {
		lookup := g.lookup
		if lookup == nil {
			lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
		if addrs, err = lookup(ctx, host); err != nil {
			return nil, err
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%s: no addresses", host)
	}
	var first error
	for _, a := range addrs {
		c, err := g.dialer.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		if first == nil || errors.Is(first, ErrEndpointPolicy) && !errors.Is(err, ErrEndpointPolicy) {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

// checkDial is the dialer's Control: it refuses an address that is not
// public.
func checkDial(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrEndpointPolicy, address, err)
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s is not an address", ErrEndpointPolicy, host)
	}
	if !PublicAddr(a) {
		return fmt.Errorf("%w: %s is not a public address", ErrEndpointPolicy, a)
	}
	return nil
}

// nonPublic are the ranges PublicAddr refuses beyond what netip's own
// predicates name.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // this network
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (CGNAT)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and broadcast
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use IPv4/IPv6 translation
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
	v4compat  = netip.MustParsePrefix("::/96")
)

// PublicAddr says whether a is a public unicast address: not loopback,
// private (RFC 1918, ULA), link-local, shared (CGNAT), unspecified,
// multicast or reserved, in its IPv4 form or an IPv6 form that carries
// one (IPv4-mapped, NAT64, 6to4).
func PublicAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() {
		return false
	}
	if a.Is6() {
		b := a.As16()
		switch {
		case nat64.Contains(a):
			return PublicAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case sixToFour.Contains(a):
			return PublicAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		case v4compat.Contains(a):
			return false
		}
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
