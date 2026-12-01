// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// A condition's message holds at most MaxStatusMessage bytes of an error's
// text, cut on a character boundary.
func TestStatusMessageIsBounded(t *testing.T) {
	if got := StatusMessage("short"); got != "short" {
		t.Errorf("short: %q", got)
	}
	long := strings.Repeat("é", MaxStatusMessage) // two bytes each
	got := StatusMessage(long)
	if len(got) > MaxStatusMessage+len("…") || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("long: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	c := condition("Ready", "False", "CreateFailed", strings.Repeat("x", 10*MaxStatusMessage))
	if m := c["message"].(string); len(m) > MaxStatusMessage+len("…") {
		t.Errorf("condition message: %d bytes", len(m))
	}
}

// A request the endpoint policy refuses waits for the next resync, as a
// 4xx does: only a change to the Connection helps.
func TestEndpointPolicyFailureWaits(t *testing.T) {
	r := &Reconciler{}
	res, err := r.failResult(fmt.Errorf("creating: %w: 10.0.0.1 is not a public address", rest.ErrEndpointPolicy))
	if err != nil || res.RequeueAfter != Resync {
		t.Errorf("failResult = %+v, %v; want requeue after %s", res, err, Resync)
	}
}
