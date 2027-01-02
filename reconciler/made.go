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
)

// sentBody is the create's body as its request says it: the spec's fields,
// overridden by what the call writes of its own (Op.Body, Op.Request, whose
// envelope is taken off as an answer's is). It is what the ID of a resource
// not made yet is read from.
func sentBody(k *descriptor.Kind, params map[string]string, body map[string]any) map[string]any {
	sent := OpBody(k.Create, body, params, nil)
	out := mergeMaps(body, sent)
	if k.Create != nil && k.Create.Request != nil && k.BodyEnvelope != "" {
		if in, ok := descriptor.Dig(sent, k.BodyEnvelope).(map[string]any); ok {
			out = mergeMaps(out, in)
		}
	}
	return out
}

// asMade is the spec's body for a delete that sends it (Delete.SendBody,
// Delete.Request), with the fields that name the resource saying what was
// made, whatever the spec says by then. Their values are taken from seen,
// the resource as the API answered it, or from the recorded ID, and only
// where they give that ID again. Where neither does, the fields the delete
// would send are left out and named: the delete is then not to be sent.
// A field that is a path parameter (the parent) is left as it is.
func asMade(k *descriptor.Kind, params map[string]string, spec, seen map[string]any) (map[string]any, []string) {
	op := k.Delete
	if k.ID == nil || spec == nil || op == nil || !op.SendBody && op.Request == nil || params[k.ID.Param] == "" {
		return spec, nil
	}
	id := params[k.ID.Param]
	fields := idFields(k, id, spec, seen)
	var used []string
	for _, f := range fields {
		if op.SendBody && dotted(spec, f) != nil || asksFor(op.Request, f) || op.SendBody && k.ID.IsTemplate() {
			used = append(used, f)
		}
	}
	parts := idParts(k.ID, id)
	if len(used) == 0 || names(k, params, parts, spec, fields) {
		return spec, nil
	}
	restored := func(value func(field string) any) map[string]any {
		out := spec
		for _, f := range fields {
			v := value(f)
			if v == nil {
				out = withoutDotted(out, strings.Split(f, "."))
				continue
			}
			out = withDotted(out, strings.Split(f, "."), v)
		}
		return out
	}
	if out := restored(func(f string) any { return dotted(seen, f) }); names(k, params, parts, out, fields) {
		return out, nil
	}
	out := restored(func(f string) any {
		v, ok := parts[f]
		if !k.ID.IsTemplate() {
			v, ok = id, k.ID.Match == ""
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
	if names(k, params, parts, out, fields) {
		return out, nil
	}
	for _, f := range used {
		spec = withoutDotted(spec, strings.Split(f, "."))
	}
	return spec, used
}

// idFields are the spec fields, dotted, that the ID comes from: those its
// template names; else the field From or Param names, or the one the create
// writes there.
func idFields(k *descriptor.Kind, id string, spec, seen map[string]any) []string {
	isParam := func(f string) bool {
		return slices.ContainsFunc(k.Params, func(p descriptor.Param) bool { return p.Field == f || p.Name == f })
	}
	var out []string
	add := func(f string) {
		if f != "" && !isParam(f) && !slices.Contains(out, f) {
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
	if c := k.Create; c != nil {
		for _, at := range []string{k.ID.From, k.ID.Param} {
			for _, tmpl := range []any{c.Request, c.Body} {
				s, _ := descriptor.Dig(tmpl, at).(string)
				if m := wholeTemplate.FindStringSubmatch(s); m != nil && there(m[1]) {
					add(m[1])
				}
			}
		}
	}
	return out
}

// names says the body gives the recorded ID: its template composes it, or
// each field that holds it does. A parent in the template is taken as the ID
// has it, where the ID says.
func names(k *descriptor.Kind, params map[string]string, parts map[string]string, body map[string]any, fields []string) bool {
	id := params[k.ID.Param]
	if k.ID.IsTemplate() {
		vals := maps.Clone(body)
		for _, p := range k.Params {
			if v, ok := parts[p.Field]; ok {
				vals[p.Field] = v
			} else if v, ok := parts[p.Name]; ok {
				vals[p.Field] = v
			} else if _, ok := vals[p.Field]; !ok {
				vals[p.Field] = params[p.Name]
			}
		}
		got, ok := k.ID.Compose(vals)
		return ok && got == id
	}
	for _, f := range fields {
		v := dotted(body, f)
		if v == nil {
			return false
		}
		if got, ok := k.ID.Part(IDString(v)); !ok || got != id {
			return false
		}
	}
	return true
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

// withoutDotted is a copy of m without the field at parts.
func withoutDotted(m map[string]any, parts []string) map[string]any {
	if _, ok := m[parts[0]]; !ok {
		return m
	}
	out := maps.Clone(m)
	if len(parts) == 1 {
		delete(out, parts[0])
	} else if sub, ok := out[parts[0]].(map[string]any); ok {
		out[parts[0]] = withoutDotted(sub, parts[1:])
	}
	return out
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
