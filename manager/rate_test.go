// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

func TestRate(t *testing.T) {
	plain := &rest.Vendor{Name: "v"}
	own := &rest.Vendor{Name: "w", RateLimit: rest.RateLimit{QPS: 1.2, Burst: 30}}
	ownQPS := &rest.Vendor{Name: "x", RateLimit: rest.RateLimit{QPS: 2.5}}
	for _, c := range []struct {
		name      string
		v         *rest.Vendor
		qps       float64
		burst     int
		wantQPS   float64
		wantBurst int
	}{
		{"the default", plain, 0, 0, rest.DefaultQPS, rest.DefaultBurst},
		{"no vendor", nil, 0, 0, rest.DefaultQPS, rest.DefaultBurst},
		{"the vendor's own", own, 0, 0, 1.2, 30},
		{"the vendor's rate, no burst", ownQPS, 0, 0, 2.5, 3},
		{"a flag over the vendor's", own, 5, 0, 5, 5},
		{"both flags", own, 5, 50, 5, 50},
		{"only the burst flag", own, 0, 7, 1.2, 7},
		{"only the burst flag, default rate", plain, 0, 7, rest.DefaultQPS, 7},
		{"no limit", own, -1, 9, 0, 0},
	} {
		if qps, burst := Rate(c.v, c.qps, c.burst); qps != c.wantQPS || burst != c.wantBurst {
			t.Errorf("%s: Rate = %v, %d; want %v, %d", c.name, qps, burst, c.wantQPS, c.wantBurst)
		}
	}
}
