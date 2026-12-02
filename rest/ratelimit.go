// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// A vendor counts requests against an account, not against a kind or an
// object, so what limits them here is kept per account: a base URL and its
// credentials. Every Client of an account in the process shares one
// account, whichever controller made it. Two things bound an account's
// requests:
//
//   - a token bucket (Policy.QPS, Policy.Burst), which spreads them out
//     before the vendor has to refuse any;
//   - a pause, set when the vendor says to wait (a 429, a 503 or 403 with
//     Retry-After, or a rate-limit header that says none are left). Until
//     it ends no request is sent: each waits for the end if it is near
//     (MaxThrottleWait), and else fails at once with a *RateLimitedError
//     that says when to try again.

// RateLimit is a vendor's own request rate (Vendor.RateLimit), which the
// manager uses where its flags name none.
type RateLimit struct {
	// QPS is requests a second to one account; Burst how many at once.
	QPS   float64
	Burst int
}

// DefaultQPS and DefaultBurst are the manager's rate for a vendor that
// names none: under the documented limit of every vendor served but
// GitHub's and Cloudflare's hourly and five-minute budgets, which the
// pause holds to when they run out.
const (
	DefaultQPS   = 10.0
	DefaultBurst = 20
)

// MaxThrottleWait is the longest a request waits to be sent, for the token
// bucket or for a pause to end; one that would wait longer fails with a
// *RateLimitedError instead, so that a controller's worker is not held. A
// live test run sets it longer, to wait a vendor's pause out.
var MaxThrottleWait = 30 * time.Second

// MaxRateLimitPause is the longest pause one answer can set, whatever it
// asks for.
var MaxRateLimitPause = time.Hour

// rateLimitBackoff is the pause after a 429 that names no wait: doubled
// for each in a row, up to maxRateLimitBackoff.
const (
	rateLimitBackoff    = 5 * time.Second
	maxRateLimitBackoff = 5 * time.Minute
)

// RateLimitedError is a request the vendor refused for its rate (API is
// its answer), or one not sent because the account is paused or its token
// bucket is spent (API is nil). RetryAfter is how long to wait.
type RateLimitedError struct {
	RetryAfter time.Duration
	API        *APIError
}

func (e *RateLimitedError) Error() string {
	wait := e.RetryAfter.Round(time.Second)
	if e.API == nil {
		return fmt.Sprintf("rate limited: not sent; retry in %s", wait)
	}
	return fmt.Sprintf("rate limited: retry in %s: %s", wait, e.API.Error())
}

// Unwrap is the vendor's answer, so that errors.As finds the *APIError.
func (e *RateLimitedError) Unwrap() error {
	if e.API == nil {
		return nil
	}
	return e.API
}

// account is what bounds the requests to one vendor account.
type account struct {
	mu      sync.Mutex
	limiter *rate.Limiter
	qps     float64
	burst   int
	until   time.Time // paused until
	strikes int       // 429s in a row that named no wait
	used    time.Time
}

var (
	accountsMu sync.Mutex
	accounts   = map[[sha256.Size]byte]*account{}
	// now and sleep are the clock (tests replace them).
	now   = time.Now
	sleep = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
)

// accountIdle is how long an account nothing used is kept.
const accountIdle = time.Hour

// accountKey names an account: the vendor, the base URL and the
// credentials, hashed so that no credential is kept as a map key.
func accountKey(vendor, baseURL string, creds map[string]string) [sha256.Size]byte {
	keys := make([]string, 0, len(creds))
	for k := range creds {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, part := range append([]string{vendor, baseURL}, keys...) {
		fmt.Fprintf(h, "%d:%s", len(part), part)
		if v, ok := creds[part]; ok && part != vendor && part != baseURL {
			fmt.Fprintf(h, "=%d:%s", len(v), v)
		}
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// accountOf is the account c's requests count against.
func (c *Client) accountOf() *account {
	if a := c.acct.Load(); a != nil {
		return a
	}
	name := ""
	if c.Vendor != nil {
		name = c.Vendor.Name
	}
	key := accountKey(name, c.BaseURL, c.Creds)
	t := now()
	accountsMu.Lock()
	a := accounts[key]
	if a == nil {
		for k, old := range accounts {
			old.mu.Lock()
			idle := t.Sub(old.used) > accountIdle && !t.Before(old.until)
			old.mu.Unlock()
			if idle {
				delete(accounts, k)
			}
		}
		a = &account{used: t}
		accounts[key] = a
	}
	accountsMu.Unlock()
	c.acct.Store(a)
	return a
}

// before is called before a request is sent: it waits for the account's
// pause to end, then for the token bucket, and fails at once with a
// *RateLimitedError if either wait is longer than MaxThrottleWait.
func (a *account) before(ctx context.Context, p Policy) error {
	for {
		t := now()
		a.mu.Lock()
		a.used = t
		d := a.until.Sub(t)
		a.mu.Unlock()
		if d <= 0 {
			break
		}
		if d > MaxThrottleWait {
			return &RateLimitedError{RetryAfter: d}
		}
		if err := sleep(ctx, d); err != nil {
			return err
		}
	}
	t := now()
	a.mu.Lock()
	if p.QPS <= 0 {
		a.mu.Unlock()
		return nil
	}
	burst := p.Burst
	if burst <= 0 {
		burst = int(math.Ceil(p.QPS))
	}
	if a.limiter == nil || a.qps != p.QPS || a.burst != burst {
		a.limiter, a.qps, a.burst = rate.NewLimiter(rate.Limit(p.QPS), burst), p.QPS, burst
	}
	r := a.limiter.ReserveN(t, 1)
	a.mu.Unlock()
	d := r.DelayFrom(t)
	if d <= 0 {
		return nil
	}
	if d > MaxThrottleWait {
		r.CancelAt(t)
		return &RateLimitedError{RetryAfter: d}
	}
	return sleep(ctx, d)
}

// after is called with every answer: it pauses the account when the answer
// says to wait, and returns the *RateLimitedError the request then fails
// with (nil: the answer is not about the rate).
func (a *account) after(status int, h http.Header, body []byte) *RateLimitedError {
	t := now()
	wait, spent := rateLimitHeaders(h, t)
	limited := status == http.StatusTooManyRequests ||
		(status == http.StatusServiceUnavailable || status == http.StatusForbidden) && h.Get("Retry-After") != "" ||
		status == http.StatusForbidden && spent
	a.mu.Lock()
	defer a.mu.Unlock()
	if !limited {
		if status < 400 {
			a.strikes = 0
		}
		if spent && wait > 0 {
			// The last request the vendor allows for now: the next would
			// be refused, so none is sent until the budget is back.
			a.pause(t, wait)
		}
		return nil
	}
	if wait <= 0 {
		wait = min(rateLimitBackoff<<min(a.strikes, 10), maxRateLimitBackoff)
		a.strikes++
	}
	wait = a.pause(t, wait)
	return &RateLimitedError{RetryAfter: wait, API: &APIError{Status: status, Body: string(body)}}
}

// pause holds the account's requests for wait, at least a second and at
// most MaxRateLimitPause, and returns how long that is.
func (a *account) pause(t time.Time, wait time.Duration) time.Duration {
	wait = min(max(wait, time.Second), MaxRateLimitPause)
	if until := t.Add(wait); until.After(a.until) {
		a.until = until
	}
	return wait
}

// rateLimitHeaders reads what an answer's headers say of the rate: how
// long to wait (Retry-After, in seconds or as a date; else, where none are
// left, the reset time), and whether none are left (X-RateLimit-Remaining
// or RateLimit-Remaining of 0). A reset is seconds from now (the IETF
// draft's RateLimit-Reset, Datadog's X-RateLimit-Reset) or the time in
// Unix seconds (GitHub's, Okta's): a number past a billion is a time.
func rateLimitHeaders(h http.Header, t time.Time) (wait time.Duration, spent bool) {
	for _, name := range []string{"X-RateLimit-Remaining", "RateLimit-Remaining"} {
		if n, ok := headerNumber(h, name); ok && n == 0 {
			spent = true
		}
	}
	if n, ok := headerNumber(h, "Retry-After"); ok {
		return seconds(n), spent
	}
	if at, err := http.ParseTime(strings.TrimSpace(h.Get("Retry-After"))); err == nil {
		return max(at.Sub(t), 0), spent
	}
	if !spent {
		return 0, false
	}
	for _, name := range []string{"X-RateLimit-Reset", "RateLimit-Reset"} {
		n, ok := headerNumber(h, name)
		if !ok {
			continue
		}
		if n > 1e9 {
			// A time: how far off it is, worked out in seconds so that no
			// number a header holds is too large for the clock.
			n = max(n-float64(t.Unix()), 0)
		}
		return seconds(n), true
	}
	return 0, true
}

// headerNumber is a header's value as a number that is not negative: not
// one that is no number at all (NaN, which strconv reads), nor one past
// what a float holds.
func headerNumber(h http.Header, name string) (float64, bool) {
	v := strings.TrimSpace(h.Get(name))
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0, false
	}
	return n, true
}

// seconds is n seconds, bounded so that no header overflows a Duration.
func seconds(n float64) time.Duration {
	return time.Duration(min(n, MaxRateLimitPause.Seconds()*2) * float64(time.Second))
}
