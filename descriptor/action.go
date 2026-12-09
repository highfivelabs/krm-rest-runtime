// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"fmt"
	"strings"
)

// Action is how a kind applies a change to some of its fields where the
// API changes them by calls of their own rather than by its update:
// DigitalOcean's droplet is resized by POST /v2/droplets/{droplet_id}/actions
// {"type": "resize", "size": "s-2vcpu-4gb"}, renamed by the same POST with
// {"type": "rename", "name": ...}, and has no update at all.
//
// When a read finds one of Fields different from the spec, the action's
// Calls are made in order, on the item's path parameters, and nothing else
// is sent for those fields: the update (if the kind has one) leaves them
// out. A kind with actions and no update can be changed only through them;
// a change to any other field is drift that re-creating the object applies.
type Action struct {
	// Fields are the spec fields (dotted inside objects) whose change the
	// calls apply. A field is in one action at most.
	Fields []string `json:"fields"`
	// Calls are made in order. Each sends its Request (filled from the
	// spec, the path parameters and {current.field}, the resource as read
	// just before) or its fixed Body; a call with When is made only where
	// the resource has those values (power a droplet off before a resize
	// only if it is on, and on again after).
	Calls []Op `json:"calls"`
}

// Await says that a call answers an operation the API carries on with
// after answering (DigitalOcean's actions: {"action": {"id": 36804636,
// "status": "in-progress"}}), and that the call is done only when the
// operation is: its status is read until it is one of Done, and one of
// Failed fails the call.
type Await struct {
	// ID is where the call's answer holds the operation's ID, as a slash
	// path (action/id). An answer with none has nothing to wait for.
	ID string `json:"id"`
	// Path reads the operation: a path whose {id} is the ID
	// (/v2/actions/{id}).
	Path string `json:"path"`
	// Status is where that read's answer holds the status (action/status).
	Status string `json:"status"`
	// Done and Failed are the statuses that end the wait, compared
	// ignoring case; any other is waited on.
	Done   []string `json:"done"`
	Failed []string `json:"failed,omitempty"`
	// Timeout is how long to wait, in seconds (default 600). An operation
	// still running then fails the sync, which is tried again later.
	Timeout int `json:"timeout,omitempty"`
}

func (a *Await) validate() error {
	if a.ID == "" || a.Status == "" || len(a.Done) == 0 || !strings.Contains(a.Path, "{id}") {
		return fmt.Errorf("await needs id, a path with {id}, status and done")
	}
	if a.Timeout < 0 {
		return fmt.Errorf("await.timeout is seconds, not negative")
	}
	return nil
}

// AwaitTimeoutDefault is Await.Timeout's default, in seconds.
const AwaitTimeoutDefault = 600

// Is reports whether status is one of list, ignoring case.
func (a *Await) Is(list []string, status string) bool {
	for _, s := range list {
		if strings.EqualFold(s, status) {
			return true
		}
	}
	return false
}

// TimeoutSeconds is Timeout, or its default.
func (a *Await) TimeoutSeconds() int {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return AwaitTimeoutDefault
}

// ActionFields are the fields every action applies.
func (k *Kind) ActionFields() []string {
	var out []string
	for _, a := range k.Actions {
		out = append(out, a.Fields...)
	}
	return out
}

// IsActionField reports whether a spec field (dotted) is applied by an
// action.
func (k *Kind) IsActionField(field string) bool {
	for _, f := range k.ActionFields() {
		if f == field {
			return true
		}
	}
	return false
}

// actionOps are every action's calls, in order.
func (k *Kind) actionOps() []*Op {
	var out []*Op
	for i := range k.Actions {
		for j := range k.Actions[i].Calls {
			out = append(out, &k.Actions[i].Calls[j])
		}
	}
	return out
}

// isActionOp reports whether op is one of the kind's action calls.
func (k *Kind) isActionOp(op *Op) bool {
	for _, a := range k.actionOps() {
		if a == op {
			return true
		}
	}
	return false
}

// Matches reports whether the resource as read (cur) has every value When
// names: dotted fields, compared as text ignoring case; a field named
// spec.<field> is the spec's (body), so that one action can turn a feature
// on or off by the value asked for (DigitalOcean's enable_backups and
// disable_backups). A call with no When is always made.
func (op *Op) Matches(cur, body map[string]any) bool {
	for f, want := range op.When {
		from := cur
		if s, ok := strings.CutPrefix(f, "spec."); ok {
			from, f = body, s
		}
		got := Dig(from, strings.ReplaceAll(f, ".", "/"))
		if got == nil || !strings.EqualFold(Text(got), want) {
			return false
		}
	}
	return true
}

func (k *Kind) validateActions() error {
	for _, op := range k.ops() {
		if (op.Merge || op.Then != nil) && (op != k.Update || k.IsGraphQL()) {
			return fmt.Errorf("%s %s: merge and then are for a REST update", op.Method, op.Path)
		}
		if t := op.Then; t != nil && (t.Method == "" || t.Path == "" || t.Lookup != nil && len(t.Lookup.Match) == 0) {
			return fmt.Errorf("%s %s: then needs method and path, and a lookup needs match", op.Method, op.Path)
		}
		if len(op.When) > 0 && !k.isActionOp(op) {
			return fmt.Errorf("%s %s: when is for an action's call", op.Method, op.Path)
		}
		creates := k.Shape == CRUD && op == k.Create
		if op.Await != nil && !k.isActionOp(op) && !k.assocOp(op) && !creates {
			return fmt.Errorf("%s %s: await is for an action's call, a crud kind's create, or an assoc's create or delete", op.Method, op.Path)
		}
		if op.Await != nil && (k.assocOp(op) || creates) {
			if err := op.Await.validate(); err != nil {
				return fmt.Errorf("%s %s: %w", op.Method, op.Path, err)
			}
		}
	}
	if len(k.Actions) == 0 {
		return nil
	}
	if k.Shape != CRUD && k.Shape != Upsert && k.Shape != Settings {
		return fmt.Errorf("actions are for crud, upsert and settings kinds")
	}
	if k.IsGraphQL() || k.SQL != nil || k.Element != nil || k.Order != nil || k.Unread != "" {
		return fmt.Errorf("actions are for REST kinds of their own that are read")
	}
	seen := map[string]bool{}
	for i, a := range k.Actions {
		if len(a.Fields) == 0 || len(a.Calls) == 0 {
			return fmt.Errorf("actions[%d]: needs fields and calls", i)
		}
		for _, f := range a.Fields {
			switch {
			case seen[f]:
				return fmt.Errorf("actions[%d]: %s is in another action", i, f)
			case k.IsCreateOnly(f):
				return fmt.Errorf("actions[%d]: %s is create-only", i, f)
			case k.IsStateField(f):
				return fmt.Errorf("actions[%d]: %s is the state field", i, f)
			}
			for _, p := range k.Params {
				if p.Field == f {
					return fmt.Errorf("actions[%d]: %s fills a path parameter", i, f)
				}
			}
			seen[f] = true
		}
		for j := range a.Calls {
			c := &a.Calls[j]
			where := fmt.Sprintf("actions[%d].calls[%d]", i, j)
			if c.Method == "" || c.Path == "" {
				return fmt.Errorf("%s: needs method and path", where)
			}
			if c.Find != nil || c.Raw != "" || c.Whole || c.GraphQL != nil || len(c.Absent) > 0 || len(c.GoneIf) > 0 || c.SendBody || c.Carry != nil {
				return fmt.Errorf("%s: a call sends its request or body: no find, raw, whole, graphql, absent, goneIf, sendBody or carry", where)
			}
			if c.Request != nil && c.Body != nil {
				return fmt.Errorf("%s: request or body, not both", where)
			}
			if aw := c.Await; aw != nil {
				if err := aw.validate(); err != nil {
					return fmt.Errorf("%s: %w", where, err)
				}
			}
		}
	}
	return nil
}
