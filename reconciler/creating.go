// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

// A create is not safe to send twice, and its answer can be lost: the
// request times out, the process is killed, or the status write that would
// record the new ID fails. So before a create is sent the object says so
// (AnnCreating), and that note is taken off only when the ID is recorded, or
// when the create is known to have done nothing. While it is there no second
// create is sent, and a deletion waits: a person says what happened.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// AnnCreating is set by the controller just before it sends a create. Its
// value is the status.id the object had then (none, before the first), with,
// where there was an adopt-id too, a line "adopt:" and that adopt-id.
const AnnCreating = "krm.hfl.dev/creating"

const noteAdopt = "adopt:"

// AnnAccepted is set beside AnnCreating when the API accepted the create and
// answered no ID, on a kind whose lookup is unique (id.find.unique): the one
// match is then the object's, whenever it is listed. Its value is a hash of
// what was looked up then (lookupMark): a lookup of anything else proves
// nothing.
const AnnAccepted = "krm.hfl.dev/create-accepted"

// CreateUnknownReason is Ready's reason while a create's outcome is unknown.
const CreateUnknownReason = "CreateOutcomeUnknown"

var errCreateUnknown = errors.New("a create may have been sent and what it made is not recorded, so no second one is sent: " +
	"set " + AnnAdoptID + " to the ID of what it made; remove the annotation " + AnnCreating +
	" only once the vendor shows nothing it made and the request can no longer finish")

// createPending says a create was started for the object and its outcome is
// not recorded. adopt-id, on an object with no ID yet, answers it; on one
// with an ID, takeAnswer does.
func createPending(obj *unstructured.Unstructured) bool {
	was, ok := obj.GetAnnotations()[AnnCreating]
	if !ok {
		return false
	}
	if id, _, _ := unstructured.NestedString(obj.Object, "status", "id"); id != "" {
		noted, _, _ := strings.Cut(was, "\n")
		return noted == id
	}
	return was == noteOf(obj)
}

// noteOf is what a create sent now would be noted as. An adopt-id set or
// changed after the note was made answers it; one that was already there (a
// kind that replaces what it adopted, a rotating token) does not.
func noteOf(obj *unstructured.Unstructured) string {
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	adopt := obj.GetAnnotations()[AnnAdoptID]
	switch {
	case adopt == "":
		return id
	case id == "":
		return noteAdopt + adopt
	}
	return id + "\n" + noteAdopt + adopt
}

// answerOf is the adopt-id that answers an unresolved create of an object
// that has an ID already: one set or changed since the create was noted, and
// not that ID. "" for none.
func answerOf(obj *unstructured.Unstructured) string {
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	adopt := obj.GetAnnotations()[AnnAdoptID]
	if id == "" || adopt == "" || adopt == id || !createPending(obj) {
		return ""
	}
	if _, was, _ := strings.Cut(obj.GetAnnotations()[AnnCreating], "\n"); was == noteAdopt+adopt {
		return ""
	}
	return adopt
}

// takeAnswer records the resource adopt-id names as the object's, once it
// is read to be there. A rotating token's old one is kept with those to
// retire, and the one taken, whose value was never written, is due to be
// replaced at once: the old one is deleted only after the next is written.
func (r *Reconciler) takeAnswer(ctx context.Context, api *rest.Client, obj *unstructured.Unstructured, params map[string]string) error {
	adopt := answerOf(obj)
	if adopt == "" || r.Kind.Shape != descriptor.CRUD || r.Kind.ID == nil || r.Kind.SQL != nil {
		return nil
	}
	p := maps.Clone(params)
	p[r.Kind.ID.Param] = adopt
	path, err := rest.Expand(r.Kind.Read.Path, p)
	if err != nil {
		return err
	}
	if _, err := r.readRecheck(ctx, api, path, p); err != nil {
		return fmt.Errorf("reading what %s names (%s): %w; %w", AnnAdoptID, adopt, err, errCreateUnknown)
	}
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if r.Kind.Rotate != nil {
		_, retired := rotationState(obj)
		st, _, _ := unstructured.NestedMap(obj.Object, "status", RotationStatus)
		if st == nil {
			st = map[string]any{}
		}
		setRetired(st, append(retired, params[r.Kind.ID.Param]))
		st["expiresAt"] = r.clock().Format(time.RFC3339)
		status[RotationStatus] = st
	}
	status["id"] = adopt
	if err := unstructured.SetNestedMap(obj.Object, status, "status"); err != nil {
		return err
	}
	if err := r.updateStatus(ctx, obj); err != nil {
		return err
	}
	params[r.Kind.ID.Param] = adopt
	return nil
}

// takeBeforeDelete is takeAnswer for an object being deleted whose create is
// unresolved and that has no ID yet: a delete of a mistyped adopt-id answers
// "not found", which would count as done and leave what was made.
func (r *Reconciler) takeBeforeDelete(ctx context.Context, api *rest.Client, obj *unstructured.Unstructured, params map[string]string) error {
	_, noted := obj.GetAnnotations()[AnnCreating]
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	adopt := obj.GetAnnotations()[AnnAdoptID]
	if !noted || id != "" || adopt == "" || createPending(obj) ||
		r.Kind.Shape != descriptor.CRUD || r.Kind.Create == nil || r.Kind.ID == nil || r.Kind.SQL != nil {
		return nil
	}
	path, err := rest.Expand(r.Kind.Read.Path, params)
	if err != nil {
		return err
	}
	if _, err := r.readRecheck(ctx, api, path, params); err != nil {
		return fmt.Errorf("reading what %s names (%s): %w; %w", AnnAdoptID, adopt, err, errCreateUnknown)
	}
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	status["id"] = adopt
	// Recorded before the delete, so that a retry knows what is gone.
	return r.writeStatus(ctx, obj, status)
}

// statusID is the ID a status may record of params: "" for an adopt-id that
// no read has confirmed, which is no record of anything (the next sync would
// take it for the object's own, now gone, and make another).
func statusID(obj *unstructured.Unstructured, id string) string {
	if was, _, _ := unstructured.NestedString(obj.Object, "status", "id"); was == "" && id == obj.GetAnnotations()[AnnAdoptID] {
		return ""
	}
	return id
}

// intent is one reconcile's note of the create it sends.
type intent struct {
	r    *Reconciler
	obj  *unstructured.Unstructured
	made bool // the create was answered: recording the ID ends the intent
}

type intentKey struct{}

func (r *Reconciler) withIntent(ctx context.Context, obj *unstructured.Unstructured) context.Context {
	return context.WithValue(ctx, intentKey{}, &intent{r: r, obj: obj})
}

func intentFrom(ctx context.Context) *intent {
	in, _ := ctx.Value(intentKey{}).(*intent)
	return in
}

// begin records that a create is about to be sent. The write is refused if
// the object has changed since it was read.
func (in *intent) begin(ctx context.Context) error {
	if in == nil {
		return nil
	}
	if createPending(in.obj) {
		return errCreateUnknown
	}
	if err := in.r.sending(ctx, in.obj); err != nil {
		return fmt.Errorf("recording where a create is about to be sent: %w", err)
	}
	ann := in.obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnCreating] = noteOf(in.obj)
	delete(ann, AnnAccepted)
	in.obj.SetAnnotations(ann)
	if err := in.r.Client.Update(ctx, in.obj); err != nil {
		return fmt.Errorf("recording that a create is about to be sent: %w", err)
	}
	return nil
}

// end takes the note off. Where that fails the note stays, which holds a
// later create back and never sends one twice.
func (in *intent) end(ctx context.Context) {
	if in == nil {
		return
	}
	ann := in.obj.GetAnnotations()
	delete(ann, AnnCreating)
	delete(ann, AnnAccepted)
	in.obj.SetAnnotations(ann)
	if err := in.r.Client.Update(ctx, in.obj); err != nil {
		log.FromContext(ctx).Error(err, "removing "+AnnCreating)
	}
}

// accepted records that the API accepted the create. Where that write fails,
// a later sync asks for adopt-id.
func (in *intent) accepted(ctx context.Context, api *rest.Client, params map[string]string, body map[string]any) {
	if in == nil {
		return
	}
	mark := in.r.lookupMark(in.obj, api, params, body)
	ann := in.obj.GetAnnotations()
	if ann[AnnAccepted] == mark {
		return
	}
	ann[AnnAccepted] = mark
	in.obj.SetAnnotations(ann)
	if err := in.r.Client.Update(ctx, in.obj); err != nil {
		log.FromContext(ctx).Error(err, "setting "+AnnAccepted)
	}
}

// unaccepted takes that record back: the operation the create started failed.
func (in *intent) unaccepted(ctx context.Context) {
	if in == nil {
		return
	}
	ann := in.obj.GetAnnotations()
	if _, ok := ann[AnnAccepted]; !ok {
		return
	}
	delete(ann, AnnAccepted)
	in.obj.SetAnnotations(ann)
	if err := in.r.Client.Update(ctx, in.obj); err != nil {
		log.FromContext(ctx).Error(err, "removing "+AnnAccepted)
	}
}

// acceptedUnique: a create of obj's was accepted for what is looked up now,
// so what matches can only be what it made.
func (r *Reconciler) acceptedUnique(obj *unstructured.Unstructured, api *rest.Client, params map[string]string, body map[string]any) bool {
	mark, ok := obj.GetAnnotations()[AnnAccepted]
	return ok && createPending(obj) && r.Kind.ID.Find != nil && r.Kind.ID.Find.Unique != "" &&
		mark == r.lookupMark(obj, api, params, body)
}

// lookupMark is a hash of what id.find looks up for obj: the values it
// matches, its path, and the connection it asks through. A value may come
// from a Secret, so none is kept as it is, and the object's UID salts the
// hash.
func (r *Reconciler) lookupMark(obj *unstructured.Unstructured, api *rest.Client, params map[string]string, body map[string]any) string {
	find := r.Kind.ID.Find
	vals := maps.Clone(body)
	if vals == nil {
		vals = map[string]any{}
	}
	for _, p := range r.Kind.Params {
		vals[p.Field] = params[p.Name]
	}
	path, err := rest.Expand(find.Path, params)
	if err != nil {
		return ""
	}
	matched := map[string]string{}
	for f, want := range find.Match {
		if descriptor.IsTemplate(want) {
			v, ok := (&descriptor.ID{From: want}).Compose(vals)
			if !ok {
				continue
			}
			want = v
		}
		matched[f] = strings.ToLower(want) // as MatchesSpec compares
	}
	conn, _, _ := unstructured.NestedString(obj.Object, "spec", "connectionRef", "name")
	if conn == "" {
		conn = "default"
	}
	b, err := json.Marshal([]any{obj.GetUID(), conn, api.BaseURL, rest.WithQuery(path, find.QueryFrom(vals, params)), matched})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// answered says the create was answered with what it made.
func (in *intent) answered() {
	if in != nil {
		in.made = true
	}
}

// recorded takes the note off once the status names what the create made:
// the one this reconcile sent, or an earlier one's, since found.
func (in *intent) recorded(ctx context.Context, status map[string]any) {
	if in == nil {
		return
	}
	_, noted := in.obj.GetAnnotations()[AnnCreating]
	if id, _ := status["id"].(string); noted && id != "" && (in.made || !createPending(in.obj)) {
		in.end(ctx)
	}
}

// failed takes the note off where the create is known to have done nothing:
// it was never sent, or the API refused it before acting on it.
func (in *intent) failed(ctx context.Context, err error) {
	var api *rest.APIError
	var limited *rest.RateLimitedError
	var gql *rest.GraphQLError
	var op *net.OpError
	if errors.As(err, &gql) && !gql.NotRun && !gql.Refused {
		return // the mutation ran: its errors, "not found" included, may follow what it did
	}
	switch {
	case errors.Is(err, rest.ErrNotSent), errors.Is(err, rest.ErrNotFound),
		errors.As(err, &limited) && (limited.API == nil || limited.API.Status < 500),
		gql != nil,
		errors.As(err, &op) && op.Op == "dial",
		errors.As(err, &api) && api.Status >= 400 && api.Status < 500 && api.Status != http.StatusRequestTimeout:
		in.end(ctx)
	}
}
