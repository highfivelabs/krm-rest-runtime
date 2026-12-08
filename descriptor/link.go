// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"fmt"
	"strings"
)

// Link is how an assoc kind's link is read where the API keeps it on the
// parent it was made on, not as a list of links: DigitalOcean attaches a
// volume by POST /v2/volumes/{volume_id}/actions {"type": "attach",
// "droplet_id": ...} and reads the attachment back as the volume's
// droplet_ids; it assigns a reserved IP by an action too, read back as the
// IP's droplet (an object, or null).
//
// The kind's Read reads the parent; the link exists when the ID the spec
// names (Field) is among those at At. The link's other fields cannot be
// read back: a spec that changed since it was last applied is undone, as
// it was, and made again.
type Link struct {
	// At is where the read's answer (inside the kind's Envelope) holds the
	// linked IDs, as a slash path: a list (droplet_ids), or one value or
	// object, null when nothing is linked (droplet).
	At string `json:"at"`
	// Key is where each element at At holds the ID, as a slash path (id
	// for {"droplet": {"id": 3164444, ...}}); "" means the element is the
	// ID.
	Key string `json:"key,omitempty"`
	// One: At holds one link at most, a value or an object (a reserved
	// IP's droplet), not a list.
	One bool `json:"one,omitempty"`
	// Field is the spec field (dotted inside objects) holding the ID the
	// link is to.
	Field string `json:"field"`
}

// IDs are the linked IDs in obs, a read's answer (unwrapped), as text.
func (l *Link) IDs(obs map[string]any) []string {
	at := Dig(obs, l.At)
	var elems []any
	switch v := at.(type) {
	case nil:
	case []any:
		elems = v
	default:
		elems = []any{v}
	}
	var out []string
	for _, e := range elems {
		if l.Key != "" {
			e = Dig(e, l.Key)
		}
		if e != nil && Text(e) != "" {
			out = append(out, Text(e))
		}
	}
	return out
}

// Linked reports whether obs, a read's answer, holds the link body asks for.
func (l *Link) Linked(obs, body map[string]any) bool {
	want := Dig(body, strings.ReplaceAll(l.Field, ".", "/"))
	if want == nil {
		return false
	}
	for _, id := range l.IDs(obs) {
		if id == Text(want) {
			return true
		}
	}
	return false
}

func (k *Kind) validateLink() error {
	l := k.Link
	if l == nil {
		return nil
	}
	switch {
	case k.Shape != Assoc:
		return fmt.Errorf("link is for assoc kinds")
	case l.At == "" || l.Field == "":
		return fmt.Errorf("link needs at and field")
	case k.Read.Find != nil || k.Read.Raw != "" || k.Read.GraphQL != nil || k.SQL != nil:
		return fmt.Errorf("link: the read is the parent's own: no find, raw, GraphQL or SQL")
	}
	for _, p := range k.Params {
		if p.Field == l.Field && !p.InBody {
			return fmt.Errorf("link: %s fills a path parameter", l.Field)
		}
	}
	return nil
}

// assocOp reports whether op is an assoc kind's create or delete: calls
// that may build their request (Request) and await an operation (Await),
// as an action's calls do.
func (k *Kind) assocOp(op *Op) bool {
	return k.Shape == Assoc && op != nil && (op == k.Create || op == k.Delete)
}
