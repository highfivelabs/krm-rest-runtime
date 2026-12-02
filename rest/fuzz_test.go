// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"net/url"
	"strings"
	"testing"
)

// A spec value fills a path's {param} or {+param}. Whatever the value, the
// URL made goes to the Connection's host, down the template's own path:
// the value adds no query, no fragment, no . or .. segment, and, for a
// plain {param}, no segment at all; and it reads back as it was written.
func FuzzExpand(f *testing.F) {
	for _, v := range []string{"x", "feature/x", "..", ".", "a/../b", "a?b=c", "a#b", "%2e%2e", "%2F", "a b", "a\\b", "/", "//", "a//b", "é/ü", "\x00", "a\nb", "@evil.example", "x:y@evil.example/", "{p}", "}{"} {
		f.Add(v, false)
		f.Add(v, true)
	}
	f.Fuzz(func(t *testing.T, value string, keep bool) {
		tmpl := "/repos/{p}/settings"
		if keep {
			tmpl = "/repos/{+p}/settings"
		}
		out, err := Expand(tmpl, map[string]string{"p": value})
		if err != nil {
			return
		}
		const base = "https://api.example.com/v1"
		u, err := url.Parse(base + out)
		if err != nil {
			t.Fatalf("Expand(%q) = %q: not a URL: %v", value, out, err)
		}
		if u.Host != "api.example.com" || u.Scheme != "https" || u.User != nil {
			t.Fatalf("Expand(%q) = %q: goes to %s://%s (user %v)", value, out, u.Scheme, u.Host, u.User)
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(out, "?#") {
			t.Fatalf("Expand(%q) = %q: a query or a fragment", value, out)
		}
		segs := strings.Split(u.EscapedPath(), "/")
		if len(segs) < 5 || segs[0] != "" || segs[1] != "v1" || segs[2] != "repos" || segs[len(segs)-1] != "settings" {
			t.Fatalf("Expand(%q) = %q: not under the template's path", value, out)
		}
		mid := segs[3 : len(segs)-1]
		if !keep && len(mid) != 1 {
			t.Fatalf("Expand(%q) = %q: {p} filled %d segments", value, out, len(mid))
		}
		var back []string
		for _, s := range mid {
			raw, err := url.PathUnescape(s)
			if err != nil {
				t.Fatalf("Expand(%q) = %q: segment %q: %v", value, out, s, err)
			}
			if s == "" || s == "." || s == ".." || raw == "." || raw == ".." {
				t.Fatalf("Expand(%q) = %q: an empty, . or .. segment", value, out)
			}
			back = append(back, raw)
		}
		if got := strings.Join(back, "/"); got != value {
			t.Fatalf("Expand(%q) = %q: reads back as %q", value, out, got)
		}
		// What a server resolving dot segments would see is the same path.
		if ref := u.ResolveReference(&url.URL{}); ref.EscapedPath() != u.EscapedPath() {
			t.Fatalf("Expand(%q) = %q: resolves to %q", value, out, ref.EscapedPath())
		}
	})
}

// The next page of a list is followed only on the Connection's own base
// URL, whatever a Link header says.
func FuzzNextPage(f *testing.F) {
	for _, l := range []string{
		`<https://api.example.com/v1/items?page=2>; rel="next"`,
		`<https://evil.example/v1/items?page=2>; rel="next"`,
		`<https://api.example.com.evil.example/v1/x>; rel="next"`,
		`<https://api.example.com/v1@evil.example/x>; rel="next"`,
		`<https://api.example.com/v1/../../x>; rel=next`,
		`<//evil.example/x>; rel="next"`,
		`</v1/x>; rel="prev", <https://api.example.com/v1/y>; rel="next"`,
	} {
		f.Add(l)
	}
	c := &Client{Vendor: &Vendor{Name: "v"}, BaseURL: "https://api.example.com/v1"}
	f.Fuzz(func(t *testing.T, link string) {
		next := c.nextPage(link)
		if next == "" {
			return
		}
		if next[0] != '/' && next[0] != '?' {
			t.Fatalf("nextPage(%q) = %q: not a path or a query", link, next)
		}
		u, err := url.Parse(c.BaseURL + next)
		if err != nil {
			return // refused when sent
		}
		if u.Host != "api.example.com" || u.Scheme != "https" || u.User != nil {
			t.Fatalf("nextPage(%q) = %q: goes to %s", link, next, u.Host)
		}
	})
}

// No rate-limit header makes a wait that is negative or past the bound.
func FuzzRateLimitHeaders(f *testing.F) {
	for _, s := range [][3]string{{"30", "0", "60"}, {"Wed, 21 Oct 2026 07:28:00 GMT", "", ""}, {"-1", "0", "1800000600"}, {"1e309", "0", "NaN"}, {"", "0", "9223372036854775807"}, {"NaN", "-0", "Inf"}} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, retryAfter, remaining, reset string) {
		h := map[string][]string{"Retry-After": {retryAfter}, "X-Ratelimit-Remaining": {remaining}, "X-Ratelimit-Reset": {reset}}
		wait, _ := rateLimitHeaders(h, now())
		if wait < 0 {
			t.Fatalf("a wait of %s", wait)
		}
		a := &account{}
		if got := a.pause(now(), wait); got <= 0 || got > MaxRateLimitPause {
			t.Fatalf("a pause of %s", got)
		}
	})
}
