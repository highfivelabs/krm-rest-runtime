// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

// The fields that say which vendor resource an object is
// (descriptor.Kind.AddressFields) do not change once it exists. What they
// were when it was made is kept in status.address, every later call uses
// that, and Ready says so while the spec names something else. The
// generated CRD refuses the edit too; this holds for objects and CRDs that
// are older than that rule.

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

const (
	// AddressStatus is status.address: {<spec field>: <value>}, "" for one
	// the resource was made without.
	AddressStatus = "address"
	// AddressChangedReason is Ready's reason while the spec names another
	// resource than the object is.
	AddressChangedReason = "AddressChanged"
)

// address is one reconcile's view of an object's address.
type address struct {
	recorded map[string]string // status.address
	now      map[string]string // what this reconcile's calls use
	id       string            // status.id as read
	note     string            // what the spec changed, and how to go back
	read     bool              // the calls matched a resource: record now
}

type addressKey struct{}

func addressFrom(ctx context.Context) *address {
	a, _ := ctx.Value(addressKey{}).(*address)
	return a
}

// useAddress puts the recorded address back into spec, which is a copy of
// the object's, wherever the two differ.
func (r *Reconciler) useAddress(ctx context.Context, obj *unstructured.Unstructured, spec map[string]any) (context.Context, error) {
	fields := r.Kind.AddressFields()
	if len(fields) == 0 {
		return ctx, nil
	}
	a := &address{now: map[string]string{}}
	a.recorded, _, _ = unstructured.NestedStringMap(obj.Object, "status", AddressStatus)
	a.id, _, _ = unstructured.NestedString(obj.Object, "status", "id")
	if a.recorded == nil || neverSynced(obj) {
		// Nothing is known to exist, so the spec may still be corrected:
		// a create that was never sent, or was refused, left this behind.
		a.recorded = map[string]string{}
	}
	refs, _, _ := unstructured.NestedMap(spec, FieldRefs)
	var changed, back []string
	for _, f := range fields {
		path := strings.Split(f, ".")
		cur, set, _ := unstructured.NestedFieldNoCopy(spec, path...)
		is := ""
		if set && cur != nil {
			is = descriptor.Text(cur)
		}
		was, ok := a.recorded[f]
		if ok && is != was {
			if was == "" {
				unstructured.RemoveNestedField(spec, path...)
			} else if err := unstructured.SetNestedField(spec, typedLike(cur, was), path...); err != nil {
				return ctx, fmt.Errorf("spec.%s: %w", f, err)
			}
			says := "is no longer set"
			if set {
				says = fmt.Sprintf("is now %q", descriptor.Text(cur))
			}
			where := "spec." + f
			if _, ref := refs[f]; ref {
				where = "spec.fieldRefs." + f
				says = strings.Replace(says, "is now", "now gives", 1)
			}
			if was == "" {
				changed = append(changed, fmt.Sprintf("%s %s but the resource was made without it", where, says))
				back = append(back, "remove "+where)
			} else {
				changed = append(changed, fmt.Sprintf("%s %s but the resource is at %q", where, says, was))
				back = append(back, fmt.Sprintf("set %s back to %q", where, was))
			}
		}
		if ok {
			a.now[f] = was
		} else {
			a.now[f] = is // "" is kept too: setting it later names another one
		}
	}
	if len(changed) > 0 {
		a.note = fmt.Sprintf("%s: it cannot move, so the recorded value is still used. To go back, %s; or delete this object (which deletes the resource where it is) and create another.",
			strings.Join(changed, "; "), strings.Join(back, " and "))
	}
	return context.WithValue(ctx, addressKey{}, a), nil
}

// typedLike is the recorded text as the type the spec's field has, so that a
// body that carries it (params.inBody) sends a number as a number.
func typedLike(cur any, text string) any {
	switch cur.(type) {
	case int64:
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n
		}
	case float64:
		if n, err := strconv.ParseFloat(text, 64); err == nil {
			return n
		}
	case bool:
		if b, err := strconv.ParseBool(text); err == nil {
			return b
		}
	}
	return text
}

// record puts status.address, and what the spec changed, into a status that
// is about to be written. The address is first taken when a create is about
// to be sent (sending) or when the calls have matched a resource. It is
// dropped when nothing is known to exist: no ID, nothing applied and no
// create noted (AnnCreating). A noted create keeps it also once adopt-id
// answers it, as what it made is where it was sent.
func (a *address) record(obj *unstructured.Unstructured, status map[string]any) {
	if a == nil {
		return
	}
	id, _ := status["id"].(string)
	hash, _ := status["appliedHash"].(string)
	if a.read || id != "" && id != a.id {
		for f, v := range a.now {
			if _, ok := a.recorded[f]; !ok {
				a.recorded[f] = v
			}
		}
	}
	_, noted := obj.GetAnnotations()[AnnCreating]
	switch {
	case id == "" && hash == "" && !noted:
		delete(status, AddressStatus)
		clear(a.recorded)
	case len(a.recorded) > 0:
		status[AddressStatus] = toAnyMap(a.recorded)
	}
	if a.note == "" {
		return
	}
	conds, _ := status["conditions"].([]any)
	for i, c := range conds {
		m, _ := c.(map[string]any)
		if m == nil || m["type"] != "Ready" {
			continue
		}
		if m["status"] == string(metav1.ConditionTrue) {
			conds[i] = condition("Ready", metav1.ConditionFalse, AddressChangedReason, a.note)
		} else if msg, _ := m["message"].(string); !strings.Contains(msg, "it cannot move") {
			m["message"] = StatusMessage(strings.TrimPrefix(msg+"; ", "; ") + a.note)
		}
	}
}

// sending records the address before a create is sent, so that it is the
// one the create used whatever happens to the answer.
func (r *Reconciler) sending(ctx context.Context, obj *unstructured.Unstructured) error {
	a := addressFrom(ctx)
	if a == nil {
		return nil
	}
	maps.Copy(a.recorded, a.now) // now already holds what was recorded before
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	status[AddressStatus] = toAnyMap(a.recorded)
	if err := unstructured.SetNestedMap(obj.Object, status, "status"); err != nil {
		return err
	}
	return r.updateStatus(ctx, obj)
}

func toAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
