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
//     krm.hfl.dev/adopt-id (the source's status.id), krm.hfl.dev/adopt-state
//     ({"appliedHash": the source's status.appliedHash}), and
//     reconcile-policy: observe.
//     The resource is read, never written; status.drift lists each spec
//     field the API holds differently, status.unverifiable each one a read
//     cannot show (write-only), and Ready is True only when both are empty.
//  4. Manage it: remove the reconcile-policy annotation. With no drift,
//     nothing is written.
//
// A rollback is the same steps the other way.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	// (write-only), which only adopt-state's appliedHash can vouch for.
	UnverifiableStatus = "unverifiable"
)

// ReconcilePolicyOf is the object's reconcile policy: PolicyManage when it
// has none. A value it does not know pauses: a mistake must not write
// (annotationErr says which).
func ReconcilePolicyOf(obj *unstructured.Unstructured) string {
	switch p := obj.GetAnnotations()[AnnReconcilePolicy]; p {
	case "", PolicyManage:
		return PolicyManage
	case PolicyObserve:
		return p
	}
	return PolicyPause
}

// annotationErr says what is wrong with the object's policy annotations,
// if anything. A value the controller does not know ("abandn", "Pause") is
// a mistake, and guessing would be worse: one reading deletes a resource
// or writes to it, the other leaves it behind. So the object is held
// instead, and its status says why.
func annotationErr(obj *unstructured.Unstructured) error {
	ann := obj.GetAnnotations()
	switch v := ann[AnnDeletionPolicy]; v {
	case "", DeletionPolicyAbandon, DeletionPolicyDelete:
	default:
		return fmt.Errorf("%s is %q: it can be %s or %s", AnnDeletionPolicy, v, DeletionPolicyAbandon, DeletionPolicyDelete)
	}
	switch v := ann[AnnReconcilePolicy]; v {
	case "", PolicyManage, PolicyObserve, PolicyPause:
	default:
		return fmt.Errorf("%s is %q: it can be %s, %s or %s", AnnReconcilePolicy, v, PolicyManage, PolicyObserve, PolicyPause)
	}
	if _, err := adoptState(obj); err != nil {
		return err
	}
	return nil
}

// adoptedState is what krm.hfl.dev/adopt-state carries: the status fields
// of the object that managed the resource before, which a read cannot show.
// Fields it does not name are left alone, so a newer mover can carry more.
type adoptedState struct {
	// AppliedHash is the source's status.appliedHash. Where it equals this
	// object's own hash, what was last written is what this spec would
	// write, so fields the API never returns (write-only) need not be
	// written again on adoption.
	AppliedHash string `json:"appliedHash,omitempty"`
	// Rotation is a rotating token's schedule (descriptor.Rotate): the
	// source's status.rotation.expiresAt. With it the adopted token is
	// replaced when the source would have replaced it, not at once. The
	// tokens the source still had to retire are not carried: deleting them
	// would be a write on adoption.
	Rotation *adoptedRotation `json:"rotation,omitempty"`
}

type adoptedRotation struct {
	ExpiresAt string `json:"expiresAt,omitempty"`
}

func adoptState(obj *unstructured.Unstructured) (adoptedState, error) {
	var s adoptedState
	v := obj.GetAnnotations()[AnnAdoptState]
	if v == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return s, fmt.Errorf("%s is not a JSON object of status fields: %w", AnnAdoptState, err)
	}
	return s, nil
}

// AdoptAnnotations are the annotations an object on another cluster needs
// to take over src's resource: adopt-id from its status.id, and
// adopt-state from the status fields a read cannot show. A mover copies
// them with the spec; the reconcile policy is its own choice.
func AdoptAnnotations(src *unstructured.Unstructured) map[string]string {
	ann := map[string]string{}
	if id, _, _ := unstructured.NestedString(src.Object, "status", "id"); id != "" {
		ann[AnnAdoptID] = id
	}
	var s adoptedState
	s.AppliedHash, _, _ = unstructured.NestedString(src.Object, "status", "appliedHash")
	if exp, _, _ := unstructured.NestedString(src.Object, "status", RotationStatus, "expiresAt"); exp != "" {
		s.Rotation = &adoptedRotation{ExpiresAt: exp}
	}
	if s != (adoptedState{}) {
		b, _ := json.Marshal(s)
		ann[AnnAdoptState] = string(b)
	}
	return ann
}

// lastApplied is the hash of what was last written for the object: its
// status.appliedHash, else, before its first write, the appliedHash its
// adopt-state carries.
func lastApplied(obj *unstructured.Unstructured) string {
	if h, _, _ := unstructured.NestedString(obj.Object, "status", "appliedHash"); h != "" {
		return h
	}
	s, _ := adoptState(obj)
	return s.AppliedHash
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

// paused records that the object is fenced, and why: no call of any kind
// is made, and the rest of its status (its Ready condition, its ID) is
// left as the last reconcile wrote it.
func (r *Reconciler) paused(ctx context.Context, obj *unstructured.Unstructured, reason, msg string) (ctrl.Result, error) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	conds, _ := status["conditions"].([]any)
	kept := make([]any, 0, len(conds)+1)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m != nil && m["type"] == "Paused" {
			if m["status"] == string(metav1.ConditionTrue) && m["reason"] == reason && m["message"] == msg {
				if changed, err := r.hide(ctx, obj, status); changed || err != nil {
					return ctrl.Result{}, r.writeStatus(ctx, obj, status) // written before a Secret's value was hidden
				}
				return ctrl.Result{}, nil // recorded already: nothing to write
			}
			continue
		}
		kept = append(kept, c)
	}
	p := condition("Paused", metav1.ConditionTrue, reason, msg)
	status["conditions"] = append(kept, p)
	return ctrl.Result{}, r.writeStatus(ctx, obj, status)
}

// observedBySync reports whether k is observed by running its own sync
// with only its reads sent (observe_shapes.go): an Element, Assoc, Set or
// SQL kind, which has no single read that answers the whole resource.
func observedBySync(k *descriptor.Kind) bool {
	return k.Element != nil || k.Shape == descriptor.Assoc || k.Shape == descriptor.SetShape || k.SQL != nil
}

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
		if r.Kind.ID != nil {
			// Nothing reads it, so nothing confirms an adopt-id.
			params = maps.Clone(params)
			params[k.ID.Param] = statusID(obj, params[k.ID.Param])
		}
		if !vouched {
			return r.observed(ctx, obj, params, nil, nil, sortedFields(body))
		}
		return r.observed(ctx, obj, params, applied(obj), nil, nil)
	case observedBySync(k):
		return r.observeBySync(ctx, api, obj, params, spec, resolved)
	}
	// alike is a match of id.find: read and compared, never recorded, as
	// nothing shows that it is the object's.
	alike := ""
	recorded := params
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
		if k.Adopt == nil {
			alike = id
			params = maps.Clone(params)
		}
		params[k.ID.Param] = id
	}
	readPath, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, recorded)
	}
	var resp any
	if k.Shape == descriptor.CRUD {
		resp, err = r.readRecheck(ctx, api, readPath, params)
	} else {
		resp, err = r.read(ctx, api, readPath, params)
	}
	if errors.Is(err, rest.ErrNotFound) {
		return r.fail(ctx, obj, "NotFound", fmt.Errorf("read %s: %w", readPath, err), recorded)
	}
	if err != nil {
		return r.fail(ctx, obj, "ReadFailed", fmt.Errorf("read: %w", err), recorded)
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
	if alike != "" {
		return r.observed(ctx, obj, recorded, obs, drift, unseen, fmt.Sprintf("compared with %s, which matches the spec and is not recorded as this object's: %s: %q would take it over", alike, AnnAdoptID, alike))
	}
	return r.observed(ctx, obj, recorded, obs, drift, unseen)
}

// observed writes an observed object's status: Ready only when the API
// holds what the spec says, every field of it shown or vouched for.
func (r *Reconciler) observed(ctx context.Context, obj *unstructured.Unstructured, params map[string]string, obs map[string]any, drift, unseen []string, note ...string) (ctrl.Result, error) {
	status := map[string]any{}
	if old, _, _ := unstructured.NestedMap(obj.Object, "status"); old != nil {
		for _, f := range []string{"appliedHash", "resolvedRefs", RotationStatus, AppliedFields, CreatedWith} {
			if v, ok := old[f]; ok {
				status[f] = v // what the last write left, kept for when it manages again
			}
		}
	}
	if r.Kind.ID != nil && params[r.Kind.ID.Param] != "" {
		status["id"] = params[r.Kind.ID.Param]
	}
	if r.Kind.SQL != nil && params[sqlIDKey] != "" {
		status["id"] = params[sqlIDKey]
	}
	if obs != nil {
		kept := map[string]any{}
		for f, v := range obs {
			// As ready keeps it: an assoc's status is the link, which its
			// undo sends whole.
			if !r.Kind.IsWriteOnly(f) || r.Kind.Shape == descriptor.Assoc {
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
	case len(drift) > 0 && observedBySync(r.Kind):
		cond = condition("Ready", metav1.ConditionFalse, "Drifted",
			StatusMessage("the API differs from the spec: managing it would send "+strings.Join(drift, ", ")))
	case len(drift) > 0:
		cond = condition("Ready", metav1.ConditionFalse, "Drifted",
			StatusMessage("the API holds these spec fields differently: spec."+strings.Join(drift, ", spec.")))
	case len(unseen) > 0:
		cond = condition("Ready", metav1.ConditionFalse, "Unverifiable",
			StatusMessage("a read cannot show these spec fields, and no appliedHash in "+AnnAdoptState+" vouches for them: spec."+strings.Join(unseen, ", spec.")))
	}
	if len(note) > 0 {
		cond["message"] = StatusMessage(strings.TrimPrefix(fmt.Sprint(cond["message"])+"; "+note[0], "; "))
	}
	status["conditions"] = []any{cond}
	if a := addressFrom(ctx); a != nil && obs != nil {
		a.read = true
	}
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
