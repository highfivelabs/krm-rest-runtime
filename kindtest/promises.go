// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

// Promises holds the engine to four promises from outside it, under seeded
// faults:
//
//	converges: once the faults stop, it reaches the spec, then writes nothing;
//	once:      it never has two of what it made for one object;
//	own:       it never changes or deletes what it did not make;
//	says:      Ready is True only where that is so, and otherwise it says why;
//	           it leaves nothing behind without saying so.
//
// The engine runs on a Kubernetes API (an envtest API server where
// KUBEBUILDER_ASSETS is set, else controller-runtime's fake client) and the
// fake vendor API. Between any two of its calls, on either side, it can be
// killed; a call can fail, be refused, be applied with its answer lost, or be
// applied later than it was sent. A stall is not played apart from these: to the engine it
// is a lost or a late answer.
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
	"os"
	"reflect"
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
	for i := range f.Kinds {
		k := &f.Kinds[i]
		if k.Shape == descriptor.CRUD && !k.IsDraft() && k.SQL == nil && k.Element == nil && k.Unread == "" &&
			k.Adopt == nil && k.Rotate == nil && k.Create != nil && k.Create.GraphQL == nil && k.Delete != nil {
			kinds = append(kinds, k)
		}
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
			said := map[string]int{}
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
				if w.said != "" {
					said[w.said]++
				}
			}
			if skipped != "" {
				t.Skip(skipped)
			}
			t.Logf("%d seeds, %d reconciles in %s; ended not Ready, saying why: %v", ran, calls, time.Since(start).Round(time.Millisecond), said)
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

	reconciles int
	broken     map[string]string
	said       string
	trace      []string
}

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
	if x != "" {
		w.note("%s: %s", what, x)
	}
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
			return w.k8s("update "+sub, true, func() error { return c.SubResource(sub).Update(ctx, obj, opts...) })
		},
	})
}

// serve is the vendor's API: the fake, behind the faults.
func (w *world) serve(rw http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	body, _ := io.ReadAll(req.Body)
	write := req.Method != http.MethodGet && req.Method != http.MethodHead
	drop := func() { panic(http.ErrAbortHandler) }
	if w.dead {
		drop()
	}
	kinds := []string{"fail", "refuse", "crash-before"}
	if write {
		kinds = []string{"fail", "refuse", "lost", "late", "crash-before", "crash-after"}
	}
	x := w.fault(kinds...)
	if x != "" {
		w.note("%s %s: %s", req.Method, req.URL.Path, x)
	} else if write {
		w.note("%s %s", req.Method, req.URL.Path)
	}
	if write {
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

func (w *world) applyOnce(rw http.ResponseWriter, req *http.Request, body []byte) {
	before := w.api.Paths()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	w.api.ServeHTTP(rw, req)
	if req.Method == http.MethodPost {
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

// run plays the seed; it answers why the kind cannot be played, if it cannot.
func (w *world) run() string {
	ctx := context.Background()
	w.api = apifake.New(w.f)
	w.srv = httptest.NewServer(http.HandlerFunc(w.serve))
	w.srv.Config.ErrorLog = nil
	defer w.srv.Close()

	must := func(err error) {
		if err != nil && !apierrors.IsAlreadyExists(err) {
			panic(fmt.Sprintf("setup: %v", err))
		}
	}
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

	spec := runtime.DeepCopyJSONValue(map[string]any(w.k.Sample)).(map[string]any)
	if spec == nil {
		spec = map[string]any{}
	}
	object := func(name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": runtime.DeepCopyJSONValue(spec)}}
		u.SetGroupVersionKind(w.k.GVK())
		u.SetNamespace(w.ns)
		u.SetName(name)
		return u
	}

	// What it did not make: a resource alike in every field, made by another.
	w.c = w.engine()
	other := object("sample")
	names := []string{idFrom(w.k), idParam(w.k)}
	if w.k.ID != nil && w.k.ID.IsTemplate() {
		names = []string{"name"}
	}
	for _, id := range names {
		if v, ok := spec[id].(string); ok && !inPath(w.k, id) {
			_ = unstructured.SetNestedField(other.Object, "other-"+v, "spec", id)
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
	w.made, w.trace, w.reconciles, w.writes, w.keys = map[string]bool{}, nil, 0, 0, nil
	got.SetFinalizers(nil)
	must(w.raw.Update(ctx, got))
	if err := w.raw.Delete(ctx, got); err != nil && !apierrors.IsNotFound(err) {
		must(err)
	}

	must(w.raw.Create(ctx, object("sample")))
	w.calm = false
	r := w.reconciler()
	changed := false
	field := changeable(w.k, spec)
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
		case p < 0.03 && u.GetDeletionTimestamp() == nil:
			w.note("the object is deleted")
			must(w.raw.Delete(ctx, u))
		case p < 0.10 && field != "" && !changed && u.GetDeletionTimestamp() == nil:
			changed = true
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
	w.mu.Unlock()
	for range calmRounds {
		r = w.reconcile(r)
	}
	before := w.writes
	for range 3 {
		r = w.reconcile(r)
	}
	quiet := w.writes == before

	u, live := w.current(), w.live()
	if u == nil {
		if len(live) > 0 && w.k.Stays == "" {
			w.breaks("says", "the object is gone, and %v, which it made, is left", live)
		}
		return ""
	}
	status, reason, msg := ready(u)
	switch {
	case !quiet && (status == "True" || reason == ""):
		w.breaks("converges", "still writing after the faults stopped (Ready=%s %s %s)", status, reason, msg)
	case status == "True" && u.GetDeletionTimestamp() != nil:
		w.breaks("says", "being deleted, and Ready is True")
	case status == "True" && len(live) != 1:
		w.breaks("says", "Ready is True with %d resources of its making: %v", len(live), live)
	case status == "True" && field != "":
		v, _ := w.api.Get(live[0])
		want, _, _ := unstructured.NestedString(u.Object, "spec", field)
		if text, _ := json.Marshal(v); !strings.Contains(string(text), strconv.Quote(want)) {
			w.breaks("converges", "Ready is True, and %s does not hold spec.%s=%q: %s", live[0], field, want, text)
		}
	case status != "True" && (status != "False" || msg == ""):
		w.breaks("says", "not Ready, and no condition says why")
	case status != "True":
		w.said = reason
	}
	return ""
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
