// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"slices"
	"sort"
	"strings"
)

// AddressFields are the spec fields that say which vendor resource an
// object is: those filling a path parameter, and those filling a {field}
// template in a query parameter or header of the calls that read or delete
// it. Once the resource exists they cannot change: the reconciler goes on
// using the ones it recorded (status.address), and the generated CRD
// refuses the edit. A param marked movable is left out.
//
// A body field an assoc or element names itself by is not one: a change to
// it takes what was applied out first. Nor is any field of an SQL kind,
// which has checks of its own. gen/krmgen.py's address_fields makes the
// same list, and kindtest.Addresses holds the two together.
func (k *Kind) AddressFields() []string {
	if k.SQL != nil {
		return nil
	}
	movable := map[string]bool{}
	var out []string
	add := func(f string) {
		if f != "" && !movable[f] && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	for _, p := range k.Params {
		if p.Movable {
			movable[p.Field] = true
		}
		add(p.Field)
	}
	var ops []*Op
	switch {
	case k.Shape == Assoc: // the link's own fields are in its other calls
	case k.Unread != "":
		ops = []*Op{k.Update, k.Delete}
	default:
		ops = []*Op{&k.Read}
		if k.Shape != SetShape && k.Element == nil {
			ops = append(ops, k.Delete)
			for i := range k.BeforeDelete {
				ops = append(ops, &k.BeforeDelete[i])
			}
		}
	}
	for _, op := range ops {
		if op == nil {
			continue
		}
		for _, v := range op.templates() {
			if IsCurrent(v) {
				continue
			}
			for _, ref := range Placeholders(v) {
				if strings.Contains(ref, "[]") || k.IsParam(ref) {
					continue
				}
				for _, f := range strings.Split(ref, "|") {
					add(f)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}
