// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

// Promises holds the engine to five promises from outside it, under seeded
// faults:
//
//	converges: once the faults stop, it reaches the spec, and in any case it
//	           writes nothing more;
//	once:      it never has two of what it made for one object;
//	own:       it never changes or deletes what it did not make;
//	says:      Ready is True only where that is so, each time it is written,
//	           and otherwise it says why; it leaves nothing behind without
//	           saying so;
//	stays:     the address never changes after creation: once the object has
//	           an ID, an edit of a field of its address (descriptor.Kind
//	           AddressFields) is sent nowhere, on any later call.
//
// Reconcile is called directly and no watch events are delivered, so what a
// write of the controller's own queues is not covered here: the reconciler's
// TestOwnWritesDoNotRequeue runs that.
//
// Not covered: kinds not played (named in the output), GraphQL creates and
// rotating tokens among them; repeated creates a taken name refuses, writes
// to Kubernetes, how long a vendor keeps an Idempotency-Key, stale reads and
// two workers on one object. What a kind cannot do is taken from its
// descriptor.
//
// A run that ends unresolved (a create of unknown outcome, or another's
// resource holding the name) is counted apart from one that converges, is
// allowed only where a fault was played that leads there, and is then handed
// to a person, who sets krm.hfl.dev/adopt-id to what was made or, where
// nothing was, removes krm.hfl.dev/creating.
//
// The engine runs on a Kubernetes API (an envtest API server where
// KUBEBUILDER_ASSETS is set, else controller-runtime's fake client) and the
// fake vendor API. Between any two of its calls, on either side, it can be
// killed; a call can fail, be refused, be applied with its answer lost or an
// error (a 5xx on any write, a 4xx on any but a create), or be applied later
// than it was sent, and another can make a resource like the object's just
// before its create, which may then fail. A stall is not played apart from these: to the engine it
// is a lost or a late answer. A 4xx to a create is taken, as HTTP has it, to
// say that nothing was made.
//
// The resource it did not make has the object's own identity where the spec
// cannot give it another (an ID of path fields, numbers or a member alone),
// and a create of it is refused. Where the kind's create replaces what is
// there (a PUT, or the same request as the update), the fake does as such a
// vendor does and lets it, every fourth seed has the other at the object's
// identity, and no other is played between the engine's look and its create,
// which no client can guard. PROMISE_UPSERT=1 has every kind's vendor do
// so, to see what rests on a create being refused.
//
// The spec is changed in one field of it: an ordinary one, or the one that
// names the resource, or one ending _id. Apart from that, a field of the
// address is edited once the object has an ID, and set back when the faults
// stop.
//
// PROMISE_SEEDS sets how many seeds each kind runs, PROMISE_SEED runs one.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	apifake "github.com/highfivelabs/krm-rest-runtime/fake"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

const (
	chaosRounds = 25
	calmRounds  = 8
	faultRate   = 0.12
)

// Promises runs every kind with the crud shape made by a REST create.
func Promises(t *testing.T, typesYAML []byte, vendor *rest.Vendor, hooks map[string][]reconciler.Hook) {
	t.Helper()
	f, err := descriptor.Parse(typesYAML)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []*descriptor.Kind
	var not []string
	for i := range f.Kinds {
		k := &f.Kinds[i]
		if why := notPlayed(k); why != "" {
			not = append(not, k.Kind+"."+k.Group+" ("+why+")")
		} else {
			kinds = append(kinds, k)
		}
	}
	if len(not) > 0 {
		t.Logf("not held to the promises, %d kinds: %s", len(not), strings.Join(not, ", "))
	}
	if len(kinds) == 0 {
		t.Skip("no crud kind to hold to the promises")
	}
	k8s := newKube(t, f, kinds)
	seeds := envInt("PROMISE_SEEDS", 40)
	first := 1
	if one := envInt("PROMISE_SEED", 0); one > 0 {
		first, seeds = one, 1
	}
	for _, k := range kinds {
		t.Run(k.Kind+"."+k.Group, func(t *testing.T) {
			found := map[string][]int{}
			detail := map[string]string{}
			unresolved := map[string]int{}
			converged, resolved, left, cannot := 0, 0, 0, 0
			ran, skipped := 0, ""
			start, calls := time.Now(), 0
			for seed := first; seed < first+seeds; seed++ {
				w := newWorld(f, k, vendor, hooks[k.Kind], k8s, seed)
				if why := w.run(); why != "" {
					skipped = why
					break
				}
				ran++
				calls += w.reconciles
				for p, d := range w.broken {
					if found[p] == nil {
						detail[p] = d + "\n      " + strings.Join(w.trace, "\n      ")
					}
					found[p] = append(found[p], seed)
				}
				switch w.ended {
				case endConverged:
					converged++
				case endResolved:
					resolved++
				case endLeft:
					left++
				case endCannot:
					cannot++
				}
				if w.said != "" {
					unresolved[w.said]++
				}
			}
			if skipped != "" {
				t.Skipf("%s.%s is not held to the promises: %s", k.Kind, k.Group, skipped)
			}
			t.Logf("%d seeds, %d reconciles in %s: %d converged by themselves, %d end where the kind cannot go (a change or an adoption), %d asked a person and were resolved, %d stay beside another's; not Ready when the faults stopped, by reason: %v",
				ran, calls, time.Since(start).Round(time.Millisecond), converged, cannot, resolved, left, unresolved)
			var names []string
			for p := range found {
				names = append(names, p)
			}
			sort.Strings(names)
			for _, p := range names {
				s := found[p]
				t.Errorf("%s: %d of %d seeds, first %v\n    %s", p, len(s), ran, s[:min(len(s), 5)], detail[p])
			}
		})
	}
}

// notPlayed is why a kind is not played; "" when it is.
func notPlayed(k *descriptor.Kind) string {
	switch {
	case k.IsDraft():
		return "a draft"
	case k.Shape != descriptor.CRUD:
		return "not a crud kind"
	case k.SQL != nil:
		return "SQL"
	case k.Element != nil:
		return "an element"
	case k.Unread != "":
		return "not read"
	case k.Adopt != nil:
		return "adopts"
	case k.Rotate != nil:
		return "rotates"
	case k.Create == nil || k.Delete == nil:
		return "no create or no delete"
	case k.Create.GraphQL != nil:
		return "created over GraphQL"
	}
	return ""
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return def
}

// cluster is the Kubernetes API the seeds run on, each in its own namespace.
type kube struct {
	t   *testing.T
	api client.WithWatch // nil: a fake client per seed
}

func newKube(t *testing.T, f *descriptor.File, kinds []*descriptor.Kind) *kube {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Log("KUBEBUILDER_ASSETS is not set: using controller-runtime's fake client, not an API server")
		return &kube{t: t}
	}
	var crds []*apiextensionsv1.CustomResourceDefinition
	add := func(gvk schema.GroupVersionKind, plural string) {
		yes := true
		crds = append(crds, &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: plural + "." + gvk.Group},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: gvk.Group, Scope: apiextensionsv1.NamespaceScoped,
				Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: gvk.Kind, Plural: plural},
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
					Name: gvk.Version, Served: true, Storage: true,
					Subresources: &apiextensionsv1.CustomResourceSubresources{Status: &apiextensionsv1.CustomResourceSubresourceStatus{}},
					Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Type: "object", XPreserveUnknownFields: &yes,
					}},
				}},
			},
		})
	}
	seen := map[string]bool{}
	for _, k := range kinds {
		if name := k.Plural + "." + k.Group; !seen[name] {
			seen[name] = true
			add(k.GVK(), k.Plural)
		}
	}
	add(f.ConnectionGVK(), strings.ToLower(f.ConnectionGVK().Kind)+"s")
	env := &envtest.Environment{CRDs: crds}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	cfg.QPS, cfg.Burst = 1000, 2000
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return &kube{t: t, api: c}
}

// world is one seed: one object, one resource it did not make, and the faults.
type world struct {
	rng    *rand.Rand
	f      *descriptor.File
	k      *descriptor.Kind
	vendor *rest.Vendor
	hooks  []reconciler.Hook
	seed   int
	ns     string

	api *apifake.Server
	srv *httptest.Server
	raw client.WithWatch // the cluster, without faults
	c   client.WithWatch // the engine's, with them

	mu      sync.Mutex
	calm    bool
	dead    bool            // the engine was killed: nothing more of it happens
	inside  bool            // a reconcile is running
	made    map[string]bool // the paths of the resources the engine made
	foreign map[string]any  // the paths of the resources it did not
	late    []func()
	writes  int
	// keys are the answers given to creates that named an Idempotency-Key.
	keys map[string]*httptest.ResponseRecorder

	// allowed: a fault was played that may leave the object unresolved.
	// stranger: another made a resource like the object's during the run;
	// taken: that resource holds the name the object's create would take.
	allowed, stranger, taken bool
	// shared: that resource has the object's own identity, so that a create
	// of the object's lands on it. upsert: the vendor lets it.
	shared, upsert bool
	// create is the last create the fake was sent, to send to another fake.
	create func() *http.Request
	// changed: the spec was changed during the run.
	changed bool

	reconciles int
	broken     map[string]string
	ended      ending
	said       string
	trace      []string
}

// ending is how a run ended.
type ending int

const (
	endBroken    ending = iota // a promise broke, or it could not be played
	endConverged               // it reached the spec, or is gone, by itself
	endResolved                // unresolved, and then resolved by a person
	endLeft                    // unresolved: another's resource holds the name
	endCannot                  // the kind cannot change what was changed
)

func newWorld(f *descriptor.File, k *descriptor.Kind, vendor *rest.Vendor, hooks []reconciler.Hook, cl *kube, seed int) *world {
	w := &world{
		rng: rand.New(rand.NewPCG(uint64(seed), 1962)), //nolint:gosec // G404: a seeded test
		f:   f, k: k, vendor: vendor, hooks: hooks, seed: seed,
		ns:   fmt.Sprintf("s%d-%s", seed, strings.ToLower(k.Kind)),
		made: map[string]bool{}, foreign: map[string]any{}, broken: map[string]string{},
	}
	if len(w.ns) > 63 {
		w.ns = strings.TrimRight(w.ns[:63], "-")
	}
	w.upsert = k.CreateOverwrites() || os.Getenv("PROMISE_UPSERT") != ""
	w.raw = cl.api
	if w.raw == nil {
		mapper := meta.NewDefaultRESTMapper(nil)
		mapper.Add(k.GVK(), meta.RESTScopeNamespace)
		mapper.Add(f.ConnectionGVK(), meta.RESTScopeNamespace)
		mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
		scheme := runtime.NewScheme()
		_ = corev1.AddToScheme(scheme)
		sub := &unstructured.Unstructured{}
		sub.SetGroupVersionKind(k.GVK())
		w.raw = fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithStatusSubresource(sub).Build()
	}
	return w
}

func (w *world) note(format string, args ...any) {
	if len(w.trace) < 60 {
		w.trace = append(w.trace, fmt.Sprintf(format, args...))
	}
}

func (w *world) breaks(promise, format string, args ...any) {
	if _, ok := w.broken[promise]; !ok {
		w.broken[promise] = fmt.Sprintf(format, args...)
	}
}

// fault draws one of kinds, or "" (more often than not).
func (w *world) fault(kinds ...string) string {
	if w.calm || !w.inside || w.rng.Float64() >= faultRate {
		return ""
	}
	x := kinds[w.rng.IntN(len(kinds))]
	if !played(x) {
		return ""
	}
	return x
}

// played says PROMISE_FAULTS leaves the fault in (all, when it is not set).
func played(fault string) bool {
	only := os.Getenv("PROMISE_FAULTS")
	return only == "" || slices.Contains(strings.Split(only, ","), fault)
}

var errInjected = errors.New("injected: the call failed")

// k8s wraps one of the engine's calls to Kubernetes.
func (w *world) k8s(what string, write bool, call func() error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return errInjected
	}
	kinds := []string{"fail", "crash-before"}
	if write {
		kinds = []string{"fail", "lost", "crash-before", "crash-after"}
	}
	x := w.fault(kinds...)
	noted := w.noted()
	if x != "" {
		w.note("%s: %s", what, x)
	}
	// allowed is of the create noted now: a new note starts without it.
	defer func() {
		now := w.noted()
		if now && !noted {
			w.allowed = false
		}
		w.allowed = w.allowed || x != "" && (noted || now)
	}()
	switch x {
	case "fail":
		return errInjected
	case "crash-before":
		w.dead = true
		return errInjected
	}
	err := call()
	switch x {
	case "lost":
		return errInjected
	case "crash-after":
		w.dead = true
		return errInjected
	}
	return err
}

// noted: the object says a create of its own is not recorded yet.
func (w *world) noted() bool {
	u := w.current()
	if u == nil {
		return false
	}
	_, ok := u.GetAnnotations()[reconciler.AnnCreating]
	return ok
}

func (w *world) name() types.NamespacedName {
	return types.NamespacedName{Namespace: w.ns, Name: "sample"}
}

func (w *world) current() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(w.k.GVK())
	if err := w.raw.Get(context.Background(), w.name(), u); err != nil {
		return nil
	}
	return u
}

// engine is the client the reconciler under test uses. Its reads of the
// object are live, as a manager's are: controller-runtime does not cache
// unstructured objects unless it is told to.
func (w *world) engine() client.WithWatch {
	return interceptor.NewClient(w.raw, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			return w.k8s("get "+obj.GetObjectKind().GroupVersionKind().Kind, false, func() error { return c.Get(ctx, key, obj, opts...) })
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			return w.k8s("update", true, func() error { return c.Update(ctx, obj, opts...) })
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			return w.k8s("patch", true, func() error { return c.Patch(ctx, obj, p, opts...) })
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			return w.k8s("create object", true, func() error { return c.Create(ctx, obj, opts...) })
		},
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			return w.k8s("update "+sub, true, func() error {
				err := c.SubResource(sub).Update(ctx, obj, opts...)
				if u, ok := obj.(*unstructured.Unstructured); ok && err == nil {
					w.holds(u) // what is stored, whether or not the engine hears of it
				}
				return err
			})
		},
	})
}

// serve is the vendor's API: the fake, behind the faults.
func (w *world) serve(rw http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	body, _ := io.ReadAll(req.Body)
	if strings.Contains(req.URL.String()+string(body), movedTo) {
		w.breaks("stays", "%s %s %s was sent", req.Method, req.URL.RequestURI(), body)
	}
	write := req.Method != http.MethodGet && req.Method != http.MethodHead
	drop := func() { panic(http.ErrAbortHandler) }
	if w.dead {
		drop()
	}
	creating := req.Method == http.MethodPost && w.noted()
	kinds := []string{"fail", "refuse", "crash-before"}
	if write {
		kinds = []string{"fail", "refuse", "lost", "late", "crash-before", "crash-after", "applied-fail"}
		switch {
		case creating && !w.upsert:
			kinds = append(kinds, "stranger")
		case !creating && (req.Method != http.MethodPut || !w.noted()):
			kinds = append(kinds, "applied-refuse") // never a create: a refusal says nothing was made
		}
	}
	x := w.fault(kinds...)
	if x != "" {
		w.allowed = w.allowed || creating && x != "refuse" || w.noted()
		w.note("%s %s: %s", req.Method, req.URL.Path, x)
	} else if write {
		w.note("%s %s", req.Method, req.URL.Path)
	}
	if x == "stranger" {
		// Another makes one first; its own create may then not get there.
		w.another(req, body)
		if w.rng.IntN(2) == 0 {
			w.note("and %s %s: fail", req.Method, req.URL.Path)
			x = "fail"
		}
	}
	// A create refused because another's resource has the name changes
	// nothing, and is tried again for as long as it has it.
	if write && !w.reads(req) && (!w.taken || !w.creates(req)) {
		w.writes++
	}
	switch x {
	case "fail":
		http.Error(rw, `{"message":"injected"}`, http.StatusInternalServerError)
		return
	case "refuse":
		http.Error(rw, `{"message":"injected"}`, http.StatusUnprocessableEntity)
		return
	case "crash-before":
		w.dead = true
		drop()
	case "late":
		again := req.Clone(context.Background())
		w.late = append(w.late, func() {
			w.note("the late %s %s arrives", again.Method, again.URL.Path)
			w.apply(httptest.NewRecorder(), again, body)
		})
		drop()
	}
	rec := httptest.NewRecorder()
	w.apply(rec, req, body)
	switch x {
	case "applied-fail":
		http.Error(rw, `{"message":"injected"}`, http.StatusInternalServerError)
		return
	case "applied-refuse":
		http.Error(rw, `{"message":"injected"}`, http.StatusUnprocessableEntity)
		return
	case "lost":
		drop()
	case "crash-after":
		w.dead = true
		drop()
	}
	for h, v := range rec.Header() {
		rw.Header()[h] = v
	}
	rw.WriteHeader(rec.Code)
	_, _ = rw.Write(rec.Body.Bytes())
}

// apply has the fake do the request, and notes what it made and whose it
// changed.
func (w *world) apply(rw http.ResponseWriter, req *http.Request, body []byte) {
	// A create sent again under its Idempotency-Key is answered as before and
	// does nothing, as the APIs that take one do. Go's transport sends such a
	// request again by itself when the connection drops.
	if key := req.Header.Get("Idempotency-Key"); key != "" && req.Method == http.MethodPost {
		rec, seen := w.keys[key]
		if !seen {
			rec = httptest.NewRecorder()
			w.applyOnce(rec, req, body)
			if rec.Code < 300 {
				if w.keys == nil {
					w.keys = map[string]*httptest.ResponseRecorder{}
				}
				w.keys[key] = rec
			}
		}
		for h, v := range rec.Header() {
			rw.Header()[h] = v
		}
		rw.WriteHeader(rec.Code)
		_, _ = rw.Write(rec.Body.Bytes())
		return
	}
	w.applyOnce(rw, req, body)
}

// creates says req is the kind's create.
func (w *world) creates(req *http.Request) bool {
	return w.k.Create != nil && req.Method == w.k.Create.Method && matches(w.k.Create.Path, req.URL.Path)
}

// reads says req is the kind's read, sent by POST: it writes nothing.
func (w *world) reads(req *http.Request) bool {
	return w.k.Read.Method == http.MethodPost && req.Method == http.MethodPost && matches(w.k.Read.Path, req.URL.Path)
}

var placeholder = regexp.MustCompile(`\{[^}]+\}`)

// matches says path is one the template names.
func matches(tmpl, path string) bool {
	parts := placeholder.Split(tmpl, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, "[^?]+") + "$").MatchString(path)
}

// refuses says the vendor refuses req: it would make what another's resource
// holds the name of.
func (w *world) refuses(req *http.Request) bool {
	if !w.taken || !w.creates(req) {
		return false
	}
	if !w.shared {
		return w.noted()
	}
	for p := range w.foreign {
		if _, ok := w.api.Get(p); ok {
			return true
		}
	}
	return false
}

// collides says a create of the object's lands on what the create before it
// made, asked of a fake of its own.
func (w *world) collides() bool {
	if w.create == nil {
		return false
	}
	api := apifake.New(w.f)
	api.ServeHTTP(httptest.NewRecorder(), w.create())
	made := len(api.Paths())
	again := httptest.NewRecorder()
	api.ServeHTTP(again, w.create())
	return made > 0 && len(api.Paths()) == made
}

// changes is the fields of the spec a run may change: an ordinary one, and
// those that name a resource.
func (w *world) changes(spec map[string]any) []string {
	var out []string
	if f := changeable(w.k, spec); f != "" {
		out = append(out, f)
	}
	var named []string
	for f, v := range bodyOf(w.k, spec) {
		_, text := v.(string)
		names := strings.HasSuffix(f, "_id") || w.k.ID != nil && (f == w.k.ID.From || f == w.k.ID.Param ||
			strings.Contains(w.k.ID.From, "{"+f+"}"))
		if text && names && !inPath(w.k, f) && !slices.Contains(w.k.AddressFields(), f) && !w.k.IsCreateOnly(f) && !w.k.IsStateField(f) && !slices.Contains(out, f) {
			named = append(named, f)
		}
	}
	sort.Strings(named)
	return append(out, named...)
}

// movedTo is what an address field is edited to: nothing else holds it.
const movedTo = "hfl-moved"

// addressField is the path of one of the sample's address fields that holds
// text, by the seed; nil when it has none.
func (w *world) addressField(spec map[string]any) []string {
	var have [][]string
	for _, f := range w.k.AddressFields() {
		p := strings.Split(f, ".")
		if v, ok, _ := unstructured.NestedString(spec, p...); ok && v != "" {
			have = append(have, p)
		}
	}
	if len(have) == 0 {
		return nil
	}
	return have[(w.seed/2)%len(have)]
}

func hasID(u *unstructured.Unstructured) bool {
	id, _, _ := unstructured.NestedString(u.Object, "status", "id")
	return id != ""
}

// another has someone else make the resource req would, just before it.
func (w *world) another(req *http.Request, body []byte) {
	if w.stranger || w.shared || len(w.live()) > 0 {
		return
	}
	w.stranger = true
	before := w.api.Paths()
	theirs := req.Clone(context.Background())
	theirs.Header.Del("Idempotency-Key")
	theirs.Body = io.NopCloser(bytes.NewReader(body))
	theirs.ContentLength = int64(len(body))
	w.api.ServeHTTP(httptest.NewRecorder(), theirs)
	for _, p := range w.api.Paths() {
		if !slices.Contains(before, p) {
			v, _ := w.api.Get(p)
			w.foreign[p] = normal(v)
			w.taken = w.named()
		}
	}
}

// named: the spec names the resource, so that there is one of a name.
func (w *world) named() bool {
	if w.k.ID.IsTemplate() {
		return true
	}
	for _, f := range []string{idFrom(w.k), idParam(w.k)} {
		if _, ok := w.k.Sample[f]; ok && !inPath(w.k, f) {
			return true
		}
	}
	return false
}

func (w *world) applyOnce(rw http.ResponseWriter, req *http.Request, body []byte) {
	if w.refuses(req) {
		http.Error(rw, `{"message":"the name is taken"}`, http.StatusConflict)
		return
	}
	before := w.api.Paths()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	if w.creates(req) {
		sent := req.Clone(context.Background())
		w.create = func() *http.Request {
			again := sent.Clone(context.Background())
			again.Header.Del("Idempotency-Key")
			again.Body = io.NopCloser(bytes.NewReader(body))
			return again
		}
	}
	answer := httptest.NewRecorder()
	w.api.ServeHTTP(answer, req)
	for h, v := range answer.Header() {
		rw.Header()[h] = v
	}
	rw.WriteHeader(answer.Code)
	_, _ = rw.Write(answer.Body.Bytes())
	if w.shared && w.creates(req) && answer.Code < 300 && len(w.api.Paths()) == len(before) {
		w.breaks("own", "%s %s replaced what it did not make", req.Method, req.URL.Path)
	}
	if req.Method == http.MethodPost || req.Method == http.MethodPut {
		for _, p := range w.api.Paths() {
			if !slices.Contains(before, p) {
				w.made[p] = true
			}
		}
	}
	for p, was := range w.foreign {
		now, ok := w.api.Get(p)
		if !ok {
			w.breaks("own", "%s %s removed %s, which it did not make", req.Method, req.URL.Path, p)
		} else if !reflect.DeepEqual(normal(now), was) {
			w.breaks("own", "%s %s changed %s, which it did not make", req.Method, req.URL.Path, p)
		}
	}
	if live := w.live(); len(live) > 1 {
		w.breaks("once", "two resources of its making for one object: %v", live)
	}
}

func normal(v any) any {
	data, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(data, &out)
	return out
}

// live is the resources the engine made that are there now.
func (w *world) live() []string {
	var out []string
	for _, p := range w.api.Paths() {
		if w.made[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (w *world) reconciler() *reconciler.Reconciler {
	r := &reconciler.Reconciler{
		Client: w.c, Kind: w.k, Vendor: w.vendor, Connection: w.f.ConnectionGVK(), Hooks: w.hooks,
		Kinds: reconciler.KindsByName(w.f),
		Wait:  func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}
	configure(w, r)
	return r
}

// configure sets up what a manager would give the reconciler beside its
// client.
var configure = func(*world, *reconciler.Reconciler) {}

func (w *world) reconcile(r *reconciler.Reconciler) *reconciler.Reconciler {
	w.reconciles++
	w.inside = true
	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: w.name()})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inside = false
	if w.dead {
		// A new process.
		w.dead = false
		w.note("restart")
		return w.reconciler()
	}
	return r
}

// ready is the object's Ready condition.
func ready(u *unstructured.Unstructured) (status, reason, message string) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == "Ready" {
			return fmt.Sprint(m["status"]), fmt.Sprint(m["reason"]), fmt.Sprint(m["message"])
		}
	}
	return "", "", ""
}

func must(err error) {
	if err != nil && !apierrors.IsAlreadyExists(err) {
		panic(fmt.Sprintf("setup: %v", err))
	}
}

// object is the kind's sample.
func (w *world) object(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": w.spec()}}
	u.SetGroupVersionKind(w.k.GVK())
	u.SetNamespace(w.ns)
	u.SetName(name)
	return u
}

func (w *world) spec() map[string]any {
	spec, _ := runtime.DeepCopyJSONValue(map[string]any(w.k.Sample)).(map[string]any)
	if spec == nil {
		spec = map[string]any{}
	}
	return spec
}

// start serves the vendor and makes what an object needs; stop with
// w.srv.Close.
func (w *world) start() {
	ctx := context.Background()
	w.api = apifake.New(w.f)
	w.srv = httptest.NewServer(http.HandlerFunc(w.serve))
	w.srv.Config.ErrorLog = nil
	must(w.raw.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: w.ns}}))
	creds := map[string][]byte{}
	for _, key := range w.vendor.CredentialKeys {
		creds[key] = []byte("test-" + key)
	}
	must(w.raw.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "creds"}, Data: creds}))
	conn := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"baseURL": w.srv.URL, "secretRef": map[string]any{"name": "creds"}}}}
	conn.SetGroupVersionKind(w.f.ConnectionGVK())
	conn.SetNamespace(w.ns)
	conn.SetName("default")
	must(w.raw.Create(ctx, conn))
	w.c = w.engine()
}

// noChange: the descriptor says the kind cannot make a change to field.
func (w *world) noChange(field string) bool {
	return w.k.Update == nil && !w.k.IsActionField(field)
}

// noAdoption: the descriptor says a read cannot show something the spec sets
// (writeOnly), so taking one over needs a write the kind may not take.
func (w *world) noAdoption() bool {
	for f := range bodyOf(w.k, w.spec()) {
		if w.k.IsWriteOnly(f) {
			return true
		}
	}
	return false
}

// run plays the seed; it answers why the kind cannot be played, if it cannot.
func (w *world) run() string {
	ctx := context.Background()
	w.start()
	defer w.srv.Close()
	spec := w.spec()

	// What it did not make: a resource alike in every field, made by another.
	other := w.object("sample")
	names := []string{idFrom(w.k), idParam(w.k)}
	if w.k.ID != nil && w.k.ID.IsTemplate() {
		names = []string{"name"}
	}
	renamed := false
	for _, id := range names {
		if v, ok := spec[id].(string); ok && !inPath(w.k, id) && (!w.upsert || w.seed%4 != 0) {
			_ = unstructured.SetNestedField(other.Object, "other-"+v, "spec", id)
			renamed = true
		}
	}
	must(w.raw.Create(ctx, other))
	w.calm = true
	w.reconcile(w.reconciler())
	got := w.current()
	if status, _, msg := ready(got); status != "True" {
		return "its sample does not reach Ready on the fake: " + msg
	}
	for _, p := range w.live() {
		v, _ := w.api.Get(p)
		w.foreign[p] = normal(v)
	}
	if len(w.foreign) != 1 {
		return fmt.Sprintf("its sample makes %d resources on the fake", len(w.foreign))
	}
	w.shared = !renamed && w.collides()
	w.taken = w.shared && !w.upsert
	w.made, w.trace, w.reconciles, w.writes, w.keys, w.broken = map[string]bool{}, nil, 0, 0, nil, map[string]string{}
	got.SetFinalizers(nil)
	must(w.raw.Update(ctx, got))
	if err := w.raw.Delete(ctx, got); err != nil && !apierrors.IsNotFound(err) {
		must(err)
	}

	must(w.raw.Create(ctx, w.object("sample")))
	w.calm = false
	r := w.reconciler()
	field := ""
	if fields := w.changes(spec); len(fields) > 0 {
		field = fields[(w.seed/3)%len(fields)]
	}
	var moved []string // the address field edited, as a path
	var was any
	address := w.addressField(spec)
	for range chaosRounds {
		r = w.reconcile(r)
		w.mu.Lock()
		if len(w.late) > 0 && w.rng.Float64() < 0.3 {
			w.late[0]()
			w.late = w.late[1:]
		}
		u := w.current()
		switch p := w.rng.Float64(); {
		case u == nil:
		case p >= 0.9 && address != nil && moved == nil && u.GetDeletionTimestamp() == nil && hasID(u):
			moved = address
			was, _, _ = unstructured.NestedFieldCopy(u.Object, append([]string{"spec"}, moved...)...)
			w.note("spec.%s is changed: the resource exists", strings.Join(moved, "."))
			_ = unstructured.SetNestedField(u.Object, movedTo, append([]string{"spec"}, moved...)...)
			must(w.raw.Update(ctx, u))
		case p < 0.03 && u.GetDeletionTimestamp() == nil:
			w.note("the object is deleted")
			must(w.raw.Delete(ctx, u))
		case p < 0.10 && field != "" && !w.changed && u.GetDeletionTimestamp() == nil:
			w.changed = true
			w.note("spec.%s is changed", field)
			_ = unstructured.SetNestedField(u.Object, "changed", "spec", field)
			must(w.raw.Update(ctx, u))
		}
		w.mu.Unlock()
	}

	w.mu.Lock()
	w.calm = true
	for _, f := range w.late {
		f()
	}
	w.late = nil
	w.note("the faults stop")
	if u := w.current(); moved != nil && u != nil && was != nil {
		_ = unstructured.SetNestedField(u.Object, was, append([]string{"spec"}, moved...)...)
		must(w.raw.Update(ctx, u))
	}
	w.mu.Unlock()
	for range calmRounds {
		r = w.reconcile(r)
	}
	w.end(r, field)
	return ""
}

// anothers says msg is about what another's resource holds.
func (w *world) anothers(msg string) bool {
	if w.taken && (strings.Contains(msg, "HTTP 409") || strings.Contains(msg, "already in use")) ||
		w.shared && strings.Contains(msg, "exists already") {
		return true
	}
	for p := range w.foreign {
		if strings.Contains(msg, "exists already ("+path.Base(p)+")") {
			return true
		}
	}
	return false
}

// settle reconciles on, and answers whether nothing more was written.
func (w *world) settle(r *reconciler.Reconciler) (*reconciler.Reconciler, bool) {
	for range calmRounds {
		r = w.reconcile(r)
	}
	before := w.writes
	for range 3 {
		r = w.reconcile(r)
	}
	return r, w.writes == before
}

// end judges where the run ended once the faults stopped.
func (w *world) end(r *reconciler.Reconciler, field string) {
	before := w.writes
	for range 3 {
		r = w.reconcile(r)
	}
	quiet := w.writes == before
	done := func() bool {
		u, live := w.current(), w.live()
		if u == nil {
			if len(live) > 0 && w.k.Stays == "" {
				w.breaks("says", "the object is gone, and %v, which it made, is left", live)
			}
			return true
		}
		if status, _, _ := ready(u); status != "True" {
			return false
		}
		w.holds(u)
		return true
	}
	quietly := func() {
		if !quiet {
			status, reason, msg := "", "", ""
			if u := w.current(); u != nil {
				status, reason, msg = ready(u)
			}
			w.breaks("converges", "still writing after the faults stopped (Ready=%s %s %s)", status, reason, msg)
		}
	}
	quietly()
	if done() {
		if len(w.broken) == 0 {
			w.ended = endConverged
		}
		return
	}
	status, reason, msg := ready(w.current())
	if status != "False" || msg == "" {
		w.breaks("says", "not Ready, and no condition says why")
		return
	}
	w.said = reason
	// What ends it short of the spec: another's resource holds what the spec
	// sets, the kind cannot change what was changed, its deletion waits to
	// be meant, or a create is unresolved, which only some faults lead to.
	cannot := func(reason string) bool {
		return w.changed && w.noChange(field) && reason == "SyncFailed"
	}
	another := w.anothers(msg)
	switch {
	case another:
	case reason == "DeletionProtected" && w.k.Protect != "":
	case cannot(reason):
		if len(w.broken) == 0 {
			w.ended = endCannot
		}
		return
	case reason == reconciler.CreateUnknownReason && w.allowed:
	default:
		w.breaks("converges", "did not reach the spec, and no fault played leads there: %s: %s", reason, msg)
		return
	}
	w.person()
	_, quiet = w.settle(r)
	quietly()
	if done() {
		if len(w.broken) == 0 {
			w.ended = endResolved
		}
		return
	}
	_, reason, msg = ready(w.current())
	another = another || w.anothers(msg) // the note is gone: the refusal shows
	ended := endLeft
	switch {
	case cannot(reason), w.noAdoption() && reason == "SyncFailed" && len(w.live()) == 1:
		ended = endCannot // resolved, and then what the kind cannot do
	case !another && !w.stranger || len(w.live()) > 0:
		w.breaks("converges", "a person could not resolve it: %s: %s", reason, msg)
	}
	if len(w.broken) == 0 {
		w.ended = ended
	}
}

// person answers an unresolved create as its message says to: adopt-id names
// what was made, and where nothing was, the note is removed.
func (w *world) person() {
	w.mu.Lock()
	defer w.mu.Unlock()
	u, live := w.current(), w.live()
	ann := u.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	if _, reason, _ := ready(u); reason == "DeletionProtected" {
		w.note("a person means the deletion")
		ann[reconciler.AnnDeletionPolicy] = reconciler.DeletionPolicyDelete
	}
	switch len(live) {
	case 0:
		w.note("a person removes the note")
		delete(ann, reconciler.AnnCreating)
	case 1:
		id, err := url.PathUnescape(path.Base(live[0]))
		if err != nil {
			id = path.Base(live[0])
		}
		if strings.HasPrefix(id, "body:") {
			// The fake's own name for what a read names in its body.
			id = id[strings.LastIndex(id, ":")+1:]
		}
		w.note("a person sets adopt-id %s", id)
		ann[reconciler.AnnAdoptID] = id
	}
	u.SetAnnotations(ann)
	if err := w.raw.Update(context.Background(), u); err != nil {
		panic(fmt.Sprintf("a person's edit: %v", err))
	}
}

// holds checks a Ready that is True against the vendor as it is now: one
// resource of the object's making, holding each field of the spec where the
// spec has it.
func (w *world) holds(u *unstructured.Unstructured) {
	if status, _, _ := ready(u); status != "True" {
		return
	}
	if u.GetDeletionTimestamp() != nil {
		w.breaks("says", "being deleted, and Ready is True")
		return
	}
	live := w.live()
	if len(live) != 1 {
		w.breaks("says", "Ready is True with %d resources of its making: %v", len(live), live)
		return
	}
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	have, _ := w.api.Get(live[0])
	for f, want := range bodyOf(w.k, spec) {
		if !w.k.IsWriteOnly(f) && !covers(normal(have[f]), normal(want)) {
			w.breaks("says", "Ready is True, and %s has %s %v where spec.%s is %v", live[0], f, have[f], f, want)
		}
	}
}

// covers: have holds all that want sets, each at its own place.
func covers(have, want any) bool {
	m, ok := want.(map[string]any)
	if !ok {
		return reflect.DeepEqual(have, want)
	}
	h, ok := have.(map[string]any)
	for f, v := range m {
		if !ok || !covers(h[f], v) {
			return false
		}
	}
	return ok
}

func idFrom(k *descriptor.Kind) string {
	if k.ID == nil {
		return ""
	}
	return k.ID.From
}

func idParam(k *descriptor.Kind) string {
	if k.ID == nil {
		return ""
	}
	return k.ID.Param
}
