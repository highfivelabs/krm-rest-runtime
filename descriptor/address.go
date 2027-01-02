// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// innerTemplate is a {name} or {+name} that holds no brace.
var innerTemplate = regexp.MustCompile(`\{\+?([^{}]+)\}`)

// AddressFields are the spec fields that say which vendor resource an
// object is: those filling a path parameter, and those filling a {field}
// template in a query parameter or header of the read (for an unread kind,
// of its update and delete). A template only a delete takes beside that
// says how to delete, such as a commit message, and may change. Once the
// resource exists they cannot change: the reconciler goes on using the ones
// it recorded (status.address), and the generated CRD refuses the edit. A
// param marked movable is left out.
//
// A param that is a body field too (Param.InBody) is one only where
// something finds the object by it (findsBy): otherwise it is a value the
// kind writes, which the vendor may let a person change.
//
// A body field an assoc or element names itself by is not one: a change to
// it takes what was applied out first. Nor is any field of an SQL kind,
// which has checks of its own. gen/krmgen.py's address_fields makes the
// same list.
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
		// An assoc is found by every field of its spec, and undone
		// with them.
		if !p.InBody || k.Shape == Assoc || k.findsBy(p) {
			add(p.Field)
		}
	}
	var ops []*Op
	switch {
	case k.Shape == Assoc: // the link's own fields are in its other calls
	case k.Unread != "":
		ops = []*Op{k.Update, k.Delete}
	default:
		ops = []*Op{&k.Read}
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

// findsBy says whether the object is found by body field p: p fills a
// template in any part of the descriptor other than the bodies that only
// write (the create's, and the delete's of a kind that can update what it
// made), or is the key the read matches in a list. The update's own body
// counts, as it names what is updated. gen/krmgen.py's finds_by is the same.
func (k *Kind) findsBy(p Param) bool {
	if f := k.Read.Find; f != nil && (f.Param == p.Name || f.Param == p.Field) {
		return true
	}
	// With no update, a delete that sends the spec, or carries the field,
	// names it without a template.
	if d := k.Delete; d != nil && k.Update == nil && (d.SendBody || slices.Contains(d.Carry, p.Field)) {
		return true
	}
	c := *k
	c.Params, c.Sample, c.Terraform = nil, nil, nil // not requests
	if c.Create != nil {
		op := *c.Create
		op.Body, op.Request = nil, nil
		c.Create = &op
	}
	if c.Delete != nil && c.Update != nil {
		op := *c.Delete
		op.Body, op.Request = nil, nil
		c.Delete = &op
	}
	b, err := json.Marshal(c)
	if err != nil {
		return true // unknown: keep the field where it is
	}
	// Not Placeholders, whose pattern takes a JSON object's own brace for
	// the start of one.
	for _, m := range innerTemplate.FindAllStringSubmatch(string(b), -1) {
		for _, n := range strings.Split(m[1], "|") {
			if n == p.Name || n == p.Field {
				return true
			}
		}
	}
	return false
}
