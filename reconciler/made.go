// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// createRequest is the create's body as it is sent: the spec's fields, what
// the call writes of its own over them, wrapped as the API takes it, Outer
// beside it.
func createRequest(k *descriptor.Kind, params map[string]string, body map[string]any) any {
	return Request(k, k.Create, OpBody(k.Create, body, params, nil))
}

// sentID reads the resource's ID out of a call's rendered request, params
// being those its path was made of: what the request carries, after every
// override, never what the spec says beside it. false where the request does
// not carry it (the API names the resource).
func sentID(k *descriptor.Kind, op *descriptor.Op, params map[string]string, request any) (string, bool) {
	if k.ID == nil || op == nil {
		return "", false
	}
	sent := sentObject(k, op, request)
	tmpl, at := written(op, request, sent)
	if k.ID.IsTemplate() {
		vals := mergeMaps(descriptor.RequestValues(tmpl, at), nil)
		vals = mergeMaps(vals, sent)
		for _, p := range k.Params {
			if _, ok := vals[p.Field]; !ok && params[p.Name] != "" {
				vals[p.Field] = params[p.Name]
			}
		}
		return k.ID.Compose(vals)
	}
	from := strings.ReplaceAll(k.ID.From, "/", ".")
	for _, f := range []string{from, k.ID.Param} {
		if v, ok := scalar(dotted(sent, f)); ok {
			return k.ID.Part(v)
		}
	}
	// Sent under another name: where the template is that field alone.
	for _, f := range []string{from, k.ID.Param} {
		if v, ok := scalar(renamed(tmpl, at, "{"+f+"}")); ok {
			return k.ID.Part(v)
		}
	}
	for _, p := range k.Params {
		if (p.Field == from || p.Field == k.ID.Param) && params[p.Name] != "" {
			return k.ID.Part(params[p.Name])
		}
	}
	return "", false
}

// written is where the call's own templates are in its rendered request: a
// whole body's (Op.Request) from its root, fields over the spec's (Op.Body)
// in the object.
func written(op *descriptor.Op, request any, sent map[string]any) (tmpl, at any) {
	if op.Request != nil {
		return op.Request, request
	}
	return op.Body, sent
}

// sentObject is a rendered request body as one object: its envelope, a
// one-element array and a multipart form taken off, and what is beside the
// envelope (Op.Outer) over what is inside it, as the last said.
func sentObject(k *descriptor.Kind, op *descriptor.Op, request any) map[string]any {
	one := func(v any) any {
		if l, ok := v.([]any); ok && len(l) == 1 {
			return l[0]
		}
		return v
	}
	if f, ok := request.(*rest.MultipartBody); ok {
		return f.Fields
	}
	m, _ := one(request).(map[string]any)
	env := k.BodyEnvelope
	if op.BodyEnvelope != "" {
		env = op.BodyEnvelope
	}
	if env == "" {
		return m
	}
	in, ok := one(descriptor.Dig(m, env)).(map[string]any)
	if !ok {
		return m
	}
	root, _, _ := strings.Cut(env, "/")
	beside := maps.Clone(m)
	delete(beside, root)
	return mergeMaps(in, beside)
}

// renamed is the value a rendered request has where its template is exactly
// placeholder; nil where it is nowhere.
func renamed(tmpl, sent any, placeholder string) any {
	switch t := tmpl.(type) {
	case map[string]any:
		m, _ := sent.(map[string]any)
		for _, f := range slices.Sorted(maps.Keys(t)) {
			if v := renamed(t[f], m[f], placeholder); v != nil {
				return v
			}
		}
	case []any:
		l, _ := sent.([]any)
		for i, sub := range t {
			if i < len(l) {
				if v := renamed(sub, l[i], placeholder); v != nil {
					return v
				}
			}
		}
	case string:
		if t == placeholder {
			return sent
		}
	}
	return nil
}

// scalar is a value that can be an ID, as one.
func scalar(v any) (string, bool) {
	switch v.(type) {
	case nil, map[string]any, []any, bool:
		return "", false
	}
	s := IDString(v)
	return s, s != ""
}

// carries says some value in the request is exactly s.
func carries(v any, s string) bool {
	switch t := v.(type) {
	case map[string]any:
		for _, e := range t {
			if carries(e, s) {
				return true
			}
		}
		return false
	case []any:
		return slices.ContainsFunc(t, func(e any) bool { return carries(e, s) })
	}
	got, ok := scalar(v)
	return ok && got == s
}

// idLeaves are the dotted names, in a sent object, of the fields that hold
// an identifier (id, *_id, *Id), the path parameters' apart.
func idLeaves(k *descriptor.Kind, sent map[string]any, prefix string) []string {
	var out []string
	for _, f := range slices.Sorted(maps.Keys(sent)) {
		name := prefix + f
		if sub, ok := sent[f].(map[string]any); ok {
			out = append(out, idLeaves(k, sub, name+".")...)
		} else if _, ok := scalar(sent[f]); ok && (f == "id" || strings.HasSuffix(f, "_id") || strings.HasSuffix(f, "Id")) && !isParam(k, name) {
			out = append(out, name)
		}
	}
	return out
}

func isParam(k *descriptor.Kind, f string) bool {
	return slices.ContainsFunc(k.Params, func(p descriptor.Param) bool { return p.Field == f || p.Name == f })
}

// namesMade says a delete's rendered request is of what was made. Where the
// request carries the ID, it is the recorded one. Where it does not, the
// path carries it; or, named by neither, each identifier it sends is the one
// seen, the resource as the API answered it, has.
func namesMade(k *descriptor.Kind, params map[string]string, request any, seen map[string]any) bool {
	id := params[k.ID.Param]
	sent := sentObject(k, k.Delete, request)
	own := "{" + k.ID.Param + "}"
	if k.ID.IsTemplate() {
		// Written whole under the ID's own parameter: there is nothing to
		// compose from.
		tmpl, at := written(k.Delete, request, sent)
		if v, ok := scalar(renamed(tmpl, at, own)); ok && v == id {
			return true
		}
	}
	if got, ok := sentID(k, k.Delete, params, request); ok {
		return got == id
	}
	if carries(request, id) || slices.Contains(descriptor.RequestFields(k.Delete.Request), k.ID.Param) || strings.Contains(k.Delete.Path, own) {
		return true
	}
	leaves := idLeaves(k, sent, "")
	for _, f := range leaves {
		got, _ := scalar(dotted(sent, f))
		if was, ok := scalar(dotted(seen, f)); !ok || was != got {
			return false
		}
	}
	return len(leaves) > 0
}

// asMade is the spec's body for a delete built from it (Delete.SendBody,
// Delete.Request), such that the request it renders to is of what was made
// (namesMade), whatever the spec says by then: the spec's as it is, or with
// the fields that name the resource taken from seen or from the recorded ID.
// false where none does: the delete is then not to be sent. render is the
// request a body renders to. A field that is a path parameter (the parent)
// is left as it is.
func asMade(k *descriptor.Kind, params map[string]string, spec, seen map[string]any, render func(map[string]any) any) (map[string]any, bool) {
	if !builtFromSpec(k) || params[k.ID.Param] == "" {
		return spec, true
	}
	if namesMade(k, params, render(spec), seen) {
		return spec, true
	}
	id := params[k.ID.Param]
	fields := idFields(k, id, spec, seen)
	for _, f := range idLeaves(k, spec, "") {
		if !slices.Contains(fields, f) {
			fields = append(fields, f)
		}
	}
	parts := idParts(k.ID, id)
	if !k.ID.IsTemplate() {
		// Or the create's own template of the field says how it was made.
		for _, tmpl := range createTemplates(k) {
			if got := idParts(&descriptor.ID{From: tmpl}, id); got != nil {
				parts = got
				break
			}
		}
	}
	restored := func(value func(field string) any) map[string]any {
		out := spec
		for _, f := range fields {
			if v := value(f); v != nil {
				out = withDotted(out, strings.Split(f, "."), v)
			}
		}
		return out
	}
	if out := restored(func(f string) any { return dotted(seen, f) }); namesMade(k, params, render(out), seen) {
		return out, true
	}
	out := restored(func(f string) any {
		v, ok := parts[f]
		if !ok && !k.ID.IsTemplate() && k.ID.Match == "" && (f == strings.ReplaceAll(k.ID.From, "/", ".") || f == k.ID.Param || wholeIn(k, f)) {
			v, ok = id, true
		}
		if !ok {
			return nil
		}
		// A number stays one.
		switch dotted(spec, f).(type) {
		case nil, string:
			return v
		}
		return json.Number(v)
	})
	return out, namesMade(k, params, render(out), seen)
}

// builtFromSpec says the delete's request is made of the spec's fields.
func builtFromSpec(k *descriptor.Kind) bool {
	return k.ID != nil && k.Delete != nil && (k.Delete.SendBody || k.Delete.Request != nil)
}

// createTemplates are the templates the create writes where the ID is.
func createTemplates(k *descriptor.Kind) []string {
	var out []string
	if c := k.Create; c != nil {
		for _, at := range []string{k.ID.From, k.ID.Param} {
			for _, tmpl := range []any{c.Request, c.Body} {
				if s, ok := descriptor.Dig(tmpl, at).(string); ok && descriptor.IsTemplate(s) {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// wholeIn says the create writes the field alone where the ID is.
func wholeIn(k *descriptor.Kind, f string) bool {
	return slices.Contains(createTemplates(k), "{"+f+"}")
}

// idFields are the spec fields, dotted, that the ID comes from: those its
// template names; else the field From or Param names, or the one the create
// writes there.
func idFields(k *descriptor.Kind, id string, spec, seen map[string]any) []string {
	var out []string
	add := func(f string) {
		if f != "" && !isParam(k, f) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	if k.ID.IsTemplate() {
		for _, ref := range descriptor.Placeholders(k.ID.From) {
			list, _, _ := strings.Cut(ref, "[].")
			for _, alt := range strings.Split(list, "|") {
				add(alt)
			}
		}
		return out
	}
	there := func(f string) bool { return dotted(spec, f) != nil || asksFor(k.Delete.Request, f) }
	from := strings.ReplaceAll(k.ID.From, "/", ".")
	if there(from) {
		add(from)
	}
	// Param names it where From is not in the spec, unless the API shows
	// something else under that name.
	if v := dotted(seen, k.ID.Param); len(out) == 0 && there(k.ID.Param) && (v == nil || descriptor.Text(v) == id) {
		add(k.ID.Param)
	}
	for _, tmpl := range createTemplates(k) {
		for _, f := range descriptor.Placeholders(tmpl) {
			if there(f) {
				add(f)
			}
		}
	}
	return out
}

var between = regexp.MustCompile(`\{[^{}]+\}`)

// idParts are the values a template ID gives back, by placeholder; nil
// where the ID could be split more than one way, or the template does not
// say which field or list a value was.
func idParts(id *descriptor.ID, v string) map[string]string {
	if !id.IsTemplate() || strings.ContainsAny(id.From, "|[") {
		return nil
	}
	parts, ok := descriptor.MatchTemplate(id.From, v)
	if !ok {
		return nil
	}
	literals := between.Split(id.From, -1)
	for _, sep := range literals[1 : len(literals)-1] {
		if sep == "" {
			return nil
		}
		for _, p := range parts {
			if strings.Contains(p, sep) {
				return nil
			}
		}
	}
	return parts
}

// asksFor says the request template has a placeholder of the field, or of
// one inside or around it.
func asksFor(request any, field string) bool {
	return slices.ContainsFunc(descriptor.RequestFields(request), func(f string) bool {
		return f == field || strings.HasPrefix(f, field+".") || strings.HasPrefix(field, f+".")
	})
}

// dotted is the value at a dotted field name.
func dotted(v map[string]any, field string) any {
	return descriptor.Dig(v, strings.ReplaceAll(field, ".", "/"))
}

// lacksCurrent says a header or query value of the call is of the resource
// as the API has it ({current.*}), and what is known of it does not fill it.
func lacksCurrent(op *descriptor.Op, params map[string]string) bool {
	for _, values := range []map[string]string{op.Headers, op.Query} {
		for _, v := range values {
			if _, ok := params[v]; !ok && descriptor.IsCurrent(v) {
				return true
			}
		}
	}
	return false
}
