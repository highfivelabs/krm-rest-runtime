// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import "testing"

// When reads the resource as read, or the spec for a spec.<field>.
func TestOpMatches(t *testing.T) {
	op := &Op{When: map[string]string{"status": "ACTIVE", "spec.backups": "true"}}
	cur := map[string]any{"status": "active"}
	if !op.Matches(cur, map[string]any{"backups": true}) {
		t.Fatal("active, backups asked for: want a match")
	}
	if op.Matches(cur, map[string]any{"backups": false}) {
		t.Fatal("backups not asked for: want no match")
	}
	if op.Matches(map[string]any{"status": "off"}, map[string]any{"backups": true}) {
		t.Fatal("off: want no match")
	}
	if !(&Op{}).Matches(nil, nil) {
		t.Fatal("no when: always made")
	}
}
