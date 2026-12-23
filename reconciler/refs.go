// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// FieldRefs is the spec field that fills other spec fields from other
// objects in the same namespace:
//
//	fieldRefs:
//	  zoneID: {kind: Zone, name: my-zone}                     # its status.id
//	  workerName: {kind: Worker, name: w, fieldPath: spec.name}
//	  scope.workspace_id: {kind: Workspace, name: ws}         # a nested field
//
// A dotted key fills the field it names inside an object in the spec
// (scope.workspace_id is spec.scope.workspace_id), making the objects on the
// way where they are not set; never a list's item.
// kind names one of the vendor's kinds (apiVersion too, where the name is in
// more than one group: another vendor's or Kubernetes' own is refused);
// fieldPath defaults to status.id. A status field is
// taken only once the object is Ready; a spec field at once. Until every
// reference resolves, nothing is sent and the object reports
// WaitingForReference.
//
// The values used are kept in status.resolvedRefs, so the object can still
// be read and deleted after the one it refers to is gone. Kubernetes does
// not order deletes: deleting the object referred to first leaves this one
// to the vendor's API, which either deletes it with its parent (this one's
// delete then answers 404, which is done) or refuses to delete the parent
// until it is gone (that delete is retried until then).
const FieldRefs = "fieldRefs"

// WaitingForReference is the Ready condition's reason while a fieldRef
// does not resolve yet.
const WaitingForReference = "WaitingForReference"

// waitErr says which reference is not there yet.
type waitErr struct{ msg string }

func (e *waitErr) Error() string { return e.msg }

// refusedErr is a reference to what an object may not take: a kind of
// another group, or a field a Secret fills.
type refusedErr struct{ msg string }

func (e *refusedErr) Error() string { return e.msg }

// KindsByName maps each kind's name to its GVK, for fieldRefs that name a
// kind without its apiVersion. A name in more than one group maps to none.
func KindsByName(f *descriptor.File) map[string]schema.GroupVersionKind {
	out := map[string]schema.GroupVersionKind{}
	dup := map[string]bool{}
	for i := range f.Kinds {
		k := &f.Kinds[i]
		if k.IsDraft() {
			continue // never reconciled: nothing to refer to
		}
		if _, seen := out[k.Kind]; seen {
			dup[k.Kind] = true
		}
		out[k.Kind] = k.GVK()
	}
	for k := range dup {
		delete(out, k)
	}
	return out
}

// resolveRefs fills spec from spec.fieldRefs and returns the values used.
// deleting: a reference that no longer resolves falls back to the value
// last used (status.resolvedRefs), and so does one that is refused, or it is
// left out: a delete needs the ID, and rarely the field.
func (r *Reconciler) resolveRefs(ctx context.Context, obj *unstructured.Unstructured, spec map[string]any, deleting bool) (map[string]any, error) {
	refs, _, _ := unstructured.NestedMap(spec, FieldRefs)
	if len(refs) == 0 {
		return nil, nil
	}
	last, _, _ := unstructured.NestedMap(obj.Object, "status", "resolvedRefs")
	fields := make([]string, 0, len(refs))
	for f := range refs {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	resolved := map[string]any{}
	// Every reference is looked at, also after one that fails: what the
	// status kept of each that is refused has to go. One to mend is
	// reported before one to wait for.
	var failed error
	fail := func(err error) {
		var w *waitErr
		if failed == nil || errors.As(failed, &w) && !errors.As(err, &w) {
			failed = err
		}
	}
	for _, field := range fields {
		path := strings.Split(field, ".")
		switch path[0] {
		case FieldRefs, SecretRefs, "connectionRef", WriteSecretRef:
			fail(fmt.Errorf("fieldRefs.%s: not a field fieldRefs can fill", field))
			continue
		}
		if slices.Contains(path, "") {
			fail(fmt.Errorf("fieldRefs.%s: not a field name", field))
			continue
		}
		if v, set, err := unstructured.NestedFieldNoCopy(spec, path...); err != nil {
			fail(fmt.Errorf("fieldRefs.%s: spec.%s is not an object", field, strings.Join(path[:len(path)-1], ".")))
			continue
		} else if set && v != nil && v != "" {
			fail(fmt.Errorf("spec.%s is set and also in spec.fieldRefs: set one", field))
			continue
		}
		ref, _ := refs[field].(map[string]any)
		v, err := r.resolveRef(ctx, obj.GetNamespace(), field, ref)
		if err != nil {
			if refused := (*refusedErr)(nil); errors.As(err, &refused) {
				hiddenFrom(ctx).refs[field] = true // what the status kept of it goes
			}
			if deleting && last[field] == nil && hiddenFrom(ctx).refs[field] {
				continue
			}
			var w *waitErr
			if !deleting || last[field] == nil || !errors.As(err, &w) && !hiddenFrom(ctx).refs[field] {
				fail(err)
				continue
			}
			v = last[field]
		}
		// spec is a copy (NestedMap), so the objects made on the way stay
		// out of the stored object.
		if err := unstructured.SetNestedField(spec, runtime.DeepCopyJSONValue(v), path...); err != nil {
			return nil, fmt.Errorf("fieldRefs.%s: %w", field, err)
		}
		resolved[field] = v
	}
	if failed != nil {
		return nil, failed
	}
	return resolved, nil
}

func (r *Reconciler) resolveRef(ctx context.Context, ns, field string, ref map[string]any) (any, error) {
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	apiVersion, _ := ref["apiVersion"].(string)
	fieldPath, _ := ref["fieldPath"].(string)
	if fieldPath == "" {
		fieldPath = "status.id"
	}
	if kind == "" || name == "" {
		return nil, fmt.Errorf("fieldRefs.%s: kind and name are required", field)
	}
	var gvk schema.GroupVersionKind
	if apiVersion != "" {
		gv, err := schema.ParseGroupVersion(apiVersion)
		if err != nil {
			return nil, fmt.Errorf("fieldRefs.%s: %w", field, err)
		}
		if why := r.refusedGroup(ref); why != "" {
			return nil, &refusedErr{fmt.Sprintf("fieldRefs.%s: %s", field, why)}
		}
		gvk = gv.WithKind(kind)
	} else if g, ok := r.Kinds[kind]; ok {
		gvk = g
	} else {
		return nil, fmt.Errorf("fieldRefs.%s: no kind %q here, or it is in more than one group: give apiVersion", field, kind)
	}
	target := &unstructured.Unstructured{}
	target.SetGroupVersionKind(gvk)
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, target); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &waitErr{fmt.Sprintf("fieldRefs.%s: waiting for %s %s to exist", field, kind, name)}
		}
		return nil, err
	}
	targetSpec, _, _ := unstructured.NestedMap(target.Object, "spec")
	filled, _, _ := unstructured.NestedStringSlice(target.Object, "status", HiddenFields)
	for _, f := range append(secretRefFields(targetSpec), filled...) {
		if at := "status.atProvider." + f; fieldPath == at || strings.HasPrefix(fieldPath, at+".") {
			return nil, &refusedErr{fmt.Sprintf("fieldRefs.%s: %s %s takes %s from a Secret, so its status does not show it: name the Secret in spec.%s here too", field, kind, name, f, SecretRefs)}
		}
	}
	path := strings.Split(fieldPath, ".")
	withheld := false
	if len(filled)+len(secretRefFields(targetSpec)) > 0 && strings.HasPrefix(fieldPath, "status.atProvider.") {
		if v, _, _ := unstructured.NestedFieldNoCopy(target.Object, path...); v == nil {
			withheld = true
			hiddenFrom(ctx).refs[field] = true // so may what an earlier version took
		}
	}
	if path[0] == "status" && !isReady(target) {
		return nil, &waitErr{fmt.Sprintf("fieldRefs.%s: waiting for %s %s to be Ready", field, kind, name)}
	}
	v, found, err := unstructured.NestedFieldNoCopy(target.Object, path...)
	if err != nil {
		return nil, fmt.Errorf("fieldRefs.%s: %s %s %s: %w", field, kind, name, fieldPath, err)
	}
	if !found || v == nil || v == "" {
		msg := fmt.Sprintf("fieldRefs.%s: waiting for %s %s to have %s", field, kind, name, fieldPath)
		if withheld {
			msg += " (its status leaves out what holds a value from a Secret)"
		}
		return nil, &waitErr{msg}
	}
	return v, nil
}

// refusedGroup says why ref's apiVersion is one a reference may not name;
// "" where it may, or has none.
func (r *Reconciler) refusedGroup(ref map[string]any) string {
	apiVersion, _ := ref["apiVersion"].(string)
	if apiVersion == "" {
		return ""
	}
	if gv, err := schema.ParseGroupVersion(apiVersion); err == nil && r.ownsGroup(gv.Group) {
		return ""
	}
	return apiVersion + " is not one of this vendor's API groups: a reference names one of its kinds"
}

// ownsGroup reports whether group is one of the vendor's: the Connection's is
// core.<vendor suffix> and every kind's ends in the same suffix. The manager
// may read more than the person who made the object (Secrets, by name), so a
// reference to any other group is refused, not left to RBAC.
func (r *Reconciler) ownsGroup(group string) bool {
	_, suffix, ok := strings.Cut(r.Connection.Group, ".")
	return ok && suffix != "" && strings.HasSuffix(group, "."+suffix)
}

func isReady(obj *unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == "Ready" {
			return m["status"] == "True"
		}
	}
	return false
}
