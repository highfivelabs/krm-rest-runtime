// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"strings"
	"testing"
)

func TestValidDeployConfig(t *testing.T) {
	ValidDeployConfig(t, "testdata/deploy/good")
	problems, err := DeployConfigProblems("testdata/deploy/bad")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(problems, "\n")
	for _, want := range []string{"nothing beyond [create get update]", "no memory limit", "divisor must be 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("bad config: no problem %q in:\n%s", want, got)
		}
	}
}
