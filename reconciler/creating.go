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
	"errors"
	"fmt"
	"net"
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// AnnCreating is set by the controller just before it sends a create. Its
// value is the status.id the object had then (none, before the first), or,
// with no ID but an adopt-id, "adopt:" and that adopt-id.
const AnnCreating = "krm.hfl.dev/creating"

// CreateUnknownReason is Ready's reason while a create's outcome is unknown.
const CreateUnknownReason = "CreateOutcomeUnknown"

var errCreateUnknown = errors.New("a create may have been sent and what it made is not recorded, so no second one is sent: " +
	"set " + AnnAdoptID + " to the ID of what it made; remove the annotation " + AnnCreating +
	" only once the vendor shows nothing it made and the request can no longer finish")

// createPending says a create was started for the object and its outcome is
// not recorded. adopt-id, on an object with no ID yet, answers it.
func createPending(obj *unstructured.Unstructured) bool {
	was, ok := obj.GetAnnotations()[AnnCreating]
	if !ok {
		return false
	}
	return was == noteOf(obj)
}

// noteOf is what a create sent now would be noted as. With no ID yet, an
// adopt-id set or changed after the note was made answers it; one that was
// already there (a kind that replaces what it adopted) does not.
func noteOf(obj *unstructured.Unstructured) string {
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	if adopt := obj.GetAnnotations()[AnnAdoptID]; id == "" && adopt != "" {
		return "adopt:" + adopt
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
	ann := in.obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnCreating] = noteOf(in.obj)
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
	in.obj.SetAnnotations(ann)
	if err := in.r.Client.Update(ctx, in.obj); err != nil {
		log.FromContext(ctx).Error(err, "removing "+AnnCreating)
	}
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
	if errors.As(err, &gql) && !gql.NotRun {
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
