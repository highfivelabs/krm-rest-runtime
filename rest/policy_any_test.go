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
	"syscall"
	"testing"
)

var anyPolicy = Policy{Endpoints: EndpointsAny}

// Under either policy no address is dialed where a cloud serves instance
// metadata, nor an unspecified or multicast one; loopback and private
// addresses are, under EndpointsAny.
func TestReachable(t *testing.T) {
	for _, c := range []struct {
		addr string
		ok   bool
	}{
		{"8.8.8.8", true},
		{"127.0.0.1", true},
		{"::1", true},
		{"10.0.0.1", true},
		{"192.168.1.1", true},
		{"100.64.0.1", true},
		{"fd00::1", true},
		{"::ffff:10.0.0.7", true},
		{"169.254.169.254", false}, // AWS, Google Cloud, Azure, Oracle metadata
		{"169.254.170.2", false},   // ECS task credentials
		{"::ffff:169.254.169.254", false},
		{"64:ff9b::a9fe:a9fe", false}, // NAT64 of 169.254.169.254
		{"2002:a9fe:a9fe::1", false},  // 6to4 of 169.254.169.254
		{"fe80::1", false},
		{"fd00:ec2::254", false},
		{"168.63.129.16", false},
		{"100.100.100.200", false},
		{"0.0.0.0", false},
		{"::", false},
		{"::169.254.169.254", false},
		{"224.0.0.1", false},
		{"ff02::1", false},
		{"255.255.255.255", false},
	} {
		a := netip.MustParseAddr(c.addr)
		if got := Reachable(a); got != c.ok {
			t.Errorf("Reachable(%s) = %v, want %v", c.addr, got, c.ok)
		}
		err := checkDial(context.Background(), "["+a.String()+"]:443", dialAny)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrEndpointPolicy) {
			t.Errorf("checkDial(%s) = %v, want allowed %v", c.addr, err, c.ok)
		}
	}
}

// What CheckURL refuses under either policy, and the deployer's own hosts.
func TestCheckURLAny(t *testing.T) {
	v := &Vendor{Name: "v", AllowedHosts: []string{"api.example.com"}}
	mine := Policy{Endpoints: EndpointsAny, AllowedHosts: []string{"vault.vault.svc", "*.corp.example"}}
	minePublic := Policy{Endpoints: EndpointsPublic, AllowedHosts: []string{"gitlab.corp.example"}}
	for _, c := range []struct {
		p    Policy
		url  string
		fail bool
	}{
		{anyPolicy, "https://anything.example.org/x", false},
		{anyPolicy, "http://vault.vault.svc:8200/v1", false},
		{anyPolicy, "ftp://files.example.org/x", true},
		{anyPolicy, "file:///etc/passwd", true},
		{anyPolicy, "gopher://127.0.0.1:6379/_x", true},
		{anyPolicy, "https://user:pass@api.example.com/x", true},
		{anyPolicy, "https://token@api.example.com/x", true},
		{anyPolicy, "https:///x", true},
		{mine, "http://vault.vault.svc:8200/v1", false},
		{mine, "https://gitlab.corp.example/api/v4", false},
		{mine, "https://GitLab.Corp.Example./api/v4", false},
		{mine, "https://corp.example/api/v4", true},
		{mine, "https://api.example.com/x", true},
		{mine, "https://gitlab.corp.example.evil.org/x", true},
		// The deployer's hosts take the place of the vendor's.
		{minePublic, "https://gitlab.corp.example/x", false},
		{minePublic, "https://api.example.com/x", true},
		{minePublic, "http://gitlab.corp.example/x", true},
	} {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckURL(v, c.p, u)
		if (err != nil) != c.fail || err != nil && !errors.Is(err, ErrEndpointPolicy) {
			t.Errorf("CheckURL(%q %v, %s) = %v, want fail %v", c.p.Endpoints, c.p.AllowedHosts, c.url, err, c.fail)
		}
		if err != nil && (strings.Contains(err.Error(), "pass@") || strings.Contains(err.Error(), "token@")) {
			t.Errorf("CheckURL(%s): the error holds the URL's user or password: %v", c.url, err)
		}
	}
}

func TestParseAllowedHosts(t *testing.T) {
	got, err := ParseAllowedHosts(" Vault.vault.svc , *.corp.example.,, ")
	if err != nil || strings.Join(got, "|") != "vault.vault.svc|*.corp.example" {
		t.Errorf("ParseAllowedHosts = %v, %v", got, err)
	}
	if got, err := ParseAllowedHosts(""); err != nil || got != nil {
		t.Errorf("ParseAllowedHosts(\"\") = %v, %v", got, err)
	}
	for _, bad := range []string{"https://x.example", "x.example:443", "*", "*.", "a.*.example", "user@x.example", "x.example/path"} {
		if _, err := ParseAllowedHosts(bad); err == nil {
			t.Errorf("ParseAllowedHosts(%q): no error", bad)
		}
	}
}

// Under EndpointsAny the address is checked as it is dialed: a name that
// resolves to a metadata address is refused, and a public address is
// dialed for https but not for http.
func TestAnyChecksAddressAtDial(t *testing.T) {
	var mu sync.Mutex
	answer := map[string]string{
		"metadata.example.com": "169.254.169.254",
		"api.example.com":      "93.184.215.14",
		"vault.vault.svc":      "10.0.0.7",
	}
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(answer[host])}, nil
	}
	var dialed []string
	control := func(_, address string, _ syscall.RawConn) error {
		mu.Lock()
		dialed = append(dialed, address)
		mu.Unlock()
		return errStop // allowed by the check: stop before a real connection
	}
	v := &Vendor{Name: "v"}
	rt := newAnyTransport(lookup, control)
	rt.Proxy = nil
	get := func(base string) error {
		c := New(v, base, nil)
		c.Policy = anyPolicy
		c.HTTP = &http.Client{Transport: rt}
		_, err := c.Do(context.Background(), http.MethodGet, "/x", nil)
		return err
	}
	for base, refused := range map[string]bool{
		"https://metadata.example.com": true,
		"http://metadata.example.com":  true,
		"http://169.254.169.254":       true,
		"http://[fd00:ec2::254]":       true,
		"http://0.0.0.0:8080":          true,
		"https://api.example.com":      false,
		"http://api.example.com":       true, // credentials unencrypted to a public address
		"http://vault.vault.svc:8200":  false,
		"https://vault.vault.svc:8200": false,
	} {
		err := get(base)
		if refused != errors.Is(err, ErrEndpointPolicy) || !refused && !errors.Is(err, errStop) {
			t.Errorf("%s: %v, want refused %v", base, err, refused)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range dialed {
		if a != "93.184.215.14:443" && a != "10.0.0.7:8200" {
			t.Errorf("dialed %s", a)
		}
	}
}

// Under EndpointsAny too a redirect is followed to the same host only,
// and a vendor's credential header never reaches another.
func TestAnyRedirects(t *testing.T) {
	var got sync.Map
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store("other", r.Header.Get("X-Api-Key"))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/other":
			http.Redirect(w, r, other.URL+"/ok", http.StatusFound)
		case "/ok":
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	v := &Vendor{Name: "v", Authorize: func(req *http.Request, creds map[string]string) { req.Header.Set("X-Api-Key", creds["key"]) }}
	c := New(v, srv.URL, map[string]string{"key": "s3cret"})
	if out, err := c.Do(context.Background(), http.MethodGet, "/same", nil); err != nil || out.(map[string]any)["ok"] != true {
		t.Errorf("same host: %v, %v", out, err)
	}
	if _, err := c.Do(context.Background(), http.MethodGet, "/other", nil); !errors.Is(err, ErrEndpointPolicy) {
		t.Errorf("another host: %v, want ErrEndpointPolicy", err)
	}
	if key, ok := got.Load("other"); ok {
		t.Errorf("the other host was sent a request, with the credential %q", key)
	}
}
