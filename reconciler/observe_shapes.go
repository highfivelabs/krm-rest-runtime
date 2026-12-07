// SPDX-License-Identifier: Apache-2.0

package reconciler

// Observing the shapes that have no single read to compare: an element of
// another resource's list, an association, a whole set, and the SQL kinds.
// Their sync already decides, from what it reads, whether anything needs
// writing; observe runs that same sync with an API client that sends only
// the kind's reads and refuses everything else before it leaves. A sync
// that ends without a refusal would have written nothing: the spec is
// what the API holds. One that is refused reports the call it would have
// made, as drift.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
	"github.com/highfivelabs/krm-rest-runtime/sqlapi"
)

// WouldWrite is the error an observed object's sync gets when it tries a
// call that could change the API. The call was not sent.
type WouldWrite struct {
	// Call names it without its values: "PUT /teams/{id}/members", a SQL
	// statement's leading keywords, a GraphQL operation.
	Call string
}

func (e *WouldWrite) Error() string {
	return "managing it would send " + e.Call + " (not sent: the object is observed)"
}

// observeBySync observes an Element, Assoc, Set or SQL kind: its own sync,
// sending only reads.
func (r *Reconciler) observeBySync(ctx context.Context, api *rest.Client, obj *unstructured.Unstructured, params map[string]string, spec, resolved map[string]any) (ctrl.Result, error) {
	k := r.Kind
	body, err := r.body(ctx, obj, spec)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	hash := bodyHash(body)
	guard := guardReads(api, k)
	prev, _, _ := unstructured.NestedString(obj.Object, "status", "appliedHash")
	var obs map[string]any
	switch {
	case k.Element != nil:
		obs, _, err = r.syncElement(ctx, api, params, body, applied(obj))
	case k.Shape == descriptor.Assoc:
		obs, _, err = r.syncAssoc(ctx, api, params, body, applied(obj))
	case k.Shape == descriptor.SetShape:
		obs, _, err = r.syncSet(ctx, api, params, body, applied(obj), prev == "")
	case k.SQL != nil:
		obs, _, err = r.syncSQL(withAdopting(ctx, obj), api, params, body, applied(obj), sqlStatusOf(obj, hash))
	default:
		return r.fail(ctx, obj, "ObserveUnsupported", fmt.Errorf("%s has no observe of its own shape", k.Kind), params)
	}
	// What the guard refused counts however the sync took the refusal.
	if refused := guard.refusedCalls(); len(refused) > 0 {
		return r.observedSync(ctx, obj, params, resolved, nil, refused)
	}
	switch {
	case errors.Is(err, rest.ErrNotFound):
		return r.fail(ctx, obj, "NotFound", err, params)
	case err != nil:
		return r.fail(ctx, obj, "ReadFailed", err, params)
	}
	if obs == nil {
		obs = map[string]any{}
	}
	return r.observedSync(ctx, obj, params, resolved, obs, nil)
}

// observedSync records an observed sync: drift is the calls it would have
// made, if any.
func (r *Reconciler) observedSync(ctx context.Context, obj *unstructured.Unstructured, params map[string]string, resolved, obs map[string]any, drift []string) (ctrl.Result, error) {
	if resolved != nil {
		if st, _ := obj.Object["status"].(map[string]any); st == nil {
			obj.Object["status"] = map[string]any{}
		}
		if err := unstructured.SetNestedMap(obj.Object, resolved, "status", "resolvedRefs"); err != nil {
			return ctrl.Result{}, err
		}
	}
	return r.observed(ctx, obj, params, obs, drift, nil)
}

// guardReads makes api send only what k reads with: GET and HEAD, the
// method and path of each of its read calls, a GraphQL query (never a
// mutation), and a SQL statement that only reads. Anything else fails
// with *WouldWrite before it is sent. Calls it cannot tell are refused:
// a read refused shows as drift, a write let through would be a write.
func guardReads(api *rest.Client, k *descriptor.Kind) *readGuard {
	hc := http.Client{}
	if api.HTTP != nil {
		hc = *api.HTTP
	}
	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	g := &readGuard{next: next, kind: k, reads: readCalls(k)}
	hc.Transport = g
	api.HTTP = &hc
	return g
}

type readCall struct {
	method string
	path   *regexp.Regexp
}

// readCalls are k's REST calls that only read, as method and path.
func readCalls(k *descriptor.Kind) []readCall {
	ops := []*descriptor.Op{&k.Read}
	if k.Adopt != nil {
		ops = append(ops, &k.Adopt.Op)
	}
	if k.ID != nil && k.ID.Find != nil {
		ops = append(ops, &k.ID.Find.Op)
	}
	if st := k.Set; st != nil {
		if st.ReadEach != nil {
			ops = append(ops, st.ReadEach)
		}
		if st.Holder != nil {
			ops = append(ops, &st.Holder.Read)
		}
	}
	var out []readCall
	for _, op := range ops {
		if op.GraphQL != nil || op.Method == "" || op.Path == "" {
			continue
		}
		out = append(out, readCall{method: strings.ToUpper(op.Method), path: pathPattern(op.Path)})
	}
	return out
}

var placeholderRE = regexp.MustCompile(`\{[^}]*\}`)

// pathPattern matches the end of a request's path against an op's path
// template, each {placeholder} one or more characters of one segment.
func pathPattern(tmpl string) *regexp.Regexp {
	tmpl, _, _ = strings.Cut(tmpl, "?")
	parts := placeholderRE.Split(tmpl, -1)
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(strings.Join(parts, `[^/]+`) + `$`)
}

type readGuard struct {
	next  http.RoundTripper
	kind  *descriptor.Kind
	reads []readCall

	mu      sync.Mutex
	refused []string
}

func (g *readGuard) refuse(call string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.refused {
		if c == call {
			return &WouldWrite{Call: call}
		}
	}
	g.refused = append(g.refused, call)
	return &WouldWrite{Call: call}
}

func (g *readGuard) refusedCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.refused...)
}

var mutationRE = regexp.MustCompile(`\bmutation\b`)

func (g *readGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	method := strings.ToUpper(req.Method)
	if method == http.MethodGet || method == http.MethodHead {
		return g.next.RoundTrip(req)
	}
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = b
		req.Body = io.NopCloser(bytes.NewReader(b))
	}
	path := req.URL.EscapedPath()
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	if q, ok := m["query"].(string); ok && g.graphQL(path) {
		if mutationRE.MatchString(q) {
			op, _ := m["operationName"].(string)
			return nil, g.refuse("GraphQL mutation " + op)
		}
		return g.next.RoundTrip(req)
	}
	if stmt, ok := m["statement"].(string); ok && g.kind.SQL != nil {
		if !g.sqlRead(stmt) {
			return nil, g.refuse("SQL " + sqlapi.What(stmt))
		}
		return g.next.RoundTrip(req)
	}
	for _, rc := range g.reads {
		if rc.method == method && rc.path.MatchString(path) {
			return g.next.RoundTrip(req)
		}
	}
	return nil, g.refuse(method + " " + path)
}

// graphQL reports whether path is one of the kind's GraphQL endpoints.
func (g *readGuard) graphQL(path string) bool {
	k := g.kind
	ops := []*descriptor.Op{&k.Read, k.Create, k.Update, k.Delete}
	for _, op := range ops {
		if op != nil && op.GraphQL != nil && strings.HasSuffix(path, op.Path) {
			return true
		}
	}
	return false
}

// sqlRead reports whether stmt only reads: SHOW, DESCRIBE, SELECT, or a
// statement of the verb of one of the kind's own reads (a CALL of a
// procedure that answers what the API holds).
func (g *readGuard) sqlRead(stmt string) bool {
	verb := statementVerb(stmt)
	switch verb {
	case "SHOW", "DESCRIBE", "DESC", "SELECT":
		return true
	case "":
		return false
	}
	for _, rd := range g.kind.SQL.Read {
		if statementVerb(rd.Statement) == verb {
			return true
		}
	}
	return false
}

// statementVerb is a statement's first keyword, and for a CALL the
// procedure's name: "CALL SYSTEM$GET_TAG".
func statementVerb(stmt string) string {
	f := strings.Fields(stmt)
	if len(f) == 0 {
		return ""
	}
	verb := strings.ToUpper(f[0])
	if verb == "CALL" && len(f) > 1 {
		proc, _, _ := strings.Cut(f[1], "(")
		verb += " " + strings.ToUpper(proc)
	}
	return verb
}
