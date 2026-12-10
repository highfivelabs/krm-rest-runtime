// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package sqlapi

import (
	"strings"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// A name given without its database and schema never equals the full name a
// SHOW answers: the read says so. The same name in any case still matches,
// and another policy is simply not found.
func TestUnqualifiedNameIsRefused(t *testing.T) {
	k := &Kind{Q: &descriptor.SQL{Fields: map[string]descriptor.SQLField{"policy": {Type: "name"}}}}
	rd := descriptor.SQLRead{Match: map[string]string{"policy name": "{policy}"}}
	full := "DB.SCHEMA.MASK_EMAIL"
	res := &Result{Columns: []string{"policy name"}, Rows: [][]*string{{&full}}}
	for _, c := range []struct {
		spec    string
		found   bool
		refused bool
	}{
		{"db.schema.mask_email", true, false},
		{"mask_email", false, true},
		{"schema.mask_email", false, true},
		{"other", false, false},
		{"db.schema.other", false, false},
	} {
		vals := map[string]any{"policy": c.spec}
		_, found := k.match(rd, res, vals)
		err := k.unqualified(rd, res, vals)
		if found != c.found || (err != nil) != c.refused {
			t.Errorf("%s: found %v, err %v", c.spec, found, err)
		}
		if err != nil && !strings.Contains(err.Error(), "fully qualified") {
			t.Errorf("%s: %v", c.spec, err)
		}
	}
}
