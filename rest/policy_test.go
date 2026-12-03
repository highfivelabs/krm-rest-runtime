// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var public = Policy{Endpoints: EndpointsPublic}

// Under the public policy only public unicast addresses are dialed, in
// whatever form they are written.
func TestPublicAddr(t *testing.T) {
	for _, c := range []struct {
		addr string
		ok   bool
	}{
		{"8.8.8.8", true},
		{"104.16.132.229", true},
		{"2606:4700::6810:84e5", true},
		{"::ffff:8.8.8.8", true},
		{"64:ff9b::808:808", true},
		{"2002:808:808::1", true},

		{"127.0.0.1", false},
		{"127.1.2.3", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		{"0.0.0.0", false},
		{"0.1.2.3", false},
		{"::", false},
		{"::ffff:0.0.0.0", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"172.31.255.255", false},
		{"192.168.1.1", false},
		{"::ffff:10.1.2.3", false},
		{"::ffff:192.168.0.1", false},
		{"fc00::1", false},
		{"fd12:3456::1", false},
		{"169.254.169.254", false},
		{"::ffff:169.254.169.254", false},
		{"fe80::1", false},
		{"fe80::1%en0", false},
		{"100.64.0.1", false},
		{"100.127.255.254", false},
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"ff02::1", false},
		{"255.255.255.255", false},
		{"240.0.0.1", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"64:ff9b::7f00:1", false},    // NAT64 of 127.0.0.1
		{"64:ff9b::a9fe:a9fe", false}, // NAT64 of 169.254.169.254
		{"2002:7f00:1::1", false},     // 6to4 of 127.0.0.1
		{"2002:c0a8:101::1", false},   // 6to4 of 192.168.1.1
		{"::127.0.0.1", false},        // IPv4-compatible
		{"2001:db8::1", false},
	} {
		a, err := netip.ParseAddr(c.addr)
		if err != nil {
			t.Fatalf("%s: %v", c.addr, err)
		}
		if got := PublicAddr(a); got != c.ok {
			t.Errorf("PublicAddr(%s) = %v, want %v", c.addr, got, c.ok)
		}
		err = checkDial(context.Background(), "["+a.String()+"]:443", dialPublic)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrEndpointPolicy) {
			t.Errorf("checkDial(%s) = %v, want allowed %v", c.addr, err, c.ok)
		}
	}
}

func TestParseEndpoints(t *testing.T) {
	for in, want := range map[string]Endpoints{"": EndpointsAny, "any": EndpointsAny, "public": EndpointsPublic, " Public ": EndpointsPublic} {
		if got, err := ParseEndpoints(in); err != nil || got != want {
			t.Errorf("ParseEndpoints(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseEndpoints("private"); err == nil {
		t.Error("ParseEndpoints(private): no error")
	}
}

func TestHostAllowed(t *testing.T) {
	pats := []string{"api.example.com", "*.example.net"}
	for host, want := range map[string]bool{
		"api.example.com":     true,
		"API.Example.com.":    true,
		"x.api.example.com":   false,
		"example.com":         false,
		"a.example.net":       true,
		"a.b.example.net":     true,
		"example.net":         false,
		"badexample.net":      false,
		"example.net.evil.io": false,
	} {
		if got := HostAllowed(pats, host); got != want {
			t.Errorf("HostAllowed(%q) = %v, want %v", host, got, want)
		}
	}
}

// Under the public policy a URL must be https, and on one of the vendor's
// hosts where it names them; under any, everything goes.
func TestCheckURL(t *testing.T) {
	named := &Vendor{Name: "v", AllowedHosts: []string{"api.example.com", "*.example.net"}}
	open := &Vendor{Name: "w"}
	for _, c := range []struct {
		v    *Vendor
		p    Policy
		url  string
		fail bool
	}{
		{named, public, "https://api.example.com/x", false},
		{named, public, "https://eu.example.net/x", false},
		{named, public, "https://api.example.com:8443/x", false},
		{named, public, "http://api.example.com/x", true},
		{named, public, "https://other.example.org/x", true},
		{named, public, "https://127.0.0.1/x", true},
		{open, public, "https://vault.example.org/v1", false},
		{open, public, "http://vault.example.org/v1", true},
		{named, Policy{}, "http://vault.vault.svc:8200/v1", false},
		{open, Policy{Endpoints: EndpointsAny}, "http://127.0.0.1/x", false},
	} {
		u, _ := url.Parse(c.url)
		err := CheckURL(c.v, c.p, u)
		if (err != nil) != c.fail || err != nil && !errors.Is(err, ErrEndpointPolicy) {
			t.Errorf("CheckURL(%s, %q, %s) = %v, want fail %v", c.v.Name, c.p.Endpoints, c.url, err, c.fail)
		}
	}
}

// A Client under the public policy refuses a host the vendor does not
// name before anything is sent.
func TestClientAllowedHosts(t *testing.T) {
	v := &Vendor{Name: "v", AllowedHosts: []string{"api.example.com"}}
	c := New(v, "https://elsewhere.example.org", nil)
	c.Policy = public
	c.HTTP = HTTPClient(v, public)
	c.HTTP.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("sent")
		return nil, nil
	})
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); !errors.Is(err, ErrEndpointPolicy) {
		t.Errorf("Do = %v, want ErrEndpointPolicy", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The public policy never dials a loopback address, even one a Connection
// names directly; under any (the default) it is reached as before.
func TestPublicRefusesLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	v := &Vendor{Name: "v"}

	c := New(v, srv.URL, nil)
	c.Policy = public
	c.HTTP = HTTPClient(v, public)
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); !errors.Is(err, ErrEndpointPolicy) {
		t.Errorf("public: Do = %v, want ErrEndpointPolicy", err)
	}
	if hits.Load() != 0 {
		t.Errorf("public: the server was reached %d times", hits.Load())
	}

	c = New(v, srv.URL, nil)
	c.HTTP.Transport = srv.Client().Transport
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
		t.Errorf("any: Do = %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("any: the server was reached %d times, want 1", hits.Load())
	}
}

var errStop = errors.New("test: stop before connecting")

// The address checked is the one dialed: a name that resolved to a public
// address before and to a private one now is refused now. The check is
// made on each dial, after the lookup, not on an earlier answer.
func TestPublicChecksAddressAtDial(t *testing.T) {
	var mu sync.Mutex
	answers := [][]netip.Addr{
		{netip.MustParseAddr("93.184.215.14")},
		{netip.MustParseAddr("127.0.0.1")},
		{netip.MustParseAddr("8.8.4.4"), netip.MustParseAddr("::ffff:10.0.0.7")},
	}
	lookups := 0
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		a := answers[lookups%len(answers)]
		lookups++
		return a, nil
	}
	var dialed []string
	control := func(_, address string, _ syscall.RawConn) error {
		mu.Lock()
		dialed = append(dialed, address)
		mu.Unlock()
		return errStop // allowed by the check: stop before a real connection
	}
	hc := &http.Client{Transport: newPublicTransport(lookup, control)}
	get := func() error {
		req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
		resp, err := hc.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}

	// 1: public: passes the check, then the test stops it.
	if err := get(); !errors.Is(err, errStop) || errors.Is(err, ErrEndpointPolicy) {
		t.Fatalf("public answer: %v, want the test's stop", err)
	}
	// 2: the same name now answers loopback: refused at the dial.
	if err := get(); !errors.Is(err, ErrEndpointPolicy) {
		t.Fatalf("private answer: %v, want ErrEndpointPolicy", err)
	}
	// 3: a public and a private address: the public one is tried, the
	// private one refused.
	_ = get()
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(dialed, ",") != "93.184.215.14:443,8.8.4.4:443" {
		t.Errorf("dialed %v; want only the public addresses", dialed)
	}
	if lookups != 3 {
		t.Errorf("%d lookups, want one per request", lookups)
	}
}

// Under the public policy a redirect is followed to the same host only.
func TestPublicRedirects(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/other":
			u, _ := url.Parse(srv.URL)
			http.Redirect(w, r, "https://localhost:"+u.Port()+"/ok", http.StatusFound)
		case "/plain":
			u, _ := url.Parse(srv.URL)
			http.Redirect(w, r, "http://"+u.Host+"/ok", http.StatusFound)
		case "/ok":
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	v := &Vendor{Name: "v"}
	c := New(v, srv.URL, nil)
	c.Policy = public
	c.HTTP = HTTPClient(v, public)
	c.HTTP.Transport = srv.Client().Transport // the test server's own address; the redirect check is what is tested
	if out, err := c.Do(context.Background(), http.MethodGet, "/same", nil); err != nil || out.(map[string]any)["ok"] != true {
		t.Errorf("same host: %v, %v", out, err)
	}
	for _, p := range []string{"/other", "/plain"} {
		if _, err := c.Do(context.Background(), http.MethodGet, p, nil); !errors.Is(err, ErrEndpointPolicy) {
			t.Errorf("%s: %v, want ErrEndpointPolicy", p, err)
		}
	}
}

// A response larger than the policy's cap is an error, not a truncated
// answer.
func TestMaxResponseBytes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 100
		if r.URL.Path == "/big" {
			n = 101
		}
		_, _ = w.Write([]byte(`"` + strings.Repeat("a", n-2) + `"`))
	}))
	defer srv.Close()
	c := New(&Vendor{Name: "v"}, srv.URL, nil)
	c.Policy.MaxResponseBytes = 100
	if _, err := c.Do(context.Background(), http.MethodGet, "/fits", nil); err != nil {
		t.Errorf("100 bytes: %v", err)
	}
	if _, err := c.Do(context.Background(), http.MethodGet, "/big", nil); !errors.Is(err, ErrResponseTooLarge) {
		t.Errorf("101 bytes: %v, want ErrResponseTooLarge", err)
	}
	if DefaultPolicy.MaxResponse() != 4<<20 {
		t.Errorf("default cap %d", DefaultPolicy.MaxResponse())
	}
}

// Each request has a deadline, the reading of its answer included.
func TestRequestTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := New(&Vendor{Name: "v"}, srv.URL, nil)
	c.Policy.RequestTimeout = 50 * time.Millisecond
	start := time.Now()
	_, err := c.Do(context.Background(), http.MethodGet, "/slow", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Do = %v, want a deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}
