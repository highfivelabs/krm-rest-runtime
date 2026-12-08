// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"strings"
	"testing"
)

// A link's IDs are read from a list (a volume's droplet_ids), or from one
// object or null (a reserved IP's droplet), and compared as text.
func TestLinkIDs(t *testing.T) {
	list := &Link{At: "droplet_ids", Field: "droplet_id"}
	obs := map[string]any{"droplet_ids": []any{float64(3164444), float64(3164445)}}
	if !list.Linked(obs, map[string]any{"droplet_id": int64(3164445)}) {
		t.Error("droplet_ids holds 3164445")
	}
	if list.Linked(obs, map[string]any{"droplet_id": 1}) || list.Linked(obs, map[string]any{}) {
		t.Error("not linked: another ID, or none")
	}
	one := &Link{At: "droplet", Key: "id", One: true, Field: "droplet_id"}
	if !one.Linked(map[string]any{"droplet": map[string]any{"id": float64(7)}}, map[string]any{"droplet_id": "7"}) {
		t.Error("droplet.id is 7")
	}
	if one.Linked(map[string]any{"droplet": nil}, map[string]any{"droplet_id": 7}) {
		t.Error("droplet null: not linked")
	}
}

func TestLinkValidate(t *testing.T) {
	base := func() *Kind {
		return &Kind{
			Kind: "VolumeAttachment", Group: "storage.example.hfl.dev", Version: "v1alpha1", Plural: "volumeattachments", Shape: Assoc,
			Params: []Param{{Name: "volume_id", Field: "volume_id"}},
			Create: &Op{Method: "POST", Path: "/v2/volumes/{volume_id}/actions", Request: map[string]any{"type": "attach", "droplet_id": "{droplet_id}"},
				Await: &Await{ID: "action/id", Path: "/v2/actions/{id}", Status: "action/status", Done: []string{"completed"}}},
			Read:   Op{Method: "GET", Path: "/v2/volumes/{volume_id}"},
			Delete: &Op{Method: "POST", Path: "/v2/volumes/{volume_id}/actions", Request: map[string]any{"type": "detach", "droplet_id": "{droplet_id}"}},
			Link:   &Link{At: "droplet_ids", Field: "droplet_id"},
		}
	}
	if err := base().validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, tc := range map[string]struct {
		edit func(k *Kind)
		want string
	}{
		"not assoc":   {func(k *Kind) { k.Shape = Upsert; k.Create.Await = nil; k.Create.Request = nil; k.Delete.Request = nil }, "link is for assoc kinds"},
		"no at":       {func(k *Kind) { k.Link.At = "" }, "link needs at and field"},
		"find":        {func(k *Kind) { k.Read.Find = &Find{List: "volumes"} }, "the read is the parent's own"},
		"param field": {func(k *Kind) { k.Link.Field = "volume_id" }, "fills a path parameter"},
		"bad await":   {func(k *Kind) { k.Delete.Await = &Await{ID: "a", Path: "/a", Status: "s", Done: []string{"d"}} }, "await needs"},
		"await on read": {func(k *Kind) {
			k.Read.Await = &Await{ID: "a", Path: "/a/{id}", Status: "s", Done: []string{"d"}}
		}, "await is for an action's call, or an assoc's create or delete"},
	} {
		k := base()
		tc.edit(k)
		if err := k.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
