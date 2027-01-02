// SPDX-License-Identifier: Apache-2.0

// Package reconciler is the one controller every generated kind runs on. It
// works on unstructured objects, so a vendor repository ships no Go types:
// types.yaml says how each kind maps onto the API, and the CRD says what its
// spec may hold.
//
// Spec fields keep the vendor API's own names, so the vendor's API reference
// applies field for field. Path parameters are top-level spec fields too.
// spec.secretRefs fills body fields from Secrets: {"<field>": {name, key}},
// whose values never show in the status or a log (hidden.go);
// spec.fieldRefs fills spec fields from other objects (refs.go).
//
// The object is namespaced; it reaches the vendor through the Connection
// named in spec.connectionRef.name (default "default") in its namespace.
package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// Resync is how often a Ready object is read again to catch drift.
var Resync = 10 * time.Minute

// ResyncJitter is how much later than Resync, at most, as a part of it, an
// object is read again: objects made together (a manager's start reads
// them all) then spread out rather than come back together every Resync.
var ResyncJitter = 0.1

// resyncAfter is Resync and its jitter.
func resyncAfter() time.Duration {
	return Resync + jitter(time.Duration(float64(Resync)*ResyncJitter))
}

// jitter is a random wait of less than most (0 where most is not above
// it), which spreads out objects that would else come back together.
func jitter(most time.Duration) time.Duration {
	if most <= 0 {
		return 0
	}
	return rand.N(most) //nolint:gosec // G404: spreads requeues out; nothing secret depends on it
}

// NotFoundRecheck is the total time the reconciler polls with backoff to
// read a CRUD object again when a read finds nothing, before treating it as
// deleted outside Kubernetes. APIs that answer reads from a replica can
// answer 404 for several seconds right after a write (HFL-619, HFL-653);
// 0 turns the recheck off.
var NotFoundRecheck = 8 * time.Second

// Hook changes a request body before it is sent (GitHub's secrets are
// encrypted with the repository's public key, for example).
type Hook func(ctx context.Context, c *rest.Client, k *descriptor.Kind, params map[string]string, body map[string]any) error

// Reconciler reconciles every object of one kind.
type Reconciler struct {
	Client     client.Client
	Kind       *descriptor.Kind
	Vendor     *rest.Vendor
	Connection schema.GroupVersionKind
	Hooks      []Hook
	// Kinds maps the vendor's kind names to their GVKs, for spec.fieldRefs
	// that name a kind without its apiVersion (KindsByName).
	Kinds map[string]schema.GroupVersionKind
	// NewClient lets tests point the reconciler at a fake API.
	NewClient func(v *rest.Vendor, baseURL string, creds map[string]string) *rest.Client
	// Wait replaces the wait between NotFoundRecheck's reads (nil: wait d).
	// A replay of recorded calls does not wait: the recording already has
	// the answers the waits were for.
	Wait func(ctx context.Context, d time.Duration) error
	// Now replaces the clock a wait for an object's status is timed by
	// (nil: time.Now).
	Now func() time.Time
}

func (r *Reconciler) finalizer() string { return r.Kind.Group + "/finalizer" }

// Annotations an object may carry, the same for every kind. They let an
// object take over a resource that exists already, as a Terraform
// offramp does, without making or deleting anything.
const (
	// AnnAdoptID names the existing resource a CRUD kind's object stands
	// for, by the ID status.id would hold (the item path's ID parameter).
	// Read while status.id is empty: the first reconcile reads the resource
	// by it, rather than creating one, and records it in status.id. A kind
	// whose path is all spec fields (an upsert, a settings kind) needs
	// none: it is read before it is written. Set or changed after a create
	// of unknown outcome, it says which resource that create made
	// (creating.go).
	AnnAdoptID = "krm.hfl.dev/adopt-id"
	// AnnDeletionPolicy says what deleting the object does to the
	// resource: "abandon" leaves it (the finalizer goes, no delete is
	// sent, and neither the Connection nor the objects it refers to need
	// to exist); "delete", or none, deletes it, except on a protected kind
	// (descriptor.Kind.Protect), which deletes only with "delete". Any
	// other value is a mistake, and the object is held (annotationErr).
	AnnDeletionPolicy = "krm.hfl.dev/deletion-policy"
	// AnnReconcilePolicy says what the controller may do with the
	// resource (relocate.go): "manage" (the default) reads and writes it;
	// "observe" only reads it and reports how the spec differs
	// (status.drift); "pause" sends nothing at all. An object that is
	// observed or paused is never deleted in the API: its deletion
	// releases the resource, as abandon does. Any other value is a
	// mistake, and the object is held (annotationErr).
	AnnReconcilePolicy = "krm.hfl.dev/reconcile-policy"
	// AnnAdoptState is what the object that managed the resource before
	// (on another cluster) knew and a read cannot show: a JSON object of
	// its status fields, written by whatever moves the resource, not by
	// people. Read while this object has written nothing itself. The
	// fields used are in adoptState.
	AnnAdoptState = "krm.hfl.dev/adopt-state"
)

// The values of krm.hfl.dev/deletion-policy.
const (
	DeletionPolicyAbandon = "abandon"
	DeletionPolicyDelete  = "delete"
)

// SetupWithManager registers the controller.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Kind.IsDraft() {
		return errors.New(r.Kind.DraftReason())
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(r.Kind.GVK())
	return ctrl.NewControllerManagedBy(mgr).For(u, builder.WithPredicates(r.events())).Named(strings.ToLower(r.Kind.Kind + "." + r.Kind.Group)).Complete(r)
}

// Reconcile drives one object toward its spec. The error it returns is
// logged by the controller, so it holds no value from a Secret (hidden.go).
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx, h := withHidden(ctx)
	res, err := r.reconcile(ctx, req)
	return res, h.err(err)
}

func (r *Reconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if r.Kind.IsDraft() {
		// Its calls are guesses: nothing is sent, ever.
		return ctrl.Result{}, reconcile.TerminalError(errors.New(r.Kind.DraftReason()))
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(r.Kind.GVK())
	if err := r.Client.Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	ctx = withStored(ctx, obj)
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
	if spec == nil {
		spec = map[string]any{}
	}
	if err := annotationErr(obj); err != nil {
		// A value it does not know is never acted on: nothing is sent,
		// and a deletion waits (the finalizer stays) until it is fixed.
		return r.paused(ctx, obj, "InvalidAnnotation", err.Error()+": nothing is read, written or deleted until it is fixed")
	}
	deleting := !obj.GetDeletionTimestamp().IsZero()
	policy := ReconcilePolicyOf(obj)
	if deleting && (obj.GetAnnotations()[AnnDeletionPolicy] == DeletionPolicyAbandon || policy != PolicyManage) {
		// Released: nothing is sent, so nothing it needs (the Connection,
		// the objects it refers to) has to be there any more.
		if controllerutil.RemoveFinalizer(obj, r.finalizer()) {
			return ctrl.Result{}, r.Client.Update(ctx, obj)
		}
		return ctrl.Result{}, nil
	}
	if policy == PolicyPause {
		return r.paused(ctx, obj, "ReconcilePolicyPause", AnnReconcilePolicy+" is pause: nothing is read or written until it is removed")
	}
	resolved, err := r.resolveRefs(ctx, obj, spec, deleting)
	if err != nil {
		var w *waitErr
		if !errors.As(err, &w) {
			return r.fail(ctx, obj, "InvalidSpec", err, nil)
		}
		if deleting && neverSynced(obj) {
			// Nothing was made, so nothing is deleted.
			if controllerutil.RemoveFinalizer(obj, r.finalizer()) {
				return ctrl.Result{}, r.Client.Update(ctx, obj)
			}
			return ctrl.Result{}, nil
		}
		return r.waitForRef(ctx, obj, w)
	}
	if ctx, err = r.useAddress(ctx, obj, spec); err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	api, err := r.apiClient(ctx, obj, spec)
	if err != nil {
		return r.fail(ctx, obj, "ConnectionError", err, nil)
	}
	params, err := r.params(obj, spec)
	if err != nil && deleting && len(hiddenFrom(ctx).refs) > 0 {
		err = fmt.Errorf("%w: its reference is refused, so set the field itself, or annotate %s: %s to leave the resource", err, AnnDeletionPolicy, DeletionPolicyAbandon)
	}
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	if err := r.takeAnswer(ctx, api, obj, params); err != nil {
		return r.fail(ctx, obj, CreateUnknownReason, err, nil)
	}

	if deleting {
		if !controllerutil.ContainsFinalizer(obj, r.finalizer()) {
			return ctrl.Result{}, nil
		}
		if err := r.takeBeforeDelete(ctx, api, obj, params); err != nil {
			return r.fail(ctx, obj, CreateUnknownReason, err, nil)
		}
		if r.Kind.Protect != "" && obj.GetAnnotations()[AnnDeletionPolicy] != DeletionPolicyDelete && !neverSynced(obj) {
			return r.protected(ctx, obj, params)
		}
		specBody := func() (map[string]any, error) { return r.body(ctx, obj, spec) }
		del := r.delete
		if r.Kind.Shape == descriptor.SetShape {
			del = func(ctx context.Context, api *rest.Client, params map[string]string, prev map[string]any, spec func() (map[string]any, error)) error {
				if neverSynced(obj) {
					return nil // nothing was added
				}
				if r.Kind.Set.Holder != nil {
					return DeleteHolder(ctx, api, r.Kind, params) // the elements go with it
				}
				if _, ok := prev[r.Kind.Set.Field]; ok {
					return DeleteSet(ctx, api, r.Kind, params, prev) // the elements last applied
				}
				body, err := spec()
				if err != nil {
					return err
				}
				return DeleteSet(ctx, api, r.Kind, params, body)
			}
		}
		if r.Kind.SQL != nil {
			del = func(ctx context.Context, api *rest.Client, params map[string]string, prev map[string]any, _ func() (map[string]any, error)) error {
				if r.Kind.SQL.PerField() {
					params[sqlAppliedKey] = strings.Join(appliedFields(obj), ",")
				}
				return r.deleteSQL(ctx, api, params, spec, prev)
			}
		}
		if r.Kind.Rotate != nil {
			// The tokens it replaced go; the last one only where the spec
			// says so, else it is left to expire (delete_on_destroy).
			del = func(ctx context.Context, api *rest.Client, params map[string]string, prev map[string]any, specBody func() (map[string]any, error)) error {
				if err := r.retire(ctx, api, obj, params); err != nil {
					return err
				}
				if !r.deleteOnDelete(spec) {
					return nil
				}
				return r.delete(ctx, api, params, prev, specBody)
			}
		}
		if r.Kind.Shape == descriptor.CRUD && r.Kind.Create != nil && createPending(obj) {
			// What the create made, if anything, is not known: hold the
			// object, naming what holds what the spec sets where that can
			// be looked for. Nothing is deleted on a match alone.
			cause := errCreateUnknown
			if r.Kind.ID.Find != nil && params[r.Kind.ID.Param] == "" {
				var id string
				id, cause = r.lookedFor(ctx, api, params, specBody)
				body, berr := specBody()
				if id != "" && berr == nil && r.acceptedUnique(obj, api, params, body) {
					// The object's: recorded before it is deleted, so that a
					// retry knows what is gone.
					status, _, _ := unstructured.NestedMap(obj.Object, "status")
					if status == nil {
						status = map[string]any{}
					}
					status["id"] = id
					if err := r.writeStatus(ctx, obj, status); err != nil {
						return ctrl.Result{}, err
					}
					params[r.Kind.ID.Param] = id
					cause = nil
				}
			}
			if cause != nil {
				return r.fail(ctx, obj, CreateUnknownReason, fmt.Errorf("%w (or %s: %s, to leave whatever was made)", cause, AnnDeletionPolicy, DeletionPolicyAbandon), nil)
			}
		}
		if err := del(ctx, api, params, applied(obj), specBody); err != nil {
			if s := (*settlingErr)(nil); errors.As(err, &s) {
				return r.settling(ctx, obj, params, s, "")
			}
			return r.fail(ctx, obj, "DeleteFailed", err, nil)
		}
		controllerutil.RemoveFinalizer(obj, r.finalizer())
		return ctrl.Result{}, r.Client.Update(ctx, obj)
	}
	if err := r.secretRefsErr(spec); err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	if policy == PolicyObserve {
		// Read only: no finalizer (its deletion releases it), no hooks
		// (they prepare a write), no write.
		return r.observe(ctx, api, obj, params, spec, resolved)
	}
	if controllerutil.AddFinalizer(obj, r.finalizer()) {
		if err := r.Client.Update(ctx, obj); err != nil {
			return ctrl.Result{}, err
		}
	}

	replaceOK, err := r.replaceOnChange(spec)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	body, err := r.body(ctx, obj, spec)
	if err != nil {
		return r.fail(ctx, obj, "InvalidSpec", err, nil)
	}
	// The hash is of the body as the spec gives it, before the hooks: a hook
	// may send something different each time for the same spec (GitHub's
	// secrets are sealed with a fresh nonce), which is not a change.
	hash := bodyHash(body)
	for _, h := range r.Hooks {
		if err := h(ctx, api, r.Kind, params, body); err != nil {
			return r.fail(ctx, obj, "HookFailed", err, nil)
		}
	}

	ctx = r.withIntent(ctx, obj)
	var rot *rotation
	if r.Kind.Rotate != nil {
		// A token replaced before it expires: whether this sync makes a new one.
		if rot, err = r.planRotation(obj, spec, params); err != nil {
			return r.fail(ctx, obj, "InvalidSpec", err, nil)
		}
		ctx = withRotation(ctx, rot)
	}

	prev, _, _ := unstructured.NestedString(obj.Object, "status", "appliedHash")
	// What was last written, as far as this object knows: its own last
	// write, else (adopted) the hash the object it took over from had.
	same := hash == lastApplied(obj)
	var want any // the state the spec asks for (Kind.State), set by its call, never sent in a body
	if st := r.Kind.State; st != nil {
		want = body[st.Field]
		body = descriptor.WithoutFields(body, []string{st.Field})
	}
	var observed map[string]any
	var action string
	switch {
	case r.Kind.Element != nil:
		observed, action, err = r.syncElement(ctx, api, params, body, applied(obj))
	case r.Kind.Shape == descriptor.Assoc:
		observed, action, err = r.syncAssoc(ctx, api, params, body, applied(obj))
	case r.Kind.Shape == descriptor.SetShape:
		observed, action, err = r.syncSet(ctx, api, params, body, applied(obj), prev == "")
	case r.Kind.Unread != "":
		observed, action, err = r.syncUnread(ctx, api, params, body, same, prev == "", applied(obj))
	case r.Kind.SQL != nil:
		observed, action, err = r.syncSQL(withAdopting(ctx, obj), api, params, body, applied(obj), sqlStatusOf(obj, hash))
	default:
		observed, action, err = r.sync(withAdopting(ctx, obj), api, params, body, same, replaceOK)
		if err == nil && r.Kind.State != nil {
			observed, action, err = r.syncState(ctx, api, params, want, body, observed, action)
		}
	}
	if s := (*settlingErr)(nil); errors.As(err, &s) {
		return r.settling(ctx, obj, params, s, hash)
	}
	if errors.Is(err, errCreateUnknown) {
		if _, ferr := r.fail(ctx, obj, CreateUnknownReason, err, nil); ferr != nil && !errors.Is(ferr, err) {
			return ctrl.Result{}, ferr
		}
		return ctrl.Result{RequeueAfter: Resync}, nil
	}
	if err != nil {
		return r.fail(ctx, obj, "SyncFailed", err, params)
	}
	log.FromContext(ctx).V(1).Info("synced", "action", action)
	if resolved != nil {
		// Kept so the object can still be read and deleted once the
		// objects it refers to are gone (refs.go). A new object may have
		// no status, or a null one, yet.
		if st, _ := obj.Object["status"].(map[string]any); st == nil {
			obj.Object["status"] = map[string]any{}
		}
		if err := unstructured.SetNestedMap(obj.Object, resolved, "status", "resolvedRefs"); err != nil {
			return ctrl.Result{}, err
		}
	}
	if len(r.Kind.SecretOutputs) > 0 {
		if err := r.writeSecretOutputs(ctx, obj, spec, observed); err != nil {
			if rot != nil && rot.made {
				r.revoke(ctx, api, obj, params, rot, func() (map[string]any, error) { return body, nil })
			}
			return r.fail(ctx, obj, "SecretWriteFailed", err, params)
		}
	}
	if st := r.Kind.Settle; st != nil {
		// Made or changed, and still on its way (a droplet's status new):
		// done only when the read says so (descriptor.Settle).
		got := st.StatusOf(observed)
		if descriptor.SettleIn(st.Failed, got) {
			return r.fail(ctx, obj, "SyncFailed", fmt.Errorf("%s is %s", st.Field, got), params)
		}
		if !descriptor.SettleIn(st.Ready, got) {
			msg := fmt.Sprintf("%s is %q; waiting for %s", st.Field, got, strings.Join(st.Ready, " or "))
			if err := r.writeApplied(ctx, obj, params, observed, hash, condition("Ready", metav1.ConditionFalse, SettlingReason, msg)); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: SettleRetry}, nil
		}
	}
	if rot != nil {
		// The new token is in the Secret: the old one goes once the status
		// names the new one.
		action = recordRotation(obj, rot, action)
		if err := r.ready(ctx, obj, params, observed, action, hash); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.retire(ctx, api, obj, params); err != nil {
			log.FromContext(ctx).Error(hiddenFrom(ctx).err(err), "retiring replaced tokens; tried again at the next sync")
			return ctrl.Result{RequeueAfter: min(RefRetry, rotationRequeue(obj, r.clock()))}, nil
		}
		return ctrl.Result{RequeueAfter: rotationRequeue(obj, r.clock())}, nil
	}
	again := resyncAfter()
	if action == "created" || action == "replaced" {
		// Looked at again soon: what the create did not take, an update does.
		again = min(RefRetry, again)
	}
	return ctrl.Result{RequeueAfter: again}, r.ready(ctx, obj, params, observed, action, hash)
}

// errOperationFailed marks an awaited operation that ended in failure.
var errOperationFailed = silentError{}

type silentError struct{}

func (silentError) Error() string { return "" }

// errAdoptNotThere: what adopt-id names is not there.
var errAdoptNotThere = errors.New("not there")

// sync creates, updates or leaves the resource, and returns what the API
// reports afterwards.
// sameAsApplied says the body is what was last sent: write-only fields, which
// the API never returns, are then taken to be unchanged.
// replaceOK says the object opted in to re-creating a kind with no update.
func (r *Reconciler) sync(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any, sameAsApplied, replaceOK bool) (map[string]any, string, error) {
	k := r.Kind
	var err error
	adopted := false
	if k.Shape == descriptor.CRUD && params[k.ID.Param] == "" && k.Adopt != nil {
		// It exists already (a default policy): find it, then update it.
		id, aerr := r.adopt(ctx, api, params, body)
		if aerr != nil {
			return nil, "", aerr
		}
		params[k.ID.Param] = id
		adopted = true
	} else if err = r.noneFound(ctx, api, params, body); err != nil {
		return nil, "", err
	} else if k.Shape == descriptor.CRUD && params[k.ID.Param] == "" {
		if err := r.notOverwriting(ctx, api, params, body); err != nil {
			return nil, "", err
		}
		var resp, request any
		in := intentFrom(ctx)
		if k.Create.GraphQL != nil {
			if err := in.begin(ctx); err != nil {
				return nil, "", err
			}
			resp, err = GraphQLCall(rest.WithoutResend(ctx), api, k.Create, params, body)
		} else {
			path, perr := rest.Expand(k.Create.Path, params)
			if perr != nil {
				return nil, "", perr
			}
			send := body
			if rot := rotationFrom(ctx); rot != nil && k.Rotate != nil {
				// A token: named after the spec's prefix and its expiry.
				send = k.Rotate.CreateBody(body, rot.spec, rot.now, rot.expires)
				rot.made = true
			}
			if err := in.begin(ctx); err != nil {
				return nil, "", err
			}
			request = createRequest(k, params, send)
			resp, err = api.DoWith(rest.WithoutResend(ctx), k.Create.Method, rest.WithQuery(path, k.Create.QueryOf(params)), request, k.Create.HeadersOf(params))
		}
		if err != nil {
			in.failed(ctx, err)
			return nil, "", fmt.Errorf("create: %w", err)
		}
		// A create that answers an operation (a snapshot made by an action)
		// is done when the operation is: only then is it looked for.
		// Noted first where the lookup is unique: an await that times out,
		// or is cut by a restart, then still takes its match.
		unique := k.ID.Find != nil && k.ID.Find.Unique != ""
		if unique && k.Create.Await != nil {
			in.accepted(ctx, api, params, body)
		}
		if err := r.await(ctx, api, k.Create, resp); err != nil {
			if errors.Is(err, errOperationFailed) {
				in.unaccepted(ctx) // what matches later is not its doing
			}
			return nil, "", fmt.Errorf("create: %w", err)
		}
		resp = Answer(k, k.Create, resp)
		obs := r.unwrap(resp)
		if k.ID.IsTemplate() {
			// Named by more than one spec field (Snowflake's NAME(TYPE, ...)).
			id, ok := sentID(k, k.Create, params, request)
			if !ok {
				id, ok = k.ID.Compose(body) // the request names none of it
			}
			if !ok {
				return nil, "", fmt.Errorf("create: spec lacks a field of the ID %q", k.ID.From)
			}
			params[k.ID.Param] = id
			in.answered()
			return obs, "created", nil
		}
		id := descriptor.Dig(obs, k.ID.From)
		if id == nil && k.Envelope != "" {
			// Beside the envelope (Confluent: {"id": ..., "spec": {...}}).
			id = descriptor.Dig(resp, k.ID.From)
		}
		if id == nil && k.ID.Param != k.ID.From {
			// Named after the path parameter, where the spec does not
			// describe the response (Vault's {"data": {"method_id": ...}}).
			id = descriptor.Dig(obs, k.ID.Param)
		}
		sentAs := false
		if id == nil && k.Create.GraphQL == nil {
			// A key the caller chose: the request has it even when the
			// response does not. It is read from what was sent.
			if got, ok := sentID(k, k.Create, params, request); ok {
				id, sentAs = got, true
			}
		}
		if id == nil && k.Create.GraphQL != nil {
			for _, f := range []string{k.ID.From, k.ID.Param} {
				if v, ok := body[f]; ok && fmt.Sprint(v) != "" {
					id = v
					break
				}
			}
		}
		if id == nil && k.ID.Find != nil {
			// The create answered no ID (an asynchronous bulk add): find it.
			if k.ID.Find.Unique != "" {
				in.accepted(ctx, api, params, body)
			}
			got, err := r.foundMade(ctx, api, params, body)
			if err != nil {
				return nil, "", err
			}
			if got == "" {
				return nil, "", fmt.Errorf("create: accepted, but not listed at %s yet", k.ID.Find.Path)
			}
			if k.ID.Find.Unique == "" {
				return nil, "", r.unproven(got)
			}
			id = got
		}
		if id == nil {
			return nil, "", fmt.Errorf("create: response has no %q", k.ID.From)
		}
		part, ok := IDString(id), true
		if !sentAs { // sentID has taken the part already
			part, ok = k.ID.Part(part)
		}
		if !ok {
			return nil, "", fmt.Errorf("create: %q is %q, which is not %s", k.ID.From, IDString(id), k.ID.Match)
		}
		params[k.ID.Param] = part
		in.answered()
		if k.Create.GraphQL != nil && k.Read.GraphQL == nil {
			// Made over GraphQL, read over REST (a mixed kind): read it back
			// at once, in the form drift is compared in, and update what
			// the create could not set (GitHub's organization description,
			// which only the REST update takes).
			// Not found is an error here, never a reason to create again.
			readPath, err := rest.Expand(k.Read.Path, params)
			if err != nil {
				return nil, "", err
			}
			resp, err := r.readRecheck(ctx, api, readPath, params)
			if err != nil {
				return nil, "", fmt.Errorf("read after create: %w", err)
			}
			obs = r.unwrap(resp)
			if k.Update != nil && Drift(body, r.normalize(body, obs), r.skip(obs)) != "" {
				k.FillCurrent(obs, params)
				return r.put(ctx, api, params, body, "created", obs)
			}
			return obs, "created", nil
		}
		return obs, "created", nil
	}

	readPath, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return nil, "", err
	}
	var resp any
	if k.Shape == descriptor.CRUD {
		resp, err = r.readRecheck(ctx, api, readPath, params)
	} else {
		resp, err = r.read(ctx, api, readPath, params)
	}
	switch {
	case errors.Is(err, rest.ErrNotFound) && k.Adopt != nil:
		if adopted {
			return nil, "", fmt.Errorf("read: the %s found at %s is gone: %w", k.Kind, readPath, err)
		}
		// Gone: find it again.
		delete(params, k.ID.Param)
		return r.sync(ctx, api, params, body, false, replaceOK)
	case errors.Is(err, rest.ErrNotFound) && k.Shape == descriptor.CRUD && adopting(ctx):
		// Named by krm.hfl.dev/adopt-id, and not there: adopting never
		// makes one, which would be a second resource beside the one the
		// object was meant to take over.
		return nil, "", fmt.Errorf("read: the %s krm.hfl.dev/adopt-id names (%s) is %w; nothing is created: %w", k.Kind, readPath, errAdoptNotThere, err)
	case errors.Is(err, rest.ErrNotFound) && k.Shape == descriptor.CRUD:
		// Deleted outside Kubernetes: create it again.
		delete(params, k.ID.Param)
		return r.sync(ctx, api, params, body, false, replaceOK)
	case errors.Is(err, rest.ErrNotFound) && k.Update == nil && k.Create == nil:
		return nil, "", fmt.Errorf("read: %w", err) // nothing makes it (a feature set only by its state calls)
	case errors.Is(err, rest.ErrNotFound) && (k.Shape == descriptor.Upsert || k.Shape == descriptor.Settings):
		if k.Create != nil {
			return r.write(ctx, api, k.Create, params, body, "created", nil)
		}
		return r.put(ctx, api, params, body, "created", nil)
	case err != nil:
		return nil, "", fmt.Errorf("read: %w", err)
	}
	obs := r.unwrap(resp)
	cur := obs
	if k.Order != nil {
		cur, _ = resp.(map[string]any) // the API's own answer: {current.data.id}, and a partial order's other IDs
	}
	field := Drift(body, r.normalize(body, obs), r.skip(obs))
	if field == "" && (sameAsApplied || !r.hasUnseen(body, obs)) {
		return obs, "unchanged", nil
	}
	if len(k.Actions) > 0 {
		// Fields changed by calls of their own (DigitalOcean's droplet
		// resize): those first; the rest as any other change.
		acted, err := r.act(ctx, api, params, body, obs)
		if err != nil {
			return obs, "", err
		}
		rest := descriptor.WithoutFields(body, k.ActionFields())
		if Drift(rest, r.normalize(rest, obs), r.skip(obs)) == "" && (acted || sameAsApplied || !r.hasUnseen(rest, obs)) {
			if !acted {
				return obs, "unchanged", nil
			}
			resp, err := r.readRecheck(ctx, api, readPath, params)
			if err != nil {
				return nil, "", fmt.Errorf("read after the actions: %w", err)
			}
			return r.unwrap(resp), "updated", nil
		}
		body = rest
		field = Drift(body, r.normalize(body, obs), r.skip(obs))
	}
	if k.Update == nil && k.Replace != nil {
		if replaceOK {
			return r.replace(ctx, api, params, body, obs)
		}
		return obs, "drifted", fmt.Errorf("spec.%s differs from the API, and this kind cannot be updated in place; delete and recreate the object, or set spec.replaceOnChange: true to re-create it in place", field)
	}
	if k.Update == nil {
		return obs, "drifted", fmt.Errorf("spec.%s differs from the API, and this kind cannot be updated in place; delete and recreate the object", field)
	}
	for _, f := range k.CreateOnly {
		if sub, ok := descriptor.PickField(body, f); ok && Drift(sub, r.normalize(body, obs), r.skip(obs)) != "" {
			return obs, "drifted", fmt.Errorf("spec.%s differs from the API, and it can only be set when the object is created; delete and recreate the object", f)
		}
	}
	upd := body
	if len(k.OmitUnchanged) > 0 {
		norm := r.normalize(body, obs)
		skip := r.skip(obs)
		upd = make(map[string]any, len(body))
		for f, v := range body {
			if k.IsOmitUnchanged(f) && Drift(map[string]any{f: v}, norm, skip) == "" {
				continue
			}
			upd[f] = v
		}
	}
	// Create-only fields stay out of an update; what it carries goes, as
	// the API answered it (a statement's name, which its PUT requires).
	upd = descriptor.WithoutFields(upd, k.CreateOnly)
	k.FillCurrent(cur, params) // {current.scope}: what the API holds now, not what the spec asks for
	return r.put(ctx, api, params, Carried(k.Update, upd, cur, nil), "updated", cur)
}

// Carried is body with each of op's Carry fields (dotted) set as obs, what
// a read just answered, has it, else as from (the spec) has it; body itself
// is not changed. A field neither has is left out.
func Carried(op *descriptor.Op, body, obs, from map[string]any) map[string]any {
	if op == nil || len(op.Carry) == 0 {
		return body
	}
	out := body
	for _, f := range op.Carry {
		at := strings.ReplaceAll(f, ".", "/")
		v := descriptor.Dig(obs, at)
		if v == nil {
			v = descriptor.Dig(from, at)
		}
		if v == nil {
			continue
		}
		out = withDotted(out, strings.Split(f, "."), v)
	}
	return out
}

// withDotted is a copy of m with the field at parts set to v, copying each
// object on the way rather than changing it.
func withDotted(m map[string]any, parts []string, v any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, x := range m {
		out[k] = x
	}
	if len(parts) == 1 {
		out[parts[0]] = v
		return out
	}
	sub, _ := out[parts[0]].(map[string]any)
	out[parts[0]] = withDotted(sub, parts[1:], v)
	return out
}

// adopt finds the resource an Adopt kind takes over: the element of its
// list (every page) that Adopt.Match describes, filled from the spec; its
// ID.
func (r *Reconciler) adopt(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) (string, error) {
	k := r.Kind
	id, path, err := r.listed(ctx, api, k.Adopt, params, body, k.Adopt.Matches)
	if err != nil {
		return "", fmt.Errorf("finding the %s to adopt: %w", k.Kind, err)
	}
	if id == "" {
		return "", fmt.Errorf("finding the %s to adopt: none at %s has %s", k.Kind, path, matchText(k.Adopt.Match))
	}
	return id, nil
}

// listed is the ID of the element of a's list (every page) that match
// takes, filled from the spec's body and path parameters; "" for none. It
// answers the list's path too.
func (r *Reconciler) listed(ctx context.Context, api *rest.Client, a *descriptor.Adopt, params map[string]string, body map[string]any,
	match func(e, vals map[string]any) bool) (string, string, error) {
	k := r.Kind
	vals := make(map[string]any, len(body)+len(k.Params))
	for f, v := range body {
		vals[f] = v
	}
	for _, p := range k.Params {
		vals[p.Field] = params[p.Name]
	}
	path, err := rest.Expand(a.Path, params)
	if err != nil {
		return "", "", err
	}
	at := ""
	if a.Find != nil {
		at = a.Find.List
	}
	url := rest.WithQuery(path, a.QueryFrom(vals, params))
	for page := 0; url != "" && page < MaxPages; page++ {
		resp, next, err := api.DoPaged(ctx, a.Method, url, nil, a.Headers)
		if err != nil {
			return "", path, err
		}
		from := k.ID.From
		list, _ := descriptor.Dig(resp, at).([]any)
		if a.ID != "" {
			from = strings.ReplaceAll(a.ID, ".", "/")
			if one, ok := descriptor.Dig(resp, at).(map[string]any); ok {
				list = []any{one}
			}
		}
		for _, e := range list {
			m, _ := e.(map[string]any)
			if m != nil && match(m, vals) {
				id := descriptor.Dig(m, from)
				if id == nil || IDString(id) == "" {
					return "", path, fmt.Errorf("the match has no %q", from)
				}
				return IDString(id), path, nil
			}
		}
		url = next
	}
	if url != "" {
		return "", path, tooManyPages("a match for the spec")
	}
	return "", path, nil
}

// found is the ID of a resource a create made without answering it
// (ID.Find): the element of its list that holds what the spec sets; "" for
// found looks for the resource a create made when it answered no ID
// (ID.Find): the element of its list that holds what the spec sets; "" for
// none. More than one such element is an error: which is this object's is
// not known.
func (r *Reconciler) found(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) (string, error) {
	find := r.Kind.ID.Find
	var matched []map[string]any
	var vals map[string]any
	_, path, err := r.listed(ctx, api, find, params, body, func(e, v map[string]any) bool {
		if find.MatchesSpec(e, v) {
			matched, vals = append(matched, e), v
		}
		return false // every page, to know there is no second
	})
	if err != nil {
		return "", fmt.Errorf("finding the %s made: %w", r.Kind.Kind, err)
	}
	if len(matched) == 0 {
		return "", nil
	}
	from := r.Kind.ID.From
	if find.ID != "" {
		from = strings.ReplaceAll(find.ID, ".", "/")
	}
	var ids []string
	for _, e := range matched {
		id := descriptor.Dig(e, from)
		if id == nil || IDString(id) == "" {
			return "", fmt.Errorf("finding the %s made: the match has no %q", r.Kind.Kind, from)
		}
		if !slices.Contains(ids, IDString(id)) {
			ids = append(ids, IDString(id))
		}
	}
	if len(ids) > 1 {
		return "", fmt.Errorf("finding the %s made: %d at %s match %v (%s): which is this object's is not known; set %s to the one it is",
			r.Kind.Kind, len(ids), path, vals, strings.Join(ids, ", "), AnnAdoptID)
	}
	return ids[0], nil
}

// noneFound looks, before a create, for a resource holding what the spec
// sets (ID.Find): where there is one, nothing is created beside it and it is
// not taken over, since holding the same does not show the object made it.
func (r *Reconciler) noneFound(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) error {
	k := r.Kind
	if k.Shape != descriptor.CRUD || k.ID == nil || k.ID.Find == nil || params[k.ID.Param] != "" {
		return nil
	}
	id, err := r.found(ctx, api, params, body)
	if err != nil || id == "" {
		return err
	}
	if in := intentFrom(ctx); in != nil && createPending(in.obj) {
		if r.acceptedUnique(in.obj, api, params, body) {
			params[k.ID.Param] = id
			in.answered()
			return nil
		}
		return r.unproven(id)
	}
	return fmt.Errorf("a %s holding what the spec sets exists already (%s), and this object has no record of making it: set %s: %q to take it over",
		k.Kind, id, AnnAdoptID, id)
}

// unproven is the error for a match found while a create of the object's is
// unresolved: it may be what that create made, or another's.
func (r *Reconciler) unproven(id string) error {
	return fmt.Errorf("a %s holding what the spec sets exists (%s), and nothing shows that this object made it: if it did, set %s: %q to take it over; %w",
		r.Kind.Kind, id, AnnAdoptID, id, errCreateUnknown)
}

// lookedFor is why an object with an unresolved create is held, with what a
// lookup shows of it: the one match, if there is one.
func (r *Reconciler) lookedFor(ctx context.Context, api *rest.Client, params map[string]string, specBody func() (map[string]any, error)) (string, error) {
	body, err := specBody() // what the spec sets, as the create sent it
	if err == nil {
		var id string
		if id, err = r.found(ctx, api, params, body); err == nil && id != "" {
			return id, r.unproven(id)
		}
	}
	if err != nil {
		// Not wrapped: why the lookup failed is not what the create came to.
		return "", fmt.Errorf("%w (looking for it: %s)", errCreateUnknown, err.Error())
	}
	return "", errCreateUnknown
}

// foundMade is found for a create just accepted that answered no ID: the
// list may not have it yet, so it is looked for as long as a read that finds
// nothing is (NotFoundRecheck).
func (r *Reconciler) foundMade(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) (string, error) {
	var id string
	var err error
	rerr := r.recheck(ctx, func() bool {
		id, err = r.found(ctx, api, params, body)
		return err != nil || id != ""
	})
	if rerr != nil {
		return "", rerr
	}
	return id, err
}

// recheck calls done until it says so, with exponential backoff up to
// NotFoundRecheck (once where that is off).
func (r *Reconciler) recheck(ctx context.Context, done func() bool) error {
	if done() || NotFoundRecheck <= 0 {
		return nil
	}
	step := NotFoundRecheck / 15
	if step < time.Millisecond {
		step = NotFoundRecheck
	}
	for remaining := NotFoundRecheck; remaining > 0; {
		wait := min(step, remaining)
		if err := r.wait(ctx, wait); err != nil {
			return err
		}
		if done() {
			return nil
		}
		remaining -= wait
		step *= 2
	}
	return nil
}

func matchText(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for f, v := range m {
		parts = append(parts, f+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// act makes the calls of each action (Kind.Actions) one of whose fields
// differs from the API, in order, cur being the resource as just read; it
// reports whether it made any.
func (r *Reconciler) act(ctx context.Context, api *rest.Client, params map[string]string, body, cur map[string]any) (bool, error) {
	k := r.Kind
	norm, skip := r.normalize(body, cur), r.skip(cur)
	acted := false
	for _, a := range k.Actions {
		due := ""
		for _, f := range a.Fields {
			if sub, ok := descriptor.PickField(body, f); ok && Drift(sub, norm, skip) != "" {
				due = f
				break
			}
		}
		if due == "" {
			continue
		}
		for i := range a.Calls {
			c := &a.Calls[i]
			if !c.Matches(cur, body) {
				continue
			}
			path, err := rest.Expand(c.Path, params)
			if err != nil {
				return acted, err
			}
			// The call's whole body, as it is: its request filled from the
			// spec, or its fixed body ({"type": "power_off"}).
			var send any
			switch {
			case c.Request != nil:
				send = RequestBody(c, body, params, cur)
			case c.Body != nil:
				send = OpBody(c, map[string]any{}, params, cur)
			}
			resp, err := api.DoWith(ctx, c.Method, rest.WithQuery(path, c.QueryOf(params)), send, c.HeadersOf(params))
			if err != nil {
				return acted, fmt.Errorf("spec.%s: %s %s: %w", due, c.Method, c.Path, err)
			}
			acted = true
			if err := r.await(ctx, api, c, resp); err != nil {
				return acted, fmt.Errorf("spec.%s: %s %s: %w", due, c.Method, c.Path, err)
			}
		}
	}
	return acted, nil
}

// Act makes the calls of each of the kind's actions one of whose fields
// differs between body and cur (the resource as just read), as a sync does;
// it reports whether it made any. A live test changes a field outside the
// controller with it, as a person in the vendor's console would.
func (r *Reconciler) Act(ctx context.Context, api *rest.Client, params map[string]string, body, cur map[string]any) (bool, error) {
	return r.act(ctx, api, params, body, cur)
}

// AwaitPoll is how long await waits between reads of an operation.
const AwaitPoll = 5 * time.Second

// await waits for the operation a call answered (Op.Await) to be done: it
// reads its status every AwaitPoll, up to the await's timeout.
func (r *Reconciler) await(ctx context.Context, api *rest.Client, op *descriptor.Op, resp any) error {
	a := op.Await
	if a == nil {
		return nil
	}
	id := descriptor.Dig(resp, a.ID)
	if id == nil || IDString(id) == "" {
		return nil // nothing running on: done
	}
	path, err := rest.Expand(a.Path, map[string]string{"id": IDString(id)})
	if err != nil {
		return err
	}
	polls := int(time.Duration(a.TimeoutSeconds())*time.Second/AwaitPoll) + 1
	status := ""
	for n := 0; n < polls; n++ {
		if n > 0 {
			if err := r.wait(ctx, AwaitPoll); err != nil {
				return err
			}
		}
		got, err := api.DoWith(ctx, "GET", path, nil, nil)
		if err != nil {
			return fmt.Errorf("awaiting %s: %w", path, err)
		}
		status = IDString(descriptor.Dig(got, a.Status))
		switch {
		case a.Is(a.Done, status):
			return nil
		case a.Is(a.Failed, status):
			return fmt.Errorf("%s ended %s%w", path, status, errOperationFailed)
		}
	}
	return fmt.Errorf("%s still %q after %ds: looked at again at the next sync", path, status, a.TimeoutSeconds())
}

// put sends the update; cur is the resource as the API answered it just
// before, if it was read (for the update body's {current.field} values).
func (r *Reconciler) put(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any, action string, cur map[string]any) (map[string]any, string, error) {
	return r.write(ctx, api, r.Kind.Update, params, body, action, cur)
}

func (r *Reconciler) write(ctx context.Context, api *rest.Client, op *descriptor.Op, params map[string]string, body map[string]any, action string, cur map[string]any) (map[string]any, string, error) {
	path, err := rest.Expand(op.Path, params)
	if err != nil {
		return nil, "", err
	}
	if o := r.Kind.Order; o != nil {
		// A partial order: the IDs the spec does not list keep their place after it.
		ids, _ := body[o.Field].([]any)
		body = descriptor.MergeAt(body, o.Field, o.Wanted(ids, cur))
	}
	if op.Merge {
		if body, err = r.merged(ctx, api, params, body); err != nil {
			return nil, "", fmt.Errorf("read before %s: %w", strings.TrimSuffix(action, "d"), err)
		}
	}
	var resp any
	if op.GraphQL != nil {
		resp, err = GraphQLCall(ctx, api, op, params, body)
	} else if op.Whole {
		// The resource as it is now, with the body in place.
		readPath, rerr := rest.Expand(r.Kind.Read.Path, params)
		if rerr != nil {
			return nil, "", rerr
		}
		raw, rerr := api.DoWith(ctx, r.Kind.Read.Method, rest.WithQuery(readPath, r.Kind.Read.QueryOf(params)), nil, r.Kind.Read.HeadersOf(params))
		if rerr != nil {
			return nil, "", fmt.Errorf("read before %s: %w", strings.TrimSuffix(action, "d"), rerr)
		}
		resp, err = api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), WholeBody(r.Kind, op, raw, OpBody(op, WithUpdateID(r.Kind, body, params), params, cur)), op.HeadersOf(params))
	} else {
		resp, err = api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), Request(r.Kind, op, OpBody(op, WithUpdateID(r.Kind, body, params), params, cur)), op.HeadersOf(params))
	}
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", strings.TrimSuffix(action, "d"), err)
	}
	// A reorder answers what it likes (nothing, or part of the list), and a
	// write of what is read as raw bytes answers a status (Workers KV's
	// {"success": true}): read the object instead. So does a mixed kind's
	// GraphQL write whose read is REST.
	if t := op.Then; t != nil {
		answer := r.unwrap(Answer(r.Kind, op, resp))
		if err := r.then(ctx, api, t, params, body, answer); err != nil {
			return nil, "", fmt.Errorf("after the update: %w", err)
		}
		resp = nil // the update's answer is from before it: read the object
	}
	if obs := r.unwrap(Answer(r.Kind, op, resp)); len(obs) > 0 && !op.ReadAfter && r.Kind.Order == nil && r.Kind.Read.Raw == "" && (op.GraphQL == nil || r.Kind.Read.GraphQL != nil) {
		return obs, action, nil
	}
	// No answer, or a GraphQL one of a kind read over REST (a mixed
	// kind): read it back, in the form drift is compared in.
	readPath, _ := rest.Expand(r.Kind.Read.Path, params)
	resp, err = r.readRecheck(ctx, api, readPath, params)
	if err != nil {
		if op.ReadAfter {
			// The update already succeeded. Keep the last observation
			// and record the applied hash so a failed refresh does not
			// repeat a write such as publishing a new version.
			log.FromContext(ctx).Error(hiddenFrom(ctx).err(err), "Reading resource after a successful update")
			return cur, action, nil
		}
		return nil, "", fmt.Errorf("read after %s: %w", action, err)
	}
	return r.unwrap(resp), action, nil
}

// merged is the object as a read answers it, with body's fields in place
// (Op.Merge).
func (r *Reconciler) merged(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) (map[string]any, error) {
	k := r.Kind
	path, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return nil, err
	}
	resp, err := api.DoWith(ctx, k.Read.Method, rest.WithQuery(path, k.Read.QueryOf(params)), nil, k.Read.HeadersOf(params))
	if err != nil {
		return nil, err
	}
	cur := r.unwrap(resp)
	if cur == nil { // an empty object is one with nothing set yet
		return nil, fmt.Errorf("the read answered no object: writing the spec's fields alone would clear the rest")
	}
	out := make(map[string]any, len(cur)+len(body))
	for f, v := range cur {
		out[f] = v
	}
	for f, v := range body {
		out[f] = v
	}
	return out, nil
}

// then makes the call that follows an update (Op.Then).
func (r *Reconciler) then(ctx context.Context, api *rest.Client, t *descriptor.Then, params map[string]string, body, answer map[string]any) error {
	vals := templateVals(params, nil)
	for f, v := range body {
		if _, ok := vals[f]; !ok {
			vals[f] = v
		}
	}
	vals["answer"] = answer
	if l := t.Lookup; l != nil {
		want := map[string]string{}
		for f, tmpl := range l.Match {
			v, ok := descriptor.FillRequest(tmpl, vals)
			if !ok {
				if strings.HasPrefix(tmpl, "{answer.") {
					return nil // the update answered nothing new to follow up on
				}
				return fmt.Errorf("lookup: %s is not answered", tmpl)
			}
			want[f] = descriptor.Text(v)
		}
		path, err := rest.Expand(l.Path, params)
		if err != nil {
			return err
		}
		at := ""
		if l.Find != nil {
			at = l.Find.List
		}
		var found map[string]any
		url := rest.WithQuery(path, l.QueryOf(params))
		for page := 0; url != "" && page < MaxPages && found == nil; page++ {
			resp, next, err := api.DoPaged(ctx, l.Method, url, nil, l.Headers)
			if err != nil {
				return fmt.Errorf("lookup: %w", err)
			}
			list, _ := descriptor.Dig(resp, at).([]any)
			for _, e := range list {
				if m, ok := e.(map[string]any); ok && (&descriptor.Adopt{Match: want}).Matches(m, nil) {
					found = m
					break
				}
			}
			url = next
		}
		if found == nil {
			return fmt.Errorf("lookup: nothing at %s has %s", path, matchText(want))
		}
		vals["found"] = found
	}
	var send any
	if t.Request != nil {
		out, _ := descriptor.FillRequest(t.Request, vals)
		m, _ := out.(map[string]any)
		if len(m) != len(t.Request) {
			return fmt.Errorf("%s %s: a value its body needs is not answered", t.Method, t.Path)
		}
		for _, f := range t.Numbers {
			n, err := strconv.ParseFloat(descriptor.Text(m[f]), 64)
			if err != nil {
				return fmt.Errorf("%s %s: %s is not a number: %w", t.Method, t.Path, f, err)
			}
			m[f] = n
		}
		send = m
	}
	path, err := rest.Expand(t.Path, params)
	if err != nil {
		return err
	}
	_, err = api.DoWith(ctx, t.Method, path, send, nil)
	return err
}

// WholeBody is a whole write's body (Op.Whole): raw, the resource as a read
// answered it, with each of body's fields in place of raw's at the call's
// (else the kind's) BodyEnvelope; raw itself is not changed.
func WholeBody(k *descriptor.Kind, op *descriptor.Op, raw any, body map[string]any) map[string]any {
	env := k.BodyEnvelope
	if op != nil && op.BodyEnvelope != "" {
		env = op.BodyEnvelope
	}
	var parts []string
	if env != "" {
		parts = strings.Split(env, "/")
	}
	var put func(m map[string]any, parts []string) map[string]any
	put = func(m map[string]any, parts []string) map[string]any {
		out := make(map[string]any, len(m)+len(body))
		for f, v := range m {
			out[f] = v
		}
		if len(parts) == 0 {
			for f, v := range body {
				out[f] = v
			}
			return out
		}
		sub, _ := out[parts[0]].(map[string]any)
		out[parts[0]] = put(sub, parts[1:])
		return out
	}
	m, _ := raw.(map[string]any)
	return put(m, parts)
}

// WithUpdateID is an update's body: with the kind's UpdateID field set to
// the resource's ID (JSON:API's data.id), when it has one and the spec does
// not set the field itself.
func WithUpdateID(k *descriptor.Kind, body map[string]any, params map[string]string) map[string]any {
	if k.UpdateID == "" || k.ID == nil || params[k.ID.Param] == "" {
		return body
	}
	if _, ok := body[k.UpdateID]; ok {
		return body
	}
	out := make(map[string]any, len(body)+1)
	for f, v := range body {
		out[f] = v
	}
	out[k.UpdateID] = params[k.ID.Param]
	return out
}

// WithOpBody merges op.Body into body (without mutating body) when op carries
// per-operation fields (e.g. JSON:API type on update).
func WithOpBody(op *descriptor.Op, body map[string]any) map[string]any {
	return OpBody(op, body, nil, nil)
}

// OpBody is WithOpBody with op.Body's templates filled: a {param} from
// params, a {current.field} from cur, the resource as the API answered it
// last (Grafana Synthetic Monitoring's check update names the tenantId the
// API gave it). A value that is one template takes the value's own type.
func OpBody(op *descriptor.Op, body map[string]any, params map[string]string, cur map[string]any) map[string]any {
	if op != nil && op.Request != nil {
		return RequestBody(op, body, params, cur)
	}
	if op == nil || len(op.Body) == 0 {
		return body
	}
	fixed, _ := fillTemplates(op.Body, templateVals(params, cur)).(map[string]any)
	return mergeMaps(body, fixed)
}

// RequestBody is a call's whole body where the call builds it from the
// spec (Op.Request): its template filled from the spec's body fields, the
// path parameters and the ID, and cur, the resource as the API answered it
// last ({current.field}).
func RequestBody(op *descriptor.Op, body map[string]any, params map[string]string, cur map[string]any) map[string]any {
	vals := templateVals(params, cur)
	for f, v := range body {
		if _, ok := vals[f]; !ok {
			vals[f] = v
		}
	}
	out, _ := descriptor.FillRequest(op.Request, vals)
	m, _ := out.(map[string]any)
	return m
}

// templateVals are the values body templates are filled from: path
// parameters (and the ID) by name, and the current resource as "current".
func templateVals(params map[string]string, cur map[string]any) map[string]any {
	vals := make(map[string]any, len(params)+1)
	for p, v := range params {
		vals[p] = v
	}
	if cur != nil {
		vals["current"] = cur
	}
	return vals
}

func mergeMaps(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if om, ok := v.(map[string]any); ok {
			if bm, ok := out[k].(map[string]any); ok {
				out[k] = mergeMaps(bm, om)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// hasWriteOnly: the body carries fields the API never returns (a write-only
// field may be nested: settings.clientSecret).
func (r *Reconciler) hasWriteOnly(body map[string]any) bool {
	for _, w := range r.Kind.WriteOnly {
		if descriptor.Dig(body, strings.ReplaceAll(w, ".", "/")) != nil {
			return true
		}
	}
	return false
}

func (r *Reconciler) delete(ctx context.Context, api *rest.Client, params map[string]string, prev map[string]any, spec func() (map[string]any, error)) error {
	k := r.Kind
	if k.Shape == descriptor.Assoc {
		if prev == nil {
			return nil // never applied
		}
		return r.undo(ctx, api, params, prev)
	}
	if k.Element != nil {
		return r.deleteElement(ctx, api, params, prev, spec)
	}
	if k.StateDeletes() {
		return r.deleteState(ctx, api, params)
	}
	if k.Delete == nil || (k.Shape == descriptor.CRUD && params[k.ID.Param] == "") {
		return nil // settings stay; a CRUD resource never created has nothing to delete
	}
	if err := BeforeDelete(ctx, api, k, params); err != nil {
		return err
	}
	if k.Delete.GraphQL != nil {
		if _, err := GraphQLCall(ctx, api, k.Delete, params, nil); err != nil && !errors.Is(err, rest.ErrNotFound) {
			return err
		}
		return nil
	}
	k.FillCurrent(prev, params) // {current.scope}: as the API last answered it
	path, err := rest.Expand(k.Delete.Path, params)
	if err != nil && strings.Contains(k.Delete.Path, "{current.") || lacksCurrent(k.Delete, params) {
		// Named by what the API answered (a k6 schedule by its own ID),
		// which the status lacks: read it now.
		readPath, rerr := rest.Expand(k.Read.Path, params)
		if rerr != nil {
			return rerr
		}
		resp, rerr := r.read(ctx, api, readPath, params)
		if errors.Is(rerr, rest.ErrNotFound) {
			return nil // gone already, or never made
		}
		if rerr != nil {
			return fmt.Errorf("read before delete: %w", rerr)
		}
		k.FillCurrent(r.unwrap(resp), params)
		path, err = rest.Expand(k.Delete.Path, params)
	}
	if err != nil {
		return err
	}
	var body map[string]any
	if k.Delete.SendBody || k.Delete.Request != nil {
		if body, err = spec(); err != nil {
			return err
		}
	}
	render := func(b map[string]any) any { return Request(k, k.Delete, deleteFields(k, params, b)) }
	var send any
	if len(k.Delete.Carry) > 0 {
		// The delete names what it deletes as the API has it now (a GitHub
		// file's blob sha): read it first; the rest from the spec.
		readPath, err := rest.Expand(k.Read.Path, params)
		if err != nil {
			return err
		}
		resp, err := r.read(ctx, api, readPath, params)
		if errors.Is(err, rest.ErrNotFound) {
			return nil // gone already
		}
		if err != nil {
			return fmt.Errorf("read before delete: %w", err)
		}
		from := body
		if from == nil {
			from, _ = spec() // a Secret gone by now leaves only what the read has
		}
		obs := r.unwrap(resp)
		render = func(b map[string]any) any {
			return Request(k, k.Delete, Carried(k.Delete, deleteFields(k, params, b), obs, from))
		}
		prev = obs
	}
	made, gone, err := r.asWasMade(ctx, api, params, body, prev, render)
	if err != nil || gone {
		return err
	}
	send = render(made)
	if _, err := api.DoWith(ctx, k.Delete.Method, rest.WithQuery(path, k.Delete.QueryOf(params)), send, k.Delete.HeadersOf(params)); err != nil && !errors.Is(err, rest.ErrNotFound) && !allowed(k.Delete, err) {
		return err
	}
	return nil
}

// notOverwriting reads, before a create that would replace what is there
// (Kind.CreateOverwrites), at the ID the spec gives it. Nothing is written
// over what the object has no record of making: one that is there is left,
// and adopt-id takes it over. Where a create of the object's is unresolved,
// what is there may be what it made or another's, and a person says which.
func (r *Reconciler) notOverwriting(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) error {
	k := r.Kind
	if !k.CreateOverwrites() || k.Rotate != nil || k.ID.Find != nil {
		return nil
	}
	id, ok := sentID(k, k.Create, params, createRequest(k, params, body))
	if !ok {
		return nil // the API names it: a create replaces nothing
	}
	p := maps.Clone(params)
	p[k.ID.Param] = id
	path, err := rest.Expand(k.Read.Path, p)
	if err != nil {
		return nil //nolint:nilerr // read by what only the create answers: nothing to look at
	}
	if _, err := r.read(ctx, api, path, p); errors.Is(err, rest.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("reading before create: %w", err)
	}
	if in := intentFrom(ctx); in != nil && createPending(in.obj) {
		return r.unproven(id)
	}
	return fmt.Errorf("a %s exists already (%s), which this create would replace, and this object has no record of making it: set %s: %q to take it over",
		k.Kind, id, AnnAdoptID, id)
}

// DeleteBody is what a (non-assoc) kind's delete sends: the spec's body
// where the delete sends it (Delete.SendBody: Grafana Asserts' thresholds),
// else the delete's own fixed body (a delete that is a write: GitHub closes
// an issue), its {param} templates filled from params; with Delete.Outer
// beside it. Nil: no body.
func DeleteBody(k *descriptor.Kind, params map[string]string, specBody map[string]any) any {
	return Request(k, k.Delete, DeleteFields(k, params, specBody))
}

// DeleteFields is the delete's body before Request shapes it (DeleteBody);
// nil for none. The fields that name the resource say the recorded ID
// (asMade) where it gives them back.
func DeleteFields(k *descriptor.Kind, params map[string]string, specBody map[string]any) map[string]any {
	made, ok := asMade(k, params, specBody, nil, func(b map[string]any) any { return Request(k, k.Delete, deleteFields(k, params, b)) })
	if ok {
		specBody = made
	}
	return deleteFields(k, params, specBody)
}

// deleteFields is DeleteFields of the body as it is.
func deleteFields(k *descriptor.Kind, params map[string]string, specBody map[string]any) map[string]any {
	op := k.Delete
	var body map[string]any
	switch {
	case op.SendBody:
		body = specBody
		if body == nil {
			body = map[string]any{}
		}
	case op.Body != nil:
		body, _ = fillTemplates(op.Body, templateVals(params, nil)).(map[string]any)
	case op.Request != nil:
		body = RequestBody(op, specBody, params, nil)
	}
	return body
}

// asWasMade is the delete's spec body saying what was made (asMade), the
// resource read first where its status does not settle that. gone: it is not
// there to delete.
func (r *Reconciler) asWasMade(ctx context.Context, api *rest.Client, params map[string]string, spec, prev map[string]any, render func(map[string]any) any) (body map[string]any, gone bool, err error) {
	k := r.Kind
	body, ok := asMade(k, params, spec, prev, render)
	if ok {
		return body, false, nil
	}
	// At the recorded ID: a not found here is of what was made.
	if readPath, err := rest.Expand(k.Read.Path, params); err == nil {
		resp, err := r.read(ctx, api, readPath, params)
		if errors.Is(err, rest.ErrNotFound) {
			return nil, true, nil
		} else if err != nil {
			return nil, false, fmt.Errorf("read before delete: %w", err)
		}
		if body, ok = asMade(k, params, spec, r.unwrap(resp), render); ok {
			return body, false, nil
		}
	}
	return nil, false, fmt.Errorf("the delete built from the spec no longer says what was made (%s %s), and neither that ID nor the resource gives it back, so no delete is sent: set the spec to what was applied, or set %s: %s to leave the resource",
		k.Kind, params[k.ID.Param], AnnDeletionPolicy, DeletionPolicyAbandon)
}

// fillTemplates copies v with each string that holds templates filled
// from vals (dotted for a nested value: {current.tenantId}); a string that
// is one template whole takes the value as it is (a number stays one). A
// template vals cannot fill leaves its string as it is.
func fillTemplates(v any, vals map[string]any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for f, e := range t {
			out[f] = fillTemplates(e, vals)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = fillTemplates(e, vals)
		}
		return out
	case string:
		if !descriptor.IsTemplate(t) {
			return t
		}
		if m := wholeTemplate.FindStringSubmatch(t); m != nil {
			if got := descriptor.Dig(vals, strings.ReplaceAll(m[1], ".", "/")); got != nil {
				return got
			}
			return t
		}
		if got, ok := (&descriptor.ID{From: t}).Compose(vals); ok {
			return got
		}
	}
	return v
}

var wholeTemplate = regexp.MustCompile(`^\{([^{}]+)\}$`)

// Request is the request body of one of the kind's calls: body as the
// kind's API takes it (WrapBody), in op's own BodyEnvelope where it has one
// (an assoc's undo: PagerDuty's {"remove": [...]}), with op.Outer's fields
// beside it (Datadog's {"meta": {}}). A nil body and no Outer: no body.
func Request(k *descriptor.Kind, op *descriptor.Op, body map[string]any) any {
	var out any
	if body != nil && op != nil && op.Request != nil {
		out = body // built whole by the call (RequestBody): sent as it is
	} else if body != nil {
		if op != nil && op.BareBody && k.BodyEnvelope != "" {
			kk := *k
			kk.BodyEnvelope = "" // sent as it is (an RPC delete's {"id": ...})
			k = &kk
		}
		if op != nil && op.BodyEnvelope != "" && op.BodyEnvelope != k.BodyEnvelope {
			kk := *k
			kk.BodyEnvelope = op.BodyEnvelope
			k = &kk
		}
		if op != nil && (op.BodyArray || k.Multipart != nil && !k.MultipartOn(op)) {
			// This call alone takes a one-element array (Cloudflare's bulk
			// create), or JSON where the kind's others are multipart.
			kk := *k
			kk.BodyArray = kk.BodyArray || op.BodyArray
			if !k.MultipartOn(op) {
				kk.Multipart = nil
			}
			k = &kk
		}
		out = WrapBody(k, body)
	}
	if op == nil || len(op.Outer) == 0 {
		return out
	}
	m, ok := out.(map[string]any)
	if out != nil && !ok {
		return out // a bare array or a form: nothing can be beside it
	}
	merged := make(map[string]any, len(m)+len(op.Outer))
	for f, v := range m {
		merged[f] = v
	}
	for f, v := range op.Outer {
		merged[f] = v
	}
	return merged
}

// allowed reports whether err is an API answer whose status op counts as
// done (descriptor.Op.OK): a delete the API leaves to the parent resource.
func allowed(op *descriptor.Op, err error) bool {
	var apiErr *rest.APIError
	return errors.As(err, &apiErr) && op.Allows(apiErr.Status)
}

// BeforeDelete makes a kind's beforeDelete calls, in order (GitLab's stop
// before an environment can be deleted). A 404 is not an error: the delete
// that follows finds the resource gone too.
func BeforeDelete(ctx context.Context, api *rest.Client, k *descriptor.Kind, params map[string]string) error {
	for _, op := range k.BeforeDelete {
		path, err := rest.Expand(op.Path, params)
		if err != nil {
			return err
		}
		if _, err := api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), nil, op.HeadersOf(params)); err != nil && !errors.Is(err, rest.ErrNotFound) {
			return fmt.Errorf("before delete, %s %s: %w", op.Method, op.Path, err)
		}
	}
	return nil
}

func (r *Reconciler) unwrap(resp any) map[string]any {
	return UnwrapResponse(r.Kind, resp)
}

// WrapBody shapes body as the API expects it: returning a MultipartBody for
// multipart kinds, extracting BodyField for a bare array body, wrapping in a
// one-element array for BodyArray, and wrapping in BodyEnvelope if set.
func WrapBody(k *descriptor.Kind, body map[string]any) any {
	if k.Multipart != nil {
		return &rest.MultipartBody{Fields: body, Files: k.Multipart.Files, Directories: k.Multipart.Directories}
	}
	if k.Order != nil {
		return k.Order.Request(body)
	}
	var out any = body
	if k.BodyField != "" {
		arr, _ := body[k.BodyField].([]any)
		if arr == nil {
			arr = []any{}
		}
		out = arr
	} else if k.BodyArray {
		out = []any{body}
	}
	if k.BodyEnvelope == "" {
		return out
	}
	parts := strings.Split(k.BodyEnvelope, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		out = map[string]any{parts[i]: out}
	}
	return out
}

// UnwrapResponse digs Envelope out of resp and, for BodyField kinds, wraps
// a JSON array response back into {BodyField: array}.
func UnwrapResponse(k *descriptor.Kind, resp any) map[string]any {
	if k.Order != nil {
		return k.Order.Observed(resp)
	}
	v := descriptor.Dig(resp, k.Envelope)
	if k.BodyField != "" {
		if arr, ok := v.([]any); ok {
			return map[string]any{k.BodyField: arr}
		}
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

// Answer is resp as the kind's other answers hold the object: where op
// answers it elsewhere (Op.Envelope: Cloudflare's bulk create, {"result":
// [{...}]} at result/0), moved into the kind's Envelope; else resp.
func Answer(k *descriptor.Kind, op *descriptor.Op, resp any) any {
	if op == nil || op.Envelope == "" {
		return resp
	}
	m, _ := descriptor.Dig(resp, op.Envelope).(map[string]any)
	if m == nil {
		return nil
	}
	return WrapEnvelope(k, m)
}

// params collects path parameter values from the spec and, for a created
// CRUD resource, its ID from the status.
func (r *Reconciler) params(obj *unstructured.Unstructured, spec map[string]any) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range r.Kind.Params {
		v := p.In(spec)
		if v == nil || fmt.Sprint(v) == "" {
			return nil, fmt.Errorf("spec.%s is required", p.Field)
		}
		out[p.Name] = IDString(v)
	}
	if err := r.Kind.FillQuery(spec, out); err != nil {
		return nil, err
	}
	if r.Kind.ID != nil {
		if id, _, _ := unstructured.NestedString(obj.Object, "status", "id"); id != "" {
			out[r.Kind.ID.Param] = id
		} else if id := obj.GetAnnotations()[AnnAdoptID]; id != "" {
			out[r.Kind.ID.Param] = id
		}
	}
	if r.Kind.SQL != nil {
		if id, _, _ := unstructured.NestedString(obj.Object, "status", "id"); id != "" {
			out[sqlIDKey] = id
		} else if id := obj.GetAnnotations()[AnnAdoptID]; id != "" {
			// Taken over on purpose: the spec must still name it (syncSQL).
			out[sqlIDKey] = id
		}
	}
	return out, nil
}

// body is the spec without path parameters and our own fields, with
// spec.secretRefs resolved.
func (r *Reconciler) body(ctx context.Context, obj *unstructured.Unstructured, spec map[string]any) (map[string]any, error) {
	isParam := map[string]bool{"connectionRef": true, SecretRefs: true, FieldRefs: true, WriteSecretRef: true}
	if r.Kind.Replace != nil {
		isParam[ReplaceOnChange] = true
	}
	for _, p := range r.Kind.Params {
		if !p.InBody {
			isParam[p.Field] = true
		}
	}
	for _, f := range r.Kind.QueryFields {
		isParam[f] = true
	}
	out := map[string]any{}
	if len(r.Kind.Body) > 0 {
		for _, f := range r.Kind.Body {
			if v, ok := spec[f]; ok {
				out[f] = v
			}
		}
	} else {
		for f, v := range spec {
			if !isParam[f] {
				out[f] = v
			}
		}
	}
	h := hiddenFrom(ctx)
	refs, _, _ := unstructured.NestedMap(spec, SecretRefs)
	for field, ref := range refs {
		m, _ := ref.(map[string]any)
		name, _ := m["name"].(string)
		key, _ := m["key"].(string)
		sec := &corev1.Secret{}
		if err := r.Client.Get(ctx, types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}, sec); err != nil {
			return nil, fmt.Errorf("secretRefs.%s: %w", field, err)
		}
		v, ok := sec.Data[key]
		if !ok {
			return nil, fmt.Errorf("secretRefs.%s: secret %s has no key %q", field, name, key)
		}
		h.add(string(v)) // sent, and never shown
		if strings.Contains(field, ".") {
			// Inside an object (Confluent's Flink connection auth_data.data,
			// a JSON string of the connection's secret keys).
			out = withDotted(out, strings.Split(field, "."), string(v))
			continue
		}
		out[field] = string(v)
	}
	h.read = true
	return out, nil
}

func (r *Reconciler) apiClient(ctx context.Context, obj *unstructured.Unstructured, spec map[string]any) (*rest.Client, error) {
	name := "default"
	if ref, ok := spec["connectionRef"].(map[string]any); ok {
		if n, _ := ref["name"].(string); n != "" {
			name = n
		}
	}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(r.Connection)
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}, conn); err != nil {
		return nil, fmt.Errorf("%s %s/%s: %w", r.Connection.Kind, obj.GetNamespace(), name, err)
	}
	baseURL, _, _ := unstructured.NestedString(conn.Object, "spec", "baseURL")
	secretName, _, _ := unstructured.NestedString(conn.Object, "spec", "secretRef", "name")
	sec := &corev1.Secret{}
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: obj.GetNamespace(), Name: secretName}, sec); err != nil {
		return nil, fmt.Errorf("%s %s: secret %q: %w", r.Connection.Kind, name, secretName, err)
	}
	creds := map[string]string{}
	if missing := r.Vendor.MissingKeys(sec.Data); missing != "" {
		return nil, fmt.Errorf("secret %s has no key %s", secretName, missing)
	}
	for k, v := range sec.Data { // optional extras (e.g. Datadog's site)
		if _, ok := creds[k]; !ok {
			creds[k] = string(v)
		}
	}
	newClient := r.NewClient
	if newClient == nil {
		newClient = rest.New
	}
	return newClient(r.Vendor, baseURL, creds), nil
}

func (r *Reconciler) ready(ctx context.Context, obj *unstructured.Unstructured, params map[string]string, observed map[string]any, action, hash string) error {
	return r.writeApplied(ctx, obj, params, observed, hash, condition("Ready", metav1.ConditionTrue, strings.ToUpper(action[:1])+action[1:], ""))
}

// writeApplied writes the status of a sync that applied the spec (hash):
// the resource as observed, and the Ready condition cond.
func (r *Reconciler) writeApplied(ctx context.Context, obj *unstructured.Unstructured, params map[string]string, observed map[string]any, hash string, cond map[string]any) error {
	status := map[string]any{"appliedHash": hash}
	if r.Kind.ID != nil {
		status["id"] = params[r.Kind.ID.Param]
	}
	if r.Kind.SQL.PerField() {
		applied := []any{}
		for _, f := range strings.Split(params[sqlAppliedKey], ",") {
			if f != "" {
				applied = append(applied, f)
			}
		}
		status[AppliedFields] = applied
	}
	if r.Kind.SQL != nil && r.Kind.SQL.Mode == descriptor.SQLObject {
		status["id"] = params[sqlIDKey]
		applied := []any{}
		for _, f := range strings.Split(params[sqlAppliedKey], ",") {
			if f != "" {
				applied = append(applied, f)
			}
		}
		status[AppliedFields] = applied
		if cw := createdWithParam(params); cw != nil {
			status[CreatedWith] = cw
		}
	}
	obs := map[string]any{}
	for k, v := range observed {
		// An assoc's status is the link it made, which its undo sends
		// whole: a field its list does not answer is kept too.
		if !r.Kind.IsWriteOnly(k) || r.Kind.Shape == descriptor.Assoc {
			obs[k] = v
		}
	}
	status["atProvider"] = descriptor.WithoutFields(obs, r.Kind.SecretOutputs) // a secret the API made is never status
	if rr, ok, _ := unstructured.NestedMap(obj.Object, "status", "resolvedRefs"); ok {
		status["resolvedRefs"] = rr
	}
	if rot, ok, _ := unstructured.NestedMap(obj.Object, "status", RotationStatus); ok && r.Kind.Rotate != nil {
		status[RotationStatus] = rot // a rotating token's expiry and the tokens to retire
	}
	status["observedGeneration"] = obj.GetGeneration()
	status["conditions"] = []any{cond}
	if a := addressFrom(ctx); a != nil {
		a.read = true
	}
	return r.writeStatus(ctx, obj, status)
}

func (r *Reconciler) fail(ctx context.Context, obj *unstructured.Unstructured, reason string, cause error, params map[string]string) (ctrl.Result, error) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	if params != nil && r.Kind.ID != nil && statusID(obj, params[r.Kind.ID.Param]) != "" {
		status["id"] = params[r.Kind.ID.Param]
	}
	if params != nil && r.Kind.SQL != nil && statusID(obj, params[sqlIDKey]) != "" {
		status["id"] = params[sqlIDKey]
	}
	status["observedGeneration"] = obj.GetGeneration()
	status["conditions"] = []any{condition("Ready", metav1.ConditionFalse, reason, cause.Error())}
	if err := r.writeStatus(ctx, obj, status); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return r.failResult(cause)
}

// MaxStatusMessage is the most of an error's text a condition's message
// holds; the rest is cut, so that what an API answered stays a short note.
var MaxStatusMessage = 1024

// StatusMessage is msg cut to MaxStatusMessage bytes, on a character
// boundary, with an ellipsis where it was cut.
func StatusMessage(msg string) string {
	if len(msg) <= MaxStatusMessage {
		return msg
	}
	cut := MaxStatusMessage
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + "…"
}

// failResult is when to try again after cause: a request the vendor
// refused for its rate, or that was held back for it (a
// *rest.RateLimitedError), when the vendor says, and a little after, so
// that the objects waiting do not all come back at once; an error the API
// calls the caller's (another 4xx, a GraphQL answer's errors, or a request
// the endpoint policy refuses) at the next resync, as retrying will not
// help until the spec changes; any other now, with backoff.
func (r *Reconciler) failResult(cause error) (ctrl.Result, error) {
	var limited *rest.RateLimitedError
	if errors.As(cause, &limited) {
		return ctrl.Result{RequeueAfter: limited.RetryAfter + time.Second + jitter(limited.RetryAfter/10+time.Second)}, nil
	}
	var apiErr *rest.APIError
	var gqlErr *rest.GraphQLError
	if errors.As(cause, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != 429 || errors.As(cause, &gqlErr) || errors.Is(cause, rest.ErrEndpointPolicy) {
		return ctrl.Result{RequeueAfter: Resync}, nil
	}
	return ctrl.Result{}, cause
}

// RefRetry is how soon an object waiting for a fieldRef looks again.
var RefRetry = 10 * time.Second

// waitForRef reports a reference that does not resolve yet; nothing is sent.
func (r *Reconciler) waitForRef(ctx context.Context, obj *unstructured.Unstructured, w *waitErr) (ctrl.Result, error) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	status["observedGeneration"] = obj.GetGeneration()
	status["conditions"] = []any{condition("Ready", metav1.ConditionFalse, WaitingForReference, w.msg)}
	if err := r.writeStatus(ctx, obj, status); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: RefRetry}, nil
}

// neverSynced: nothing was ever sent for the object.
func neverSynced(obj *unstructured.Unstructured) bool {
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	hash, _, _ := unstructured.NestedString(obj.Object, "status", "appliedHash")
	_, creating := obj.GetAnnotations()[AnnCreating]
	return id == "" && hash == "" && !creating
}

// protected holds a protected kind's object that is being deleted without
// krm.hfl.dev/deletion-policy: delete (descriptor.Kind.Protect): nothing is
// sent, the finalizer stays, and Ready says what deleting would lose and how
// to go on. Changing the annotation reconciles it again.
func (r *Reconciler) protected(ctx context.Context, obj *unstructured.Unstructured, params map[string]string) (ctrl.Result, error) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	if r.Kind.ID != nil && statusID(obj, params[r.Kind.ID.Param]) != "" {
		status["id"] = params[r.Kind.ID.Param]
	}
	msg := fmt.Sprintf("deletion protection: %s Annotate %s: %s to delete it, or %s: abandon to leave it as it is.",
		r.Kind.Protect, AnnDeletionPolicy, DeletionPolicyDelete, AnnDeletionPolicy)
	status["conditions"] = []any{condition("Ready", metav1.ConditionFalse, "DeletionProtected", msg)}
	if err := r.writeStatus(ctx, obj, status); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// writeStatus writes every status there is, so what must not show in one is
// taken out here (hide), and a condition whose status is unchanged keeps its
// lastTransitionTime.
func (r *Reconciler) writeStatus(ctx context.Context, obj *unstructured.Unstructured, status map[string]any) error {
	addressFrom(ctx).record(obj, status)
	_, herr := r.hide(ctx, obj, status)
	storedFrom(ctx).keepTransitions(status)
	if err := unstructured.SetNestedField(obj.Object, status, "status"); err != nil {
		return err
	}
	if err := r.updateStatus(ctx, obj); err != nil {
		return err
	}
	intentFrom(ctx).recorded(ctx, status)
	return herr
}

func condition(t string, s metav1.ConditionStatus, reason, msg string) map[string]any {
	return map[string]any{
		"type": t, "status": string(s), "reason": reason, "message": StatusMessage(msg),
		"lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
	}
}

// IDString formats an ID or path parameter. A JSON number decodes as a
// float64, which fmt.Sprint writes in exponent form once it is large
// (GitHub's release 270123456 would be read at /releases/2.70123456e+08,
// a 404, and made again); a whole number is written as an integer.
func IDString(v any) string { return descriptor.Text(v) }

// bodyHash fingerprints what is sent, secrets included, without storing them.
func bodyHash(body map[string]any) string {
	b, _ := json.Marshal(body) // map keys marshal sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// readRecheck calls read and, on ErrNotFound when NotFoundRecheck > 0, polls
// with exponential backoff up to NotFoundRecheck before returning ErrNotFound.
func (r *Reconciler) readRecheck(ctx context.Context, api *rest.Client, path string, params map[string]string) (any, error) {
	var resp any
	var err error
	rerr := r.recheck(ctx, func() bool {
		resp, err = r.read(ctx, api, path, params)
		return !errors.Is(err, rest.ErrNotFound)
	})
	if rerr != nil {
		return nil, rerr
	}
	return resp, err
}

// read GETs a resource; with Read.Find it lists and picks the element.
func (r *Reconciler) read(ctx context.Context, api *rest.Client, path string, params map[string]string) (resp any, err error) {
	defer func() {
		// Read at the address: a status that keeps an ID keeps it too,
		// whatever the rest of the sync does.
		if a := addressFrom(ctx); a != nil && err == nil {
			a.read = true
		}
	}()
	op := r.Kind.Read
	if op.GraphQL != nil {
		return GraphQLRead(ctx, api, r.Kind, params)
	}
	if op.Raw != "" {
		// Not JSON: the field's value itself (Workers KV's value).
		data, err := api.DoRaw(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), op.HeadersOf(params))
		if err != nil {
			return nil, err
		}
		return WrapEnvelope(r.Kind, map[string]any{op.Raw: string(data)}), nil
	}
	if op.Find == nil {
		resp, err := api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), ReadBody(r.Kind, params), op.HeadersOf(params))
		if err != nil {
			return nil, err
		}
		if op.Envelope != "" {
			if resp = Answer(r.Kind, &op, resp); resp == nil {
				return nil, rest.ErrNotFound // an empty list: there is none
			}
		}
		if op.IsAbsent(r.unwrap(resp)) {
			// 200, saying there is none (Atlas's state: UNCONFIGURED).
			return nil, rest.ErrNotFound
		}
		return resp, nil
	}
	want := params[op.Find.Param]
	if op.Find.Key != "" {
		var ok bool
		if want, ok = op.Find.KeyIn(params); !ok {
			return nil, fmt.Errorf("read: no value for a parameter of the key %s", op.Find.Key)
		}
	}
	m, err := FindPagedWith(ctx, api, r.Kind, rest.WithQuery(path, op.QueryOf(params)), want, params)
	if err != nil {
		return nil, err
	}
	if op.Envelope != "" {
		// Where in the element the object is (Datadog's managed
		// organizations: {"id", "type", "attributes": {...}}).
		if m, _ = descriptor.Dig(m, op.Envelope).(map[string]any); m == nil {
			return nil, rest.ErrNotFound
		}
	}
	return WrapEnvelope(r.Kind, m), nil // the element is the object: unwrap finds it where a single answer has it
}

// ReadBody is what the kind's read sends: nil for most, or its Body with
// the path parameters and the ID filled in (an RPC API's Get call names the
// object in it: {"id": "{id}"}).
func ReadBody(k *descriptor.Kind, params map[string]string) any {
	if k.Read.Body == nil {
		return nil
	}
	return fillTemplates(k.Read.Body, templateVals(params, nil))
}

// MaxPages is how many pages of a list a find read follows (Link rel="next")
// before it calls the item missing.
const MaxPages = 50

// FindPaged reads a find kind's list from url, page by page while the API
// says there is a next one (GitHub's, GitLab's Link header), and returns
// the element whose find field is want.
func FindPaged(ctx context.Context, api *rest.Client, k *descriptor.Kind, url, want string) (map[string]any, error) {
	return FindPagedWith(ctx, api, k, url, want, nil)
}

// FindPagedWith is FindPaged with params filling the read's header templates.
func FindPagedWith(ctx context.Context, api *rest.Client, k *descriptor.Kind, url, want string, params map[string]string) (map[string]any, error) {
	send := ReadBody(k, params) // a POST listing (Grafana IRM's GetRoles {})
	for page := 0; url != "" && page < MaxPages; page++ {
		resp, next, err := api.DoPaged(ctx, k.Read.Method, url, send, k.Read.HeadersOf(params))
		if err != nil {
			return nil, err
		}
		if m, ok := k.FindIn(resp, want); ok {
			return m, nil
		}
		url = next
	}
	if url != "" {
		return nil, tooManyPages(want)
	}
	return nil, rest.ErrNotFound
}

// tooManyPages is the error for a list with more pages than are followed:
// whether what was looked for is there is not known, which is not the same
// as gone, and must not make a second one.
func tooManyPages(want any) error {
	return fmt.Errorf("the list has more than %d pages, so it is not known whether %v is there", MaxPages, want)
}

// WrapEnvelope is obj as a single answer of the kind holds it: inside its
// Envelope, if it has one.
func WrapEnvelope(k *descriptor.Kind, obj map[string]any) any {
	if k.Envelope == "" {
		return obj
	}
	var out any = obj
	parts := strings.Split(k.Envelope, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		out = map[string]any{parts[i]: out}
	}
	return out
}

// normalize copies observed, taking the desired form of fields the API reads
// back differently but equivalently (Normalize).
func (r *Reconciler) normalize(desired, observed map[string]any) map[string]any {
	return Normalize(r.Kind, desired, observed)
}

// applied is what an assoc object last sent, kept in status.atProvider.
func applied(obj *unstructured.Unstructured) map[string]any {
	m, ok, _ := unstructured.NestedMap(obj.Object, "status", "atProvider")
	if !ok || len(m) == 0 {
		return nil
	}
	return m
}

// syncAssoc makes sure the link the spec describes exists; when the spec
// changed, it first undoes the link last applied.
func (r *Reconciler) syncAssoc(ctx context.Context, api *rest.Client, params map[string]string, body, prev map[string]any) (map[string]any, string, error) {
	k := r.Kind
	if k.Link != nil {
		return r.syncLink(ctx, api, params, body, prev)
	}
	readPath, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return nil, "", err
	}
	var list []any // every page's, until the link is on one (Link rel="next")
	for url, page := rest.WithQuery(readPath, k.Read.QueryOf(params)), 0; url != "" && page < MaxPages; page++ {
		resp, next, err := api.DoPaged(ctx, k.Read.Method, url, nil, k.Read.HeadersOf(params))
		if errors.Is(err, rest.ErrNotFound) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read: %w", err)
		}
		var l []any
		if k.Read.Find != nil {
			l, _ = descriptor.Dig(resp, k.ListAt()).([]any)
		} else {
			l, _ = resp.([]any)
		}
		list = append(list, l...)
		if Holds(l, body, k.IsWriteOnly) {
			break
		}
		url = next
	}
	if Holds(list, body, k.IsWriteOnly) {
		return body, "unchanged", nil
	}
	action := "created"
	if prev != nil && Drift(prev, body, nil) != "" {
		if err := r.undo(ctx, api, params, prev); err != nil {
			return nil, "", fmt.Errorf("undoing the previous link: %w", err)
		}
		action = "updated"
	}
	if err := r.link(ctx, api, params, body); err != nil {
		return nil, "", err
	}
	return body, action, nil
}

// link makes the link body describes: the assoc's create, its request
// built from the spec where it has one (Op.Request: DigitalOcean's
// {"type": "attach", "droplet_id": ...}), and the operation it answers
// awaited (Op.Await).
func (r *Reconciler) link(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) error {
	k := r.Kind
	path, err := rest.Expand(k.Create.Path, params)
	if err != nil {
		return err
	}
	send := body
	if k.Create.Request != nil {
		cur, err := r.parentNow(ctx, api, k.Create, params)
		if err != nil {
			return fmt.Errorf("create: %w", err)
		}
		send = RequestBody(k.Create, body, params, cur)
	}
	resp, err := api.DoWith(ctx, k.Create.Method, rest.WithQuery(path, k.Create.QueryOf(params)), Request(k, k.Create, send), k.Create.HeadersOf(params))
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	if err := r.await(ctx, api, k.Create, resp); err != nil {
		return fmt.Errorf("create: %w", err)
	}
	return nil
}

// parentNow is a link's parent as the API has it now, where op's request
// sends some of it ({current.*}: OpenRouter's expected_assignment); nil
// otherwise, and where there is none.
func (r *Reconciler) parentNow(ctx context.Context, api *rest.Client, op *descriptor.Op, params map[string]string) (map[string]any, error) {
	k := r.Kind
	if k.Link == nil || !slices.ContainsFunc(descriptor.RequestFields(op.Request), func(n string) bool { return strings.HasPrefix(n, "current.") }) {
		return nil, nil
	}
	path, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return nil, err
	}
	resp, err := api.DoWith(ctx, k.Read.Method, rest.WithQuery(path, k.Read.QueryOf(params)), nil, k.Read.HeadersOf(params))
	if errors.Is(err, rest.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return r.unwrap(resp), nil
}

// syncLink is syncAssoc for a link read back on its parent (Kind.Link):
// the link's other fields cannot be read, so a spec that changed since it
// was last applied undoes that link and makes the new one; otherwise the
// link is made if the parent's read does not hold it.
func (r *Reconciler) syncLink(ctx context.Context, api *rest.Client, params map[string]string, body, prev map[string]any) (map[string]any, string, error) {
	if prev != nil && Drift(prev, body, nil) != "" {
		if err := r.undo(ctx, api, params, prev); err != nil {
			return nil, "", fmt.Errorf("undoing the previous link: %w", err)
		}
		if err := r.link(ctx, api, params, body); err != nil {
			return nil, "", err
		}
		return body, "updated", nil
	}
	linked, err := r.linked(ctx, api, params, body)
	if err != nil {
		return nil, "", err
	}
	if linked {
		return body, "unchanged", nil
	}
	if err := r.link(ctx, api, params, body); err != nil {
		return nil, "", err
	}
	return body, "created", nil
}

// linked reads a link kind's parent and reports whether it holds the link
// body describes; a parent that is gone holds none.
func (r *Reconciler) linked(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) (bool, error) {
	k := r.Kind
	readPath, err := rest.Expand(k.Read.Path, params)
	if err != nil {
		return false, err
	}
	resp, err := api.DoWith(ctx, k.Read.Method, rest.WithQuery(readPath, k.Read.QueryOf(params)), nil, k.Read.HeadersOf(params))
	if errors.Is(err, rest.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read: %w", err)
	}
	return k.Link.Linked(r.unwrap(resp), body), nil
}

// Undo undoes the link an assoc kind's body describes, as deleting its
// object does: a live test's cleanup calls it.
func (r *Reconciler) Undo(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) error {
	return r.undo(ctx, api, params, body)
}

func (r *Reconciler) undo(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) error {
	k := r.Kind
	op := k.Delete
	if k.Link != nil {
		// Undone already (a detached volume, a droplet deleted with its
		// attachments): a detach of what is not attached is refused.
		linked, err := r.linked(ctx, api, params, body)
		if err != nil || !linked {
			return err
		}
	}
	path, err := rest.Expand(op.Path, params)
	if err != nil {
		return err
	}
	var send map[string]any
	switch {
	case op.Request != nil:
		cur, err := r.parentNow(ctx, api, op, params)
		if err != nil {
			return err
		}
		send = RequestBody(op, body, params, cur) // {"type": "detach", "droplet_id": ...}
	case op.SendBody:
		send = body
	}
	// A query template is the undone link's field (Kafka's DELETE .../acls?principal=...).
	resp, err := api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryFrom(body, params)), Request(k, op, send), op.HeadersOf(params))
	if errors.Is(err, rest.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.await(ctx, api, op, resp)
}

// skip says which top-level fields drift checks leave out: write-only ones,
// and, for kinds whose reads are undescribed, those the API did not return.
func (r *Reconciler) skip(obs map[string]any) func(string) bool {
	k := r.Kind
	if !k.CompareReturnedOnly {
		return k.IsWriteOnly
	}
	return func(f string) bool {
		if k.IsWriteOnly(f) {
			return true
		}
		if strings.Contains(f, ".") {
			return false // only top-level fields can be missing from an undescribed read
		}
		_, ok := obs[f]
		return !ok
	}
}

// hasUnseen: the body sets a field a read cannot confirm (write-only, or not
// returned by a kind whose reads are undescribed). Such a spec is written
// once each time it changes, rather than on every resync.
func (r *Reconciler) hasUnseen(body, obs map[string]any) bool {
	if r.hasWriteOnly(body) {
		return true
	}
	if r.Kind.CompareReturnedOnly {
		for f := range body {
			if _, ok := obs[f]; !ok {
				return true
			}
		}
	}
	return false
}

// wait waits d, or until ctx is done (its error then); Wait replaces it.
func (r *Reconciler) wait(ctx context.Context, d time.Duration) error {
	if r.Wait != nil {
		return r.Wait(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// syncUnread writes a kind that is never read (Kind.Unread): its update,
// sent when the spec changed since it was last applied, and only then; the
// status keeps what the last write answered.
func (r *Reconciler) syncUnread(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any, same, first bool, prev map[string]any) (map[string]any, string, error) {
	k := r.Kind
	if same {
		if prev == nil {
			prev = map[string]any{}
		}
		return prev, "unchanged", nil
	}
	action := "updated"
	if first {
		action = "created"
	}
	op := k.Update
	path, err := rest.Expand(op.Path, params)
	if err != nil {
		return nil, "", err
	}
	resp, err := api.DoWith(ctx, op.Method, rest.WithQuery(path, op.QueryOf(params)), Request(k, op, OpBody(op, WithUpdateID(k, body, params), params, nil)), op.HeadersOf(params))
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", strings.TrimSuffix(action, "d"), err)
	}
	obs := r.unwrap(Answer(k, op, resp))
	if obs == nil {
		obs = map[string]any{}
	}
	return obs, action, nil
}
