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
	// EndpointsAny reaches the host a Connection names, over http or
	// https, through the environment's proxy: a cluster's own services
	// too (a Vault at vault.vault.svc). The default. It is still bounded
	// (CheckURL, Reachable): never a link-local address (a cloud's
	// metadata service), never http to a public address, never a redirect
	// to another host, and only Policy.AllowedHosts where the deployer
	// names them.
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
	// AllowedHosts are the only hosts a Client may reach, where the
	// deployer names any (--allowed-hosts): a host name, or
	// "*.example.com" for any name under it. Under either Endpoints; they
	// take the place of Vendor.AllowedHosts.
	AllowedHosts []string
	// QPS is how many requests a second a Client sends to one account (a
	// base URL and its credentials), across every Client of that account
	// in the process, and Burst how many it may send at once (0: QPS
	// rounded up). QPS 0 is no limit: the manager sets one (--api-qps).
	QPS   float64
	Burst int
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

// CheckURL says whether p lets a request to u be sent for vendor v. Under
// either Endpoints: only http or https, a host, no user or password in the
// URL, and only a host p.AllowedHosts names, where it names any. Under
// EndpointsPublic also: only https, and only a host v.AllowedHosts names
// (any host, if it names none and p.AllowedHosts does not either). The
// address the host resolves to is checked when it is dialed.
func CheckURL(v *Vendor, p Policy, u *url.URL) error {
	if u.Scheme != "https" && (u.Scheme != "http" || p.Endpoints == EndpointsPublic) {
		return fmt.Errorf("%w: %s is not https", ErrEndpointPolicy, bare(u))
	}
	if u.User != nil {
		return fmt.Errorf("%w: %s carries a user or password; credentials belong in the Connection's Secret", ErrEndpointPolicy, bare(u))
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return fmt.Errorf("%w: %s names no host", ErrEndpointPolicy, bare(u))
	}
	if len(p.AllowedHosts) > 0 {
		if !HostAllowed(p.AllowedHosts, host) {
			return fmt.Errorf("%w: %s is not one of the allowed hosts (%s)", ErrEndpointPolicy, host, strings.Join(p.AllowedHosts, ", "))
		}
		return nil
	}
	if p.Endpoints == EndpointsPublic && v != nil && len(v.AllowedHosts) > 0 && !HostAllowed(v.AllowedHosts, host) {
		return fmt.Errorf("%w: %s is not one of %s's API hosts (%s)", ErrEndpointPolicy, host, v.Name, strings.Join(v.AllowedHosts, ", "))
	}
	return nil
}

// bare is u for an error's text, less any user and password: a token
// written as the user is as secret as a password.
func bare(u *url.URL) string {
	c := *u
	c.User = nil
	return c.String()
}

// ParseAllowedHosts reads an --allowed-hosts value: comma-separated host
// names, each a name or "*.example.com".
func ParseAllowedHosts(s string) ([]string, error) {
	var out []string
	for _, h := range strings.Split(s, ",") {
		h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
		if h == "" {
			continue
		}
		name := strings.TrimPrefix(h, "*.")
		if name == "" || strings.ContainsAny(name, "*/:@ ") {
			return nil, fmt.Errorf("allowed host %q: want a host name, or *.example.com", h)
		}
		out = append(out, h)
	}
	return out, nil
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
// Under EndpointsAny it uses the environment's proxy and dials any address
// but those Reachable refuses; under EndpointsPublic, no proxy and public
// addresses only. Under either, a redirect is followed only to the same
// host.
func HTTPClient(v *Vendor, p Policy) *http.Client {
	c := &http.Client{Timeout: p.Timeout(), CheckRedirect: checkRedirect(v, p)}
	if p.Endpoints == EndpointsPublic {
		c.Transport = publicTransport()
	} else {
		c.Transport = anyTransport()
	}
	return c
}

type noResendKey struct{}

// WithoutResend marks a request that must not be sent twice (a create): a
// redirect that would send it again is not followed, and is answered as the
// error it is.
func WithoutResend(ctx context.Context) context.Context {
	return context.WithValue(ctx, noResendKey{}, true)
}

// checkRedirect follows a redirect only to the same host, never from https
// to http, and only where CheckURL allows it. A redirect to another host
// would carry the vendor's credential headers there: net/http drops only
// Authorization and Cookie on the way, not a vendor's own (X-Auth-Key,
// DD-API-KEY, PRIVATE-TOKEN, X-Vault-Token).
func checkRedirect(v *Vendor, p Policy) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.Context().Value(noResendKey{}) != nil && req.Method != http.MethodGet && req.Method != http.MethodHead {
			// A 307 or 308: following it would send the request again.
			return http.ErrUseLastResponse
		}
		from := via[0].URL
		if !strings.EqualFold(req.URL.Host, from.Host) {
			return fmt.Errorf("%w: a redirect from %s to another host, %s", ErrEndpointPolicy, from.Host, req.URL.Host)
		}
		if from.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("%w: a redirect from https to %s", ErrEndpointPolicy, req.URL.Scheme)
		}
		return CheckURL(v, p, req.URL)
	}
}

var (
	publicOnce sync.Once
	publicRT   *http.Transport
	anyOnce    sync.Once
	anyRT      *http.Transport
)

// publicTransport is the transport every EndpointsPublic client shares, so
// that they share its connections.
func publicTransport() *http.Transport {
	publicOnce.Do(func() { publicRT = newPublicTransport(nil, nil) })
	return publicRT
}

// anyTransport is the transport every EndpointsAny client shares.
func anyTransport() *http.Transport {
	anyOnce.Do(func() { anyRT = newAnyTransport(nil, nil) })
	return anyRT
}

// newPublicTransport is a transport that dials only public addresses and
// uses no proxy. lookup resolves a host (nil: the system resolver);
// control, if set, runs after the address check passes (tests).
func newPublicTransport(lookup func(ctx context.Context, host string) ([]netip.Addr, error), control func(network, address string, c syscall.RawConn) error) *http.Transport {
	t := newGuardedTransport(lookup, control, dialPublic)
	t.Proxy = nil
	return t
}

// dialPublic is EndpointsPublic's check of an address as it is dialed.
func dialPublic(_ context.Context, a netip.Addr) error {
	if !PublicAddr(a) {
		return fmt.Errorf("%w: %s is not a public address", ErrEndpointPolicy, a)
	}
	return nil
}

// dialAny is EndpointsAny's check of an address as it is dialed.
func dialAny(ctx context.Context, a netip.Addr) error {
	if !Reachable(a) {
		return fmt.Errorf("%w: %s is a link-local, metadata, unspecified or multicast address", ErrEndpointPolicy, a)
	}
	if cleartext(ctx) && PublicAddr(a) {
		return fmt.Errorf("%w: http to the public address %s would send credentials unencrypted; use https", ErrEndpointPolicy, a)
	}
	return nil
}

// newAnyTransport is EndpointsAny's transport: the environment's proxy,
// and a dialer that refuses the addresses Reachable does, and a public
// address for a request sent over http, whose credentials anyone on the
// way could read. Through a proxy, the address dialed and checked is the
// proxy's: what the proxy reaches is the proxy's to bound.
func newAnyTransport(lookup func(ctx context.Context, host string) ([]netip.Addr, error), control func(network, address string, c syscall.RawConn) error) *http.Transport {
	return newGuardedTransport(lookup, control, dialAny)
}

type cleartextKey struct{}

// withScheme notes on a request's context that it goes over http, for the
// dialer: a connection is dialed with the context of the request that
// needs it, and one dialed for http serves only http requests.
func withScheme(ctx context.Context, scheme string) context.Context {
	if scheme != "http" {
		return ctx
	}
	return context.WithValue(ctx, cleartextKey{}, true)
}

func cleartext(ctx context.Context) bool {
	v, _ := ctx.Value(cleartextKey{}).(bool)
	return v
}

// newGuardedTransport is the default transport with a dialer that connects
// only to an address check passes.
func newGuardedTransport(lookup func(ctx context.Context, host string) ([]netip.Addr, error), control func(network, address string, c syscall.RawConn) error, check func(ctx context.Context, a netip.Addr) error) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	d := &guardedDialer{
		lookup: lookup,
		dialer: &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			ControlContext: func(ctx context.Context, network, address string, c syscall.RawConn) error {
				if err := checkDial(ctx, address, check); err != nil {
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

// checkDial is the dialer's Control: it refuses an address check does.
func checkDial(ctx context.Context, address string, check func(ctx context.Context, a netip.Addr) error) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrEndpointPolicy, address, err)
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s is not an address", ErrEndpointPolicy, host)
	}
	return check(ctx, a)
}

// neverReached are the addresses Reachable refuses beyond what netip's own
// predicates name: the metadata and platform services of clouds that are
// not link-local.
var neverReached = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),          // this network
	netip.MustParsePrefix("255.255.255.255/32"), // broadcast
	netip.MustParsePrefix("168.63.129.16/32"),   // Azure's platform (wire server)
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud's metadata service
	netip.MustParsePrefix("fd00:ec2::/32"),      // AWS's IPv6 metadata, time and DNS services
}

// Reachable says whether a is an address a Client may connect to under
// either Endpoints: not link-local (169.254.0.0/16 and fe80::/10, where
// clouds serve instance metadata and its credentials), not another
// cloud metadata or platform address, not unspecified (0.0.0.0 and ::
// reach the manager's own host), multicast or broadcast, in its IPv4 form
// or an IPv6 form that carries one. Loopback and private addresses are
// reachable: EndpointsPublic refuses those (PublicAddr).
func Reachable(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() {
		return false
	}
	if a.Is6() {
		b := a.As16()
		switch {
		case nat64.Contains(a):
			return Reachable(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case sixToFour.Contains(a):
			return Reachable(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		case v4compat.Contains(a) && !a.IsLoopback():
			return false
		}
	}
	if a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range neverReached {
		if p.Contains(a) {
			return false
		}
	}
	return true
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
