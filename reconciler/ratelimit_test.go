// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"testing"
	"time"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// A rate-limited request is tried again when the vendor says, and a
// little after: not at once with backoff, and not a whole Resync later.
func TestRateLimitedWaitsAsTold(t *testing.T) {
	r := &Reconciler{}
	for _, wait := range []time.Duration{0, 30 * time.Second, 10 * time.Minute} {
		for _, cause := range []error{
			&rest.RateLimitedError{RetryAfter: wait, API: &rest.APIError{Status: 429}},
			&rest.RateLimitedError{RetryAfter: wait, API: &rest.APIError{Status: 403}},
			fmt.Errorf("GET /x: %w", &rest.RateLimitedError{RetryAfter: wait}),
		} {
			res, err := r.failResult(cause)
			if lo, hi := wait+time.Second, wait+wait/10+2*time.Second; err != nil || res.RequeueAfter < lo || res.RequeueAfter > hi {
				t.Errorf("failResult(%v) = %+v, %v; want requeue after %s to %s", cause, res, err, lo, hi)
			}
		}
	}
	// A 429 that is only an APIError (a vendor's own call) is as before.
	if res, err := r.failResult(&rest.APIError{Status: 429}); err == nil || res.RequeueAfter != 0 {
		t.Errorf("a plain 429: %+v, %v; want the error, for backoff", res, err)
	}
}

// Resyncs are spread: never sooner than Resync, at most ResyncJitter later.
func TestResyncJitter(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 200 {
		d := resyncAfter()
		if d < Resync || d > Resync+time.Duration(float64(Resync)*ResyncJitter) {
			t.Fatalf("resyncAfter() = %s", d)
		}
		seen[d] = true
	}
	if len(seen) < 100 {
		t.Errorf("%d distinct resyncs in 200", len(seen))
	}
	old := ResyncJitter
	ResyncJitter = 0
	defer func() { ResyncJitter = old }()
	if d := resyncAfter(); d != Resync {
		t.Errorf("no jitter: %s", d)
	}
}
