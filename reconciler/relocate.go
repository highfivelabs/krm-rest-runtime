// SPDX-License-Identifier: Apache-2.0

package reconciler

// Moving a resource from one cluster's object to another's without
// touching it (docs/relocation.md):
//
//  1. Fence the source: krm.hfl.dev/reconcile-policy: pause. Its
//     controller sends nothing from then on.
//  2. Release it: krm.hfl.dev/deletion-policy: abandon, then delete the
//     object. No delete is sent.
//  3. Adopt it on the destination, observed first: the same spec with
//     krm.hfl.dev/adopt-id (the source's status.id), its status.appliedHash
//     as krm.hfl.dev/adopt-applied-hash, and reconcile-policy: observe.
//     The resource is read, never written; status.drift lists each spec
//     field the API holds differently, status.unverifiable each one a read
//     cannot show (write-only), and Ready is True only when both are empty.
//  4. Manage it: remove the reconcile-policy annotation. With no drift,
//     nothing is written.
//
// A rollback is the same steps the other way.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// The values of krm.hfl.dev/reconcile-policy.
const (
	PolicyManage  = "manage"
	PolicyObserve = "observe"
	PolicyPause   = "pause"
)

// Status fields an observed object reports.
const (
	// DriftStatus lists the spec's fields the API holds differently.
	DriftStatus = "drift"
	// UnverifiableStatus lists the spec's fields a read cannot show
	// (write-only), which only adopt-applied-hash can vouch for.
	UnverifiableStatus = "unverifiable"
)

// ReconcilePolicyOf is the object's reconcile policy: PolicyManage unless
// it names observe or pause. An unknown value manages, as none does: the
// annotation only ever takes rights away, so a typo cannot release or
// pause a resource by surprise, and every value is in the docs.
func ReconcilePolicyOf(obj *unstructured.Unstructured) string {
	switch p := obj.GetAnnotations()[AnnReconcilePolicy]; p {
	case PolicyObserve, PolicyPause:
		return p
	}
	return PolicyManage
}

// lastApplied is the hash of what was last written for the object: its
// status.appliedHash, else, before its first write, the adopt-applied-hash
// it was given.
func lastApplied(obj *unstructured.Unstructured) string {
	if h, _, _ := unstructured.NestedString(obj.Object, "status", "appliedHash"); h != "" {
		return h
	}
	return obj.GetAnnotations()[AnnAdoptAppliedHash]
}

type adoptingKey struct{}

// withAdopting marks ctx when the object is taking a resource over by
// krm.hfl.dev/adopt-id (it has no status.id of its own yet).
func withAdopting(ctx context.Context, obj *unstructured.Unstructured) context.Context {
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	if id != "" || obj.GetAnnotations()[AnnAdoptID] == "" {
		return ctx
	}
	return context.WithValue(ctx, adoptingKey{}, true)
}

func adopting(ctx context.Context) bool {
	v, _ := ctx.Value(adoptingKey{}).(bool)
	return v
}

// paused records that the object is fenced: no call of any kind is made,
// and the rest of its status (its Ready condition, its ID) is left as the
// last reconcile wrote it.
func (r *Reconciler) paused(ctx context.Context, obj *unstructured.Unstructured) (ctrl.Result, error) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	conds, _ := status["conditions"].([]any)
	kept := make([]any, 0, len(conds)+1)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m != nil && m["type"] == "Paused" {
			if m["status"] == string(metav1.ConditionTrue) {
				return ctrl.Result{}, nil // recorded already: nothing to write
			}
			continue
		}
		kept = append(kept, c)
	}
	p := condition("Paused", metav1.ConditionTrue, "ReconcilePolicyPause",
		AnnReconcilePolicy+" is pause: nothing is read or written until it is removed")
	status["conditions"] = append(kept, p)
	return ctrl.Result{}, r.writeStatus(ctx, obj, status)
}

// errObserveUnsupported: the kind has no single read an observed object
// can be compared with.
var errObserveUnsupported = errors.New("this kind cannot be observed: it has no read that answers the whole resource")

// observe reads the resource and reports how the spec differs from it,
// writing nothing.
func (r *Reconciler) observe(ctx context.Context, api *rest.Client, obj *unstructured.Unstructured, params map[string]string, spec, resolved map[string]any) (ctrl.Result, error) {
	k := r.Kind
	body, err := r.body(ctx, obj, spec)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	hash := bodyHash(body)
	vouched := hash == lastApplied(obj) // what was last written is this spec
	// The state a kind's own calls set is not compared here.
	var stateField []string
	if st := k.State; st != nil {
		if _, ok := body[st.Field]; ok && !vouched {
			stateField = []string{st.Field}
		}
		body = descriptor.WithoutFields(body, []string{st.Field})
	}
	var obs map[string]any
	switch {
	case k.Unread != "":
		// Nothing can be read: only the hash vouches for it.
		if !vouched {
			return r.observed(ctx, obj, params, nil, nil, sortedFields(body))
		}
		return r.observed(ctx, obj, params, applied(obj), nil, nil)
	case k.Element != nil, k.Shape == descriptor.Assoc, k.Shape == descriptor.SetShape, k.SQL != nil:
		return r.fail(ctx, obj, "ObserveUnsupported", errObserveUnsupported, params)
	}
	if k.Shape == descriptor.CRUD && params[k.ID.Param] == "" {
		var id string
		switch {
		case k.Adopt != nil:
			id, err = r.adopt(ctx, api, params, body)
		case k.ID.Find != nil:
			id, err = r.found(ctx, api, params, body)
		default:
			err = fmt.Errorf("an observed %s needs %s (or status.id) to know which resource to read", k.Kind, AnnAdoptID)
		}
		if err == nil && id == "" {
			err = fmt.Errorf("no %s in the API matches the spec", k.Kind)
		}
		if err != nil {
			return r.fail(ctx, obj, "NotFound", err, params)
		}
		params[k.ID.Param] = id
	}
	readPath, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, params)
	}
	var resp any
	if k.Shape == descriptor.CRUD {
		resp, err = r.readRecheck(ctx, api, readPath, params)
	} else {
		resp, err = r.read(ctx, api, readPath, params)
	}
	if errors.Is(err, rest.ErrNotFound) {
		return r.fail(ctx, obj, "NotFound", fmt.Errorf("read %s: %w", readPath, err), params)
	}
	if err != nil {
		return r.fail(ctx, obj, "ReadFailed", fmt.Errorf("read: %w", err), params)
	}
	obs = r.unwrap(resp)
	norm, skip := r.normalize(body, obs), r.skip(obs)
	var drift, unseen []string
	for _, f := range sortedFields(body) {
		if d := Drift(map[string]any{f: body[f]}, norm, skip); d != "" {
			drift = append(drift, d)
		}
	}
	if !vouched {
		unseen = append(r.unseenFields(body, obs), stateField...)
	}
	if resolved != nil {
		if st, _ := obj.Object["status"].(map[string]any); st == nil {
			obj.Object["status"] = map[string]any{}
		}
		if err := unstructured.SetNestedMap(obj.Object, resolved, "status", "resolvedRefs"); err != nil {
			return ctrl.Result{}, err
		}
	}
	return r.observed(ctx, obj, params, obs, drift, unseen)
}

// observed writes an observed object's status: Ready only when the API
// holds what the spec says, every field of it shown or vouched for.
func (r *Reconciler) observed(ctx context.Context, obj *unstructured.Unstructured, params map[string]string, obs map[string]any, drift, unseen []string) (ctrl.Result, error) {
	status := map[string]any{}
	if old, _, _ := unstructured.NestedMap(obj.Object, "status"); old != nil {
		for _, f := range []string{"appliedHash", "resolvedRefs", RotationStatus} {
			if v, ok := old[f]; ok {
				status[f] = v // what the last write left, kept for when it manages again
			}
		}
	}
	if r.Kind.ID != nil && params[r.Kind.ID.Param] != "" {
		status["id"] = params[r.Kind.ID.Param]
	}
	if obs != nil {
		kept := map[string]any{}
		for f, v := range obs {
			if !r.Kind.IsWriteOnly(f) {
				kept[f] = v
			}
		}
		status["atProvider"] = descriptor.WithoutFields(kept, r.Kind.SecretOutputs)
	}
	status[DriftStatus] = toAny(drift)
	status[UnverifiableStatus] = toAny(unseen)
	status["observedGeneration"] = obj.GetGeneration()
	cond := condition("Ready", metav1.ConditionTrue, "Observed", "")
	switch {
	case len(drift) > 0:
		cond = condition("Ready", metav1.ConditionFalse, "Drifted",
			StatusMessage("the API holds these spec fields differently: spec."+strings.Join(drift, ", spec.")))
	case len(unseen) > 0:
		cond = condition("Ready", metav1.ConditionFalse, "Unverifiable",
			StatusMessage("a read cannot show these spec fields, and no "+AnnAdoptAppliedHash+" vouches for them: spec."+strings.Join(unseen, ", spec.")))
	}
	status["conditions"] = []any{cond}
	if err := r.writeStatus(ctx, obj, status); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: resyncAfter()}, nil
}

// unseenFields are the body's fields a read cannot confirm: write-only
// ones, and, for a kind whose reads are undescribed, those it did not
// return.
func (r *Reconciler) unseenFields(body, obs map[string]any) []string {
	var out []string
	for _, w := range r.Kind.WriteOnly {
		if descriptor.Dig(body, strings.ReplaceAll(w, ".", "/")) != nil {
			out = append(out, w)
		}
	}
	if r.Kind.CompareReturnedOnly {
		for f := range body {
			if _, ok := obs[f]; !ok && !r.Kind.IsWriteOnly(f) {
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

func toAny(s []string) []any {
	out := make([]any, 0, len(s))
	for _, v := range s {
		out = append(out, v)
	}
	return out
}
