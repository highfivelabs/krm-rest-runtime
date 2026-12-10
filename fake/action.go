// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// actions are the fake's action calls (Kind.Actions) and the reads of the
// operations they answer (Op.Await). One path takes several calls, told
// apart by the literal values in their bodies ({"type": "resize"} and
// {"type": "rename"} at DigitalOcean's POST /v2/droplets/{id}/actions).
type actions struct {
	calls []route
	reads []route // GET of an awaited operation
	// ops are the operations answered, by ID: each is done when read.
	ops map[string]*descriptor.Await
	// next numbers them, apart from the resources' IDs, which adding an
	// action to a kind would otherwise move in every later recording.
	next int
}

// addActionRoutes adds a route for each of a kind's action calls, and one
// for each distinct operation read they await.
func (s *Server) addActionRoutes(k *descriptor.Kind) {
	for i := range k.Actions {
		for j := range k.Actions[i].Calls {
			op := &k.Actions[i].Calls[j]
			s.acts.calls = append(s.acts.calls, route{method: op.Method, path: op.Path, re: compile(op.Path), kind: k, role: item, query: op.Query, op: op})
			if op.Await != nil {
				s.addAwaitRead(k, op)
			}
		}
	}
	if k.Shape == descriptor.Assoc && k.Link == nil {
		for _, op := range []*descriptor.Op{k.Create, k.Delete} {
			if op != nil && op.Await != nil {
				s.addAwaitRead(k, op)
			}
		}
	}
}

// addAwaitRead adds the read of the operation op awaits, unless a route
// reads it already.
func (s *Server) addAwaitRead(k *descriptor.Kind, op *descriptor.Op) {
	aw := op.Await
	for _, r := range s.acts.reads {
		if r.path == aw.Path {
			return
		}
	}
	s.acts.reads = append(s.acts.reads, route{method: http.MethodGet, path: aw.Path, re: compile(aw.Path), kind: k, op: op})
}

// serveAction answers an action call or an awaited operation's read, if
// req is one; false otherwise. An action call sets, on the item its path
// names, each spec field its request carries (the resize's size), and
// answers the operation it starts (in progress) or else the item; the
// operation's read answers it done.
func (s *Server) serveAction(w http.ResponseWriter, req *http.Request, path string) bool {
	for i := range s.acts.reads {
		rt := &s.acts.reads[i]
		if req.Method != rt.method || !rt.re.MatchString(path) {
			continue
		}
		id := routeParams(rt.re, rt.path, path)["id"]
		aw, ok := s.acts.ops[id]
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return true
		}
		s.Calls[CallKey(req.Method, rt.re.String(), nil)]++
		out := map[string]any{}
		setSlash(out, aw.ID, id)
		setSlash(out, aw.Status, aw.Done[0])
		writeJSON(w, http.StatusOK, out)
		return true
	}
	var cands []*route
	for i := range s.acts.calls {
		rt := &s.acts.calls[i]
		if req.Method == rt.method && rt.re.MatchString(path) && queryMatches(rt.query, req.URL.Query()) {
			cands = append(cands, rt)
		}
	}
	if len(cands) == 0 {
		return false
	}
	var raw any
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(data))
		if len(data) > 0 {
			if err := json.Unmarshal(data, &raw); err != nil {
				http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
				return true
			}
		}
	}
	var rt *route
	for _, c := range cands {
		if literalsMatch(actionTemplate(c.op), raw) {
			rt = c
			break
		}
	}
	if rt == nil {
		// A create made by an action (a snapshot): the collection's.
		for _, c := range s.routes {
			if c.role == collection && c.method == req.Method && c.re.MatchString(path) {
				data, _ := json.Marshal(raw)
				req.Body = io.NopCloser(bytes.NewReader(data))
				return false
			}
		}
		http.Error(w, `{"message":"no action takes this body"}`, http.StatusUnprocessableEntity)
		return true
	}
	s.Calls[CallKey(req.Method, rt.re.String(), rt.query)]++
	k := rt.kind
	item, ok := samePlaceholders(rt.re, rt.path, path, k.ItemPath())
	obj, stored := s.store[item]
	if !ok || !stored {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return true
	}
	obj = clone(obj)
	if rt.op.Request != nil {
		params := map[string]bool{}
		for _, p := range k.Params {
			params[p.Field] = true
		}
		for f, v := range descriptor.RequestValues(rt.op.Request, raw) {
			if !params[f] && !strings.HasPrefix(f, "current") && (k.ID == nil || f != k.ID.Param) {
				obj[f] = v
			}
		}
	}
	s.store[item] = obj
	if aw := rt.op.Await; aw != nil {
		if s.acts.ops == nil {
			s.acts.ops = map[string]*descriptor.Await{}
		}
		s.acts.next++
		n := 990000000 + s.acts.next
		id := strconv.Itoa(n)
		s.acts.ops[id] = aw
		out := map[string]any{}
		setSlash(out, aw.ID, n)
		setSlash(out, aw.Status, "in-progress")
		writeJSON(w, http.StatusCreated, out)
		return true
	}
	s.reply(w, http.StatusOK, k, obj)
	return true
}

// actionTemplate is what an action call sends: its request, else its body.
func actionTemplate(op *descriptor.Op) any {
	if op.Request != nil {
		return op.Request
	}
	if op.Body != nil {
		return op.Body
	}
	return map[string]any{}
}

// literalsMatch reports whether sent has every literal (non-template)
// string value of tmpl, where tmpl has it.
func literalsMatch(tmpl, sent any) bool {
	switch t := tmpl.(type) {
	case []any:
		l, _ := sent.([]any)
		for i, v := range t {
			var got any
			if i < len(l) {
				got = l[i]
			}
			if !literalsMatch(v, got) {
				return false
			}
		}
	case map[string]any:
		m, _ := sent.(map[string]any)
		for f, v := range t {
			switch v.(type) {
			case map[string]any, []any:
				if !literalsMatch(v, m[f]) {
					return false
				}
				continue
			case nil:
				// {"dns_ptr": null} undoes what a value there makes.
				if got, ok := m[f]; !ok || got != nil {
					return false
				}
				continue
			}
			if str, ok := v.(string); ok && !descriptor.IsTemplate(str) && descriptor.Text(m[f]) != str {
				return false
			}
			// {"assigned": false} undoes what {"assigned": true} makes.
			if b, ok := v.(bool); ok && m[f] != b {
				return false
			}
		}
	}
	return true
}

// setSlash sets m's value at a slash path, making the objects on the way.
func setSlash(m map[string]any, path string, v any) {
	parts := strings.Split(path, "/")
	for _, p := range parts[:len(parts)-1] {
		sub, ok := m[p].(map[string]any)
		if !ok {
			sub = map[string]any{}
			m[p] = sub
		}
		m = sub
	}
	m[parts[len(parts)-1]] = v
}
