// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// A value spec.secretRefs takes from a Secret goes to the vendor and nowhere
// else. Whoever may read the object may not be one who may read the Secret,
// so it is kept out of the status, the error a reconcile returns (which
// controller-runtime logs) and the log. The API may answer it anywhere: in
// the field it filled, in a field made from it (a slug, a URL), or in an
// error. So two things are hidden: the field itself, whatever it holds, and
// the value wherever else it appears.
//
// What is not hidden: a value shorter than minHidden outside its own field,
// a value the API answers changed (cut, masked, in other letter case)
// outside its own field, and an ID the API makes from it (status.id, which
// every later call needs).

// minHidden is the shortest value looked for outside the field it filled: a
// shorter one ("1", "eu") would match what has nothing to do with it.
const minHidden = 4

// hiddenText stands for a value in a message. It is shorter than any value
// looked for, so replacing one always ends.
const hiddenText = "***"

// hidden is what one reconcile keeps out of sight.
type hidden struct {
	values map[string]bool
	read   bool            // the Secrets spec.secretRefs names were read
	refs   map[string]bool // spec.fieldRefs refused: a value kept for one is not a reference's
	forms  []string        // values as they may be written, longest first; nil when out of date
}

type hiddenKey struct{}

func withHidden(ctx context.Context) (context.Context, *hidden) {
	h := &hidden{values: map[string]bool{}, refs: map[string]bool{}}
	return context.WithValue(ctx, hiddenKey{}, h), h
}

// hiddenFrom is ctx's; an empty one outside a reconcile.
func hiddenFrom(ctx context.Context) *hidden {
	if h, ok := ctx.Value(hiddenKey{}).(*hidden); ok {
		return h
	}
	_, h := withHidden(ctx)
	return h
}

func (h *hidden) add(v string) {
	for _, s := range []string{v, strings.TrimSpace(v)} {
		if len(s) >= minHidden && !h.values[s] {
			h.values[s], h.forms = true, nil
		}
	}
}

// writtenForms are the ways a value is written inside another text: as it
// is, escaped for JSON (once, or twice where a message that quotes it is
// itself JSON), for SQL, for a URL, and in base64.
func (h *hidden) writtenForms() []string {
	if h.forms != nil || len(h.values) == 0 {
		return h.forms
	}
	seen := map[string]bool{}
	for v := range h.values {
		quoted := []string{v, strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), "'", "''"), strings.ReplaceAll(v, `"`, `""`)}
		for i, from := 0, 0; i < 2; i++ {
			for end := len(quoted); from < end; from++ {
				quoted = append(quoted, escapes(quoted[from])...)
			}
		}
		b := []byte(v)
		for _, f := range append(quoted, url.QueryEscape(v), url.PathEscape(v),
			base64.StdEncoding.EncodeToString(b), base64.RawStdEncoding.EncodeToString(b),
			base64.URLEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b)) {
			seen[f] = true
		}
	}
	h.forms = make([]string, 0, len(seen))
	for f := range seen {
		h.forms = append(h.forms, f)
	}
	sort.Slice(h.forms, func(i, j int) bool {
		if len(h.forms[i]) != len(h.forms[j]) {
			return len(h.forms[i]) > len(h.forms[j])
		}
		return h.forms[i] < h.forms[j]
	})
	return h.forms
}

// escapes is s inside a JSON string, as encoders differ (with <, > and &
// escaped or not, with / escaped), and inside a Go %q.
func escapes(s string) []string {
	inner := func(b string) string { return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b), `"`), `"`) }
	html, _ := json.Marshal(s)
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	p := inner(plain.String())
	return []string{inner(string(html)), p, strings.ReplaceAll(p, "/", `\/`), inner(strconv.Quote(s))}
}

// text is s with each value in it replaced, and the start of one where s was
// cut inside it ("…", or a %.20q's "...).
func (h *hidden) text(s string) string {
	forms := h.writtenForms()
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, hiddenText)
	}
	for _, mark := range []string{"…", `"...`} {
		for from := 0; len(forms) > 0; {
			i := strings.Index(s[from:], mark)
			if i < 0 {
				break
			}
			at := from + i
			if n := h.cutValue(s[:at]); n > 0 {
				s = s[:at-n] + hiddenText + s[at:]
				at += len(hiddenText) - n
			}
			from = at + len(mark)
		}
	}
	return s
}

// cutValue is how many bytes at the end of s are the start of a value; 0
// for fewer than minHidden.
func (h *hidden) cutValue(s string) int {
	most := 0
	for _, f := range h.writtenForms() {
		for n := min(len(f)-1, len(s)); n >= minHidden && n > most; n-- {
			if strings.HasSuffix(s, f[:n]) {
				most = n
			}
		}
	}
	return most
}

// holds reports whether s has a value in it.
func (h *hidden) holds(s string) bool {
	for _, f := range h.writtenForms() {
		if strings.Contains(s, f) {
			return true
		}
	}
	return false
}

// hiddenErr is an error whose text has no value from a Secret; what it is
// (errors.As, errors.Is) does not change.
type hiddenErr struct {
	text  string
	cause error
}

func (e *hiddenErr) Error() string { return e.text }
func (e *hiddenErr) Unwrap() error { return e.cause }

func (h *hidden) err(err error) error {
	if err == nil {
		return nil
	}
	if s := err.Error(); h.text(s) != s {
		return &hiddenErr{text: h.text(s), cause: err}
	}
	return err
}

// prune is v less every string (and number) in it that holds a value, a
// map's keys included; false: nothing of v is left. What the spec itself
// says at the same place (said) is kept: it is there to read.
func (h *hidden) prune(v, said any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		sm, _ := said.(map[string]any)
		out := make(map[string]any, len(x))
		for f, e := range x {
			if _, ok := sm[f]; !ok && h.holds(f) {
				continue
			}
			if e, keep := h.prune(e, sm[f]); keep {
				out[f] = e
			}
		}
		return out, true
	case []any:
		sl, _ := said.([]any)
		out := make([]any, 0, len(x))
		for i, e := range x {
			var s any
			if i < len(sl) {
				s = sl[i]
			}
			if e, keep := h.prune(e, s); keep {
				out = append(out, e)
			}
		}
		return out, true
	case string:
		return v, x == said || !h.holds(x)
	case nil, bool:
		return v, true
	}
	t := descriptor.Text(v)
	return v, !h.values[t] || said != nil && descriptor.Text(said) == t
}

// HiddenFields is the status field naming the spec fields a Secret filled
// (never their values). The API goes on answering such a value after
// spec.secretRefs drops it, so the field stays out of status.atProvider
// until the spec sets it itself and the API answers what the spec says.
const HiddenFields = "hiddenFields"

// hide takes out of status, which is about to be written, what
// spec.secretRefs fills and what a refused reference took; it reports
// whether that changed anything. A status an earlier version wrote is
// cleaned so too, whatever this reconcile came to. An error means a Secret
// could not be read just now, so copies of its value may be left: try again.
//
// One thing stays: what an earlier version recorded as naming a link (or an
// element, a grant) it made. Without it the link could not be undone.
func (r *Reconciler) hide(ctx context.Context, obj *unstructured.Unstructured, status map[string]any) (bool, error) {
	h := hiddenFrom(ctx)
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
	err := r.readHidden(ctx, h, obj, spec)
	before := runtime.DeepCopyJSON(status)

	hide := map[string]bool{}
	for _, f := range secretRefFields(spec) {
		hide[f] = true
	}
	refs, _, _ := unstructured.NestedMap(spec, FieldRefs)
	for f := range refs {
		if ref, _ := refs[f].(map[string]any); h.refs[f] || r.refusedGroup(ref) != "" {
			hide[f] = true
		}
	}
	at, _ := status["atProvider"].(map[string]any)
	said := spec
	if kept, ok := status["resolvedRefs"].(map[string]any); ok {
		// Only what a reference of the spec took, and may take.
		for f, v := range kept {
			if _, ok := refs[f]; !ok || hide[f] {
				if ok {
					h.add(descriptor.Text(v))
				}
				if ok && !obj.GetDeletionTimestamp().IsZero() && r.pathNeeds(spec, f) {
					continue // until the delete it is for has worked
				}
				delete(kept, f)
				continue
			}
			said = withDotted(said, strings.Split(f, "."), v)
		}
		if len(kept) == 0 {
			delete(status, "resolvedRefs")
		}
	}
	if kept, ok := status[AddressStatus].(map[string]any); ok {
		// What a refused reference gave goes from here too. What the spec
		// itself said before it took a reference stays, and stays locked.
		gave, _ := before["resolvedRefs"].(map[string]any)
		for f, v := range kept {
			if _, ok := refs[f]; ok && hide[f] && gave[f] != nil {
				h.add(descriptor.Text(v))
				if obj.GetDeletionTimestamp().IsZero() || !r.pathNeeds(spec, f) {
					delete(kept, f)
				}
			}
		}
		if len(kept) == 0 {
			delete(status, AddressStatus)
		}
	}
	was, _, _ := unstructured.NestedStringSlice(obj.Object, "status", HiddenFields)
	for _, f := range was {
		p := strings.ReplaceAll(f, ".", "/")
		if v := descriptor.Dig(said, p); v == nil || descriptor.Text(v) != descriptor.Text(descriptor.Dig(at, p)) {
			hide[f] = true // what the API answered may still be the Secret's value
			switch held := descriptor.Dig(at, p).(type) {
			case nil, bool, map[string]any, []any:
			default:
				h.add(descriptor.Text(held)) // and so may its copies in other fields
			}
		}
	}

	fields := make([]string, 0, len(hide))
	for f := range hide {
		if undoneFromStatus(r.Kind) && namedInStatus(r.Kind, f) {
			if v := descriptor.Dig(at, strings.ReplaceAll(f, ".", "/")); v != nil {
				said = withDotted(said, strings.Split(f, "."), v)
			}
			continue
		}
		fields = append(fields, f)
	}
	sort.Strings(fields)
	delete(status, HiddenFields)
	if len(fields) > 0 {
		status[HiddenFields] = toAny(fields)
	}
	if at != nil {
		at = descriptor.WithoutFields(at, fields)
		if len(h.values) > 0 {
			pruned, _ := h.prune(at, said)
			at, _ = pruned.(map[string]any)
		}
		status["atProvider"] = at
	}
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m != nil {
			if msg, _ := m["message"].(string); msg != "" {
				m["message"] = h.text(msg)
			}
		}
	}
	if drift, _ := status[DriftStatus].([]any); len(drift) > 0 {
		for i, d := range drift {
			if s, ok := d.(string); ok {
				drift[i] = h.text(s)
			}
		}
	}
	return !reflect.DeepEqual(before, status), err
}

// pathNeeds reports whether the resource's path or query is filled from the
// spec field, which the spec itself does not set.
func (r *Reconciler) pathNeeds(spec map[string]any, field string) bool {
	for _, p := range r.Kind.Params {
		if p.Field == field {
			return true
		}
	}
	return r.Kind.FillQuery(spec, map[string]string{}) != nil
}

// readHidden reads the values spec.secretRefs names, unless the reconcile
// has (body). One that is not there, or may not be read, hides nothing: its
// field is hidden all the same. Any other failure is returned.
func (r *Reconciler) readHidden(ctx context.Context, h *hidden, obj *unstructured.Unstructured, spec map[string]any) error {
	if h.read {
		return nil
	}
	refs, _, _ := unstructured.NestedMap(spec, SecretRefs)
	for f, ref := range refs {
		m, _ := ref.(map[string]any)
		name, _ := m["name"].(string)
		key, _ := m["key"].(string)
		if name == "" {
			continue
		}
		sec := &corev1.Secret{}
		if err := r.Client.Get(ctx, types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}, sec); err != nil {
			if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
				continue
			}
			return fmt.Errorf("secretRefs.%s: %w", f, err)
		}
		h.add(string(sec.Data[key]))
	}
	h.read = true
	return nil
}

func secretRefFields(spec map[string]any) []string {
	refs, _, _ := unstructured.NestedMap(spec, SecretRefs)
	return sortedFields(refs)
}

// undoneFromStatus: what the kind undoes is read from status.atProvider (a
// link, an element, a grant), which must then hold all that names it.
func undoneFromStatus(k *descriptor.Kind) bool {
	return k.Element != nil || k.Shape == descriptor.Assoc ||
		k.SQL != nil && k.SQL.Mode != descriptor.SQLObject && !k.SQL.PerField()
}

// namedInStatus reports whether the status must show the spec field: the
// kind's ID, or part of what is undone from the status.
func namedInStatus(k *descriptor.Kind, field string) bool {
	switch {
	case k.Shape == descriptor.Assoc:
		return true
	case k.Element != nil:
		_, in := k.Element.In[field]
		return in || field == k.Element.Key
	case k.SQL != nil && k.SQL.Mode == descriptor.SQLObject:
		for _, f := range k.SQL.ID {
			if f == field {
				return true
			}
		}
		return false
	case undoneFromStatus(k):
		return !k.IsWriteOnly(field)
	case k.Shape != descriptor.CRUD || k.ID == nil:
		return false
	case k.ID.IsTemplate():
		for _, f := range descriptor.Placeholders(k.ID.From) {
			if f == field {
				return true
			}
		}
		return false
	}
	return field == strings.ReplaceAll(k.ID.From, "/", ".") || field == k.ID.Param
}

// secretRefsErr refuses a Secret's value for a field the status must show.
func (r *Reconciler) secretRefsErr(spec map[string]any) error {
	for _, f := range secretRefFields(spec) {
		if namedInStatus(r.Kind, f) {
			return fmt.Errorf("secretRefs.%s: the status must show this field, as it names the %s, so it cannot come from a Secret: set spec.%s", f, r.Kind.Kind, f)
		}
	}
	return nil
}
