// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock replaces the package's clock: sleeping moves it on.
type fakeClock struct {
	mu    sync.Mutex
	t     time.Time
	slept []time.Duration
}

func useFakeClock(t *testing.T) *fakeClock {
	t.Helper()
	fc := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	oldNow, oldSleep := now, sleep
	now = func() time.Time {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		return fc.t
	}
	sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.slept = append(fc.slept, d)
		fc.t = fc.t.Add(d)
		return nil
	}
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return fc
}

func (fc *fakeClock) advance(d time.Duration) {
	fc.mu.Lock()
	fc.t = fc.t.Add(d)
	fc.mu.Unlock()
}

func (fc *fakeClock) now() time.Time {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.t
}

func TestRateLimitHeaders(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name  string
		h     map[string]string
		wait  time.Duration
		spent bool
	}{
		{"none", nil, 0, false},
		{"seconds", map[string]string{"Retry-After": "30"}, 30 * time.Second, false},
		{"fraction", map[string]string{"Retry-After": "1.5"}, 1500 * time.Millisecond, false},
		{"date", map[string]string{"Retry-After": at.Add(90 * time.Second).UTC().Format(http.TimeFormat)}, 90 * time.Second, false},
		{"a date gone by", map[string]string{"Retry-After": at.Add(-time.Hour).UTC().Format(http.TimeFormat)}, 0, false},
		{"not a wait", map[string]string{"Retry-After": "soon"}, 0, false},
		{"negative", map[string]string{"Retry-After": "-5"}, 0, false},
		{"huge", map[string]string{"Retry-After": "1e300"}, 2 * time.Hour, false},
		{"some left", map[string]string{"X-RateLimit-Remaining": "12", "X-RateLimit-Reset": "60"}, 0, false},
		{"GitHub: reset is a time", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(at.Add(10*time.Minute).Unix(), 10)}, 10 * time.Minute, true},
		{"Datadog: reset is seconds", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "7"}, 7 * time.Second, true},
		{"IETF draft", map[string]string{"RateLimit-Remaining": "0", "RateLimit-Reset": "20"}, 20 * time.Second, true},
		{"Retry-After before the reset", map[string]string{"Retry-After": "3", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "60"}, 3 * time.Second, true},
		{"none left, no reset", map[string]string{"X-RateLimit-Remaining": "0"}, 0, true},
		// What strconv reads as a float but is no wait: converting NaN to a
		// Duration gives the lowest one on amd64, and 0 on arm64.
		{"a reset that is no number", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "NaN"}, 0, true},
		{"a wait that is no number", map[string]string{"Retry-After": "NaN"}, 0, false},
		{"an endless wait", map[string]string{"Retry-After": "Inf"}, 0, false},
		{"none left that is no number", map[string]string{"X-RateLimit-Remaining": "NaN", "X-RateLimit-Reset": "60"}, 0, false},
		{"a reset far past the clock", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1e300"}, 2 * time.Hour, true},
		{"a reset time gone by", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1700000000"}, 0, true},
	} {
		h := http.Header{}
		for k, v := range c.h {
			h.Set(k, v)
		}
		if wait, spent := rateLimitHeaders(h, at); wait != c.wait || spent != c.spent {
			t.Errorf("%s: %s, %v; want %s, %v", c.name, wait, spent, c.wait, c.spent)
		}
	}
}

// limitedServer answers 429 with headers while limited is set, and counts
// what it is sent.
func limitedServer(t *testing.T, status int, headers map[string]string) (srv *httptest.Server, limited *atomic.Bool, hits *atomic.Int64) {
	t.Helper()
	limited, hits = &atomic.Bool{}, &atomic.Int64{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if limited.Load() {
			for k, v := range headers {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"slow down"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, limited, hits
}

// A 429 with Retry-After is a *RateLimitedError that says how long to
// wait, and pauses the account: no request is sent to it until then, by
// any Client of the same account, and another account's are.
func TestRetryAfterPausesTheAccount(t *testing.T) {
	fc := useFakeClock(t)
	srv, limited, hits := limitedServer(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "300"})
	v := &Vendor{Name: t.Name()}
	creds := map[string]string{"token": "a"}
	ctx := context.Background()

	limited.Store(true)
	_, err := New(v, srv.URL, creds).Do(ctx, http.MethodGet, "/x", nil)
	var rl *RateLimitedError
	if !errors.As(err, &rl) || rl.RetryAfter != 300*time.Second || rl.API == nil || rl.API.Status != 429 {
		t.Fatalf("429: %v (%+v), want a RateLimitedError of 300s", err, rl)
	}
	var api *APIError
	if !errors.As(err, &api) || api.Status != 429 {
		t.Errorf("429: %v is not found as an *APIError", err)
	}
	limited.Store(false)

	// A new Client of the same account, as each reconcile makes: held.
	fc.advance(10 * time.Second)
	_, err = New(v, srv.URL, map[string]string{"token": "a"}).Do(ctx, http.MethodGet, "/y", nil)
	if !errors.As(err, &rl) || rl.RetryAfter != 290*time.Second || rl.API != nil {
		t.Errorf("while paused: %v (%+v), want not sent, retry in 290s", err, rl)
	}
	if hits.Load() != 1 {
		t.Errorf("%d requests sent, want 1: none while paused", hits.Load())
	}
	// Another account of the same vendor is not held.
	if _, err := New(v, srv.URL, map[string]string{"token": "b"}).Do(ctx, http.MethodGet, "/x", nil); err != nil {
		t.Errorf("another account: %v", err)
	}
	// Near its end the pause is waited out, not failed: here 20s of it.
	fc.advance(270 * time.Second)
	before := fc.now()
	if _, err := New(v, srv.URL, creds).Do(ctx, http.MethodGet, "/x", nil); err != nil {
		t.Errorf("near the pause's end: %v", err)
	}
	if got := fc.now().Sub(before); got != 20*time.Second {
		t.Errorf("waited %s for the pause to end, want 20s", got)
	}
	// And after it requests go at once.
	if _, err := New(v, srv.URL, creds).Do(ctx, http.MethodGet, "/x", nil); err != nil {
		t.Errorf("after the pause: %v", err)
	}
	if hits.Load() != 4 {
		t.Errorf("%d requests sent, want 4", hits.Load())
	}
	// A canceled context ends the wait for a pause.
	limited.Store(true)
	_, _ = New(v, srv.URL, creds).Do(ctx, http.MethodGet, "/x", nil)
	fc.advance(290 * time.Second)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := New(v, srv.URL, creds).Do(canceled, http.MethodGet, "/x", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled while paused: %v", err)
	}
}

// Which answers are about the rate.
func TestWhichAnswersAreRateLimits(t *testing.T) {
	reset := strconv.FormatInt(time.Unix(1_800_000_000, 0).Add(5*time.Minute).Unix(), 10)
	for _, c := range []struct {
		name    string
		status  int
		headers map[string]string
		wait    time.Duration // 0: not a rate limit
	}{
		{"429 that names no wait", 429, nil, rateLimitBackoff},
		{"503 with Retry-After", 503, map[string]string{"Retry-After": "12"}, 12 * time.Second},
		{"503 without", 503, nil, 0},
		{"GitHub's 403 with none left", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, 5 * time.Minute},
		{"GitHub's secondary limit", 403, map[string]string{"Retry-After": "60"}, time.Minute},
		{"a 403 that is a 403", 403, map[string]string{"X-RateLimit-Remaining": "4999"}, 0},
		{"a wait past the cap", 429, map[string]string{"Retry-After": "86400"}, MaxRateLimitPause},
		{"a wait of nothing is no wait named", 429, map[string]string{"Retry-After": "0"}, rateLimitBackoff},
	} {
		t.Run(c.name, func(t *testing.T) {
			useFakeClock(t)
			srv, limited, _ := limitedServer(t, c.status, c.headers)
			limited.Store(true)
			_, err := New(&Vendor{Name: t.Name()}, srv.URL, nil).Do(context.Background(), http.MethodGet, "/x", nil)
			var rl *RateLimitedError
			if !errors.As(err, &rl) {
				rl = &RateLimitedError{}
			}
			var api *APIError
			if rl.RetryAfter != c.wait || !errors.As(err, &api) || api.Status != c.status {
				t.Errorf("%v: retry in %s, want %s and the answer's status", err, rl.RetryAfter, c.wait)
			}
		})
	}
}

// 429s in a row that name no wait back off further each time, and a good
// answer starts over.
func TestRateLimitBackoffGrows(t *testing.T) {
	fc := useFakeClock(t)
	srv, limited, _ := limitedServer(t, http.StatusTooManyRequests, nil)
	c := New(&Vendor{Name: t.Name()}, srv.URL, nil)
	limited.Store(true)
	var waits []time.Duration
	for range 8 {
		_, err := c.Do(context.Background(), http.MethodGet, "/x", nil)
		var rl *RateLimitedError
		if !errors.As(err, &rl) || rl.API == nil {
			t.Fatalf("%v, want the vendor's 429", err)
		}
		waits = append(waits, rl.RetryAfter)
		fc.advance(rl.RetryAfter)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits %v, want %v", waits, want)
		}
	}
	limited.Store(false)
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
		t.Fatal(err)
	}
	limited.Store(true)
	_, err := c.Do(context.Background(), http.MethodGet, "/x", nil)
	var rl *RateLimitedError
	if !errors.As(err, &rl) || rl.RetryAfter != rateLimitBackoff {
		t.Errorf("after a good answer: %v, want the first backoff again", err)
	}
}

// A good answer that says none are left pauses the account until the
// reset, before the vendor has to refuse anything.
func TestSpentBudgetPausesBeforeARefusal(t *testing.T) {
	fc := useFakeClock(t)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "45")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := New(&Vendor{Name: t.Name()}, srv.URL, nil)
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
		t.Fatalf("the last request allowed: %v", err)
	}
	_, err := c.Do(context.Background(), http.MethodGet, "/x", nil)
	var rl *RateLimitedError
	if !errors.As(err, &rl) || rl.RetryAfter != 45*time.Second || rl.API != nil || hits != 1 {
		t.Errorf("the next: %v, %d sent; want not sent, retry in 45s", err, hits)
	}
	// Within MaxThrottleWait of the reset, the next waits for it.
	fc.advance(20 * time.Second)
	if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil || hits != 2 || len(fc.slept) != 1 || fc.slept[0] != 25*time.Second {
		t.Errorf("near the reset: %v, %d sent, slept %v; want sent after 25s", err, hits, fc.slept)
	}
}

// With a QPS, requests to one account are spread out, whichever Client
// sends them; a wait longer than MaxThrottleWait is an error instead.
func TestTokenBucket(t *testing.T) {
	fc := useFakeClock(t)
	srv, _, hits := limitedServer(t, 0, nil)
	v := &Vendor{Name: t.Name()}
	p := Policy{QPS: 2, Burst: 3}
	start := fc.now()
	for range 9 {
		c := New(v, srv.URL, nil)
		c.Policy = p
		if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
			t.Fatal(err)
		}
	}
	// 3 at once, then 6 more at 2 a second.
	if got := fc.now().Sub(start); got != 3*time.Second {
		t.Errorf("9 requests took %s, want 3s", got)
	}
	if hits.Load() != 9 {
		t.Errorf("%d requests sent, want 9", hits.Load())
	}

	// A canceled context ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := New(v, srv.URL, nil)
	c.Policy = p
	if _, err := c.Do(ctx, http.MethodGet, "/x", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}

	// A bucket so spent that the wait is past MaxThrottleWait: not sent,
	// and the reservation given back.
	slow := Policy{QPS: 0.01, Burst: 1}
	w := &Vendor{Name: t.Name() + "-slow"}
	for i, wantErr := range []bool{false, true, true} {
		c := New(w, srv.URL, nil)
		c.Policy = slow
		_, err := c.Do(context.Background(), http.MethodGet, "/x", nil)
		var rl *RateLimitedError
		if wantErr != errors.As(err, &rl) || wantErr && (rl.RetryAfter != 100*time.Second || rl.API != nil) {
			t.Errorf("request %d: %v, want held %v for 100s", i, err, wantErr)
		}
	}
}

// With no QPS (the library's default) nothing waits.
func TestNoQPSNoWait(t *testing.T) {
	fc := useFakeClock(t)
	srv, _, _ := limitedServer(t, 0, nil)
	c := New(&Vendor{Name: t.Name()}, srv.URL, nil)
	for range 50 {
		if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(fc.slept) != 0 {
		t.Errorf("slept %v", fc.slept)
	}
}

// Accounts are told apart by vendor, base URL and credentials, and idle
// ones are dropped.
func TestAccounts(t *testing.T) {
	fc := useFakeClock(t)
	v, w := &Vendor{Name: t.Name()}, &Vendor{Name: t.Name() + "2"}
	a := New(v, "https://api.example.com", map[string]string{"id": "x", "secret": "y"}).accountOf()
	for name, c := range map[string]*Client{
		"other vendor":      New(w, "https://api.example.com", map[string]string{"id": "x", "secret": "y"}),
		"other base URL":    New(v, "https://eu.example.com", map[string]string{"id": "x", "secret": "y"}),
		"other secret":      New(v, "https://api.example.com", map[string]string{"id": "x", "secret": "z"}),
		"keys run together": New(v, "https://api.example.com", map[string]string{"id": "x=1:s", "secret": "y"}),
		"no credentials":    New(v, "https://api.example.com", nil),
	} {
		if c.accountOf() == a {
			t.Errorf("%s: the same account", name)
		}
	}
	same := New(v, "https://api.example.com/", map[string]string{"secret": "y", "id": "x"})
	for _, call := range []string{"first", "second"} { // the second is the Client's own, kept
		if same.accountOf() != a {
			t.Errorf("the same vendor, base URL and credentials, %s call: another account", call)
		}
	}
	accountsMu.Lock()
	before := len(accounts)
	accountsMu.Unlock()
	fc.advance(2 * accountIdle)
	New(v, "https://new.example.com", nil).accountOf()
	accountsMu.Lock()
	after := len(accounts)
	accountsMu.Unlock()
	if after >= before {
		t.Errorf("%d accounts after the idle ones should have gone, %d before", after, before)
	}
}

// Many controllers at once: one account, counted right (run with -race).
func TestAccountIsSharedSafely(t *testing.T) {
	srv, _, hits := limitedServer(t, 0, nil)
	v := &Vendor{Name: t.Name()}
	p := Policy{QPS: 10000, Burst: 10000}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				c := New(v, srv.URL, map[string]string{"token": "a"})
				c.Policy = p
				if _, err := c.Do(context.Background(), http.MethodGet, "/x", nil); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 200 {
		t.Errorf("%d requests, want 200", hits.Load())
	}
}
