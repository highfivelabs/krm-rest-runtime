// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// linkRoutes are the calls of assoc kinds read back on a parent
// (descriptor.Link): their create and undo, told apart from each other and
// from other kinds' action calls on the same path by the literal values in
// their bodies ({"type": "attach"} beside a volume's {"type": "resize"}),
// and their read. The undo is tried first: where it is the create's own call
// but for a literal (Hetzner's change_dns_ptr with dns_ptr null), only the
// literal tells them apart.
func (s *Server) addLinkRoutes(k *descriptor.Kind) {
	for _, r := range []struct {
		op   *descriptor.Op
		role role
	}{{k.Delete, assocDel}, {k.Create, assocAdd}, {&k.Read, assocList}} {
		s.links = append(s.links, route{method: r.op.Method, path: r.op.Path, re: compile(r.op.Path), kind: k, role: r.role, query: r.op.Query, op: r.op})
		if aw := r.op.Await; aw != nil {
			s.addAwaitRead(k, r.op)
		}
	}
}

// serveLink answers a link kind's call, if req is one; false otherwise.
// A link is kept as any assoc link is (AssocKey), with the read path of
// the parent it is on. A read of that parent answers it with the links'
// IDs where the fake does not hold the parent itself; where it does, the
// parent is kept up to date as links are made and undone, and answered as
// usual.
func (s *Server) serveLink(w http.ResponseWriter, req *http.Request, path string) bool {
	var raw any
	if req.Method != http.MethodGet && req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(data))
		if len(data) > 0 && json.Unmarshal(data, &raw) != nil {
			return false
		}
	}
	for i := range s.links {
		rt := &s.links[i]
		if req.Method != rt.method || !rt.re.MatchString(path) || !queryMatches(rt.query, req.URL.Query()) {
			continue
		}
		k := rt.kind
		params := routeParams(rt.re, rt.path, path)
		parent, err := rest.Expand(k.Read.Path, params)
		if err != nil {
			continue
		}
		if rt.role == assocList {
			if _, held := s.store[parent]; held {
				return false
			}
			// Every link kind read here answers together: a load balancer's
			// services, targets and networks are each their own kind.
			obj := map[string]any{}
			if !s.setLinks(obj, k.Read.Path, parent) {
				continue
			}
			s.Calls[CallKey(req.Method, rt.re.String(), rt.query)]++
			writeJSON(w, http.StatusOK, descriptor.Wrap(k.Envelope, obj))
			return true
		}
		if !literalsMatch(actionTemplate(rt.op), raw) {
			continue
		}
		s.Calls[CallKey(req.Method, rt.re.String(), rt.query)]++
		body := map[string]any{}
		if rt.op.Request != nil {
			body = descriptor.RequestValues(rt.op.Request, raw)
		} else if m, ok := descriptor.Dig(raw, k.BodyEnvelope).(map[string]any); ok {
			body = m
		}
		delete(body, "current") // what the call says it found, not part of the link
		for _, p := range k.Params {
			if !p.InBody {
				delete(body, p.Field)
			}
		}
		key := AssocKey(k, body)
		if rt.role == assocAdd {
			s.store[key] = clone(body)
			s.linkParent[key] = parent
		} else if !s.unlink(k, parent, body) {
			http.Error(w, `{"message":"not linked"}`, http.StatusUnprocessableEntity)
			return true
		}
		if obj, held := s.store[parent]; held {
			obj = clone(obj)
			setSlash(obj, k.Link.At, linkValue(k.Link, nil))
			s.setLinks(obj, k.Read.Path, parent)
			s.store[parent] = obj
		}
		s.answerOp(w, rt.op)
		return true
	}
	return false
}

// setLinks sets, in obj, what the parent at path holds for every link kind
// read at readPath: where several kinds share a list (a load balancer's
// server, label and IP targets), each one's elements. It reports whether any
// of them has a link there.
func (s *Server) setLinks(obj map[string]any, readPath, parent string) bool {
	found := false
	lists := map[string][]any{}
	for i := range s.links {
		rt := &s.links[i]
		l := rt.kind.Link
		if rt.role != assocList || rt.kind.Read.Path != readPath {
			continue
		}
		ids := s.linkedIDs(rt.kind, parent)
		if len(ids) == 0 {
			continue
		}
		found = true
		if l.One {
			setSlash(obj, l.At, linkValue(l, ids))
			continue
		}
		lists[l.At] = append(lists[l.At], linkValue(l, ids).([]any)...)
		setSlash(obj, l.At, lists[l.At])
	}
	return found
}

// unlink removes the links of kind k on parent that hold every value body
// names (a detach names the droplet; a reserved IP's unassign, nothing);
// false if there were none.
func (s *Server) unlink(k *descriptor.Kind, parent string, body map[string]any) bool {
	found := false
	for key, p := range s.linkParent {
		if p != parent || !strings.HasPrefix(key, "assoc:"+k.Kind+":") {
			continue
		}
		link := s.store[key]
		holds := true
		for f, v := range body {
			if descriptor.Text(link[f]) != descriptor.Text(v) {
				holds = false
			}
		}
		if holds {
			delete(s.store, key)
			delete(s.linkParent, key)
			found = true
		}
	}
	return found
}

// linkedIDs are the IDs of a link kind's links on the parent at path, in
// the order of their keys.
func (s *Server) linkedIDs(k *descriptor.Kind, parent string) []any {
	var keys []string
	for key, p := range s.linkParent {
		if p == parent && strings.HasPrefix(key, "assoc:"+k.Kind+":") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []any
	for _, key := range keys {
		if id := descriptor.Dig(s.store[key], strings.ReplaceAll(k.Link.Field, ".", "/")); id != nil {
			out = append(out, id)
		}
	}
	return out
}

// linkValue is what a parent holds at Link.At for ids: a list, or (One)
// the last one or nil; each an object with the ID at Link.Key, if set.
func linkValue(l *descriptor.Link, ids []any) any {
	elem := func(id any) any {
		if l.Key == "" {
			return id
		}
		m := map[string]any{}
		setSlash(m, l.Key, id)
		return m
	}
	if l.One {
		if len(ids) == 0 {
			return nil
		}
		return elem(ids[len(ids)-1])
	}
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, elem(id))
	}
	return out
}

// answerOp answers a call that made or undid a link: the operation it
// starts, in progress, where it awaits one (read as done), else a status.
func (s *Server) answerOp(w http.ResponseWriter, op *descriptor.Op) {
	s.answerOpWith(w, op, nil)
}

// answerOpWith is answerOp with beside's fields in the same answer.
func (s *Server) answerOpWith(w http.ResponseWriter, op *descriptor.Op, beside map[string]any) {
	aw := op.Await
	if aw == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}
	if s.acts.ops == nil {
		s.acts.ops = map[string]*descriptor.Await{}
	}
	s.acts.next++
	n := 990000000 + s.acts.next
	s.acts.ops[strconv.Itoa(n)] = aw
	out := map[string]any{}
	setSlash(out, aw.ID, n)
	setSlash(out, aw.Status, "in-progress")
	for f, v := range beside {
		if _, taken := out[f]; !taken {
			out[f] = v
		}
	}
	writeJSON(w, http.StatusCreated, out)
}
