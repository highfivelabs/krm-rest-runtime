// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// failing wraps a client so that the next status writes fail.
func failing(c client.Client, fail *int) client.Client {
	return interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, under client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if *fail > 0 {
				*fail--
				return errors.New("injected")
			}
			return under.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
}

// A token that could be neither written nor deleted is recorded to be
// deleted before the note of its create goes; where that write fails, the
// note stays.
func TestUnrevokedTokenIsNeverForgotten(t *testing.T) {
	for name, fails := range map[string]int{"recorded": 0, "not recorded": 2} {
		t.Run(name, func(t *testing.T) {
			k := rotatingToken()
			left := 0
			_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "POST":
					left = fails // the writes after the create fail
					_, _ = io.WriteString(w, `{"id":"t1","token":"glc_x"}`)
				case "DELETE":
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"region": "us", "name_prefix": "ci", "expire_after": "24h",
				"early_rotation_window": "1h", "writeSecretRef": map[string]any{"name": "taken"}})
			ctx := context.Background()
			if err := c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "taken"}}); err != nil {
				t.Fatal(err)
			}
			r.Client = failing(c, &left)
			_, _ = r.Reconcile(ctx, req)
			obj := objectOf(t, c, &k, req)
			_, retired := rotationState(obj)
			_, noted := obj.GetAnnotations()[AnnCreating]
			if fails == 0 && (len(retired) != 1 || noted) {
				t.Fatalf("retired %v, noted %v", retired, noted)
			}
			if fails > 0 && !noted {
				t.Fatalf("the note is gone and retired is %v", retired)
			}
		})
	}
}

// adopt-id answers an unresolved create of an object that has an ID: a
// rotating token keeps the old one until a new one is written.
func TestAdoptIDAnswersARotation(t *testing.T) {
	k := rotatingToken()
	live := map[string]bool{}
	n, lose := 0, false
	var deleted []string
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1/tokens/")
		switch r.Method {
		case "POST":
			n++
			made := "t" + string(rune('0'+n))
			live[made] = true
			if lose {
				lose = false
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `{"id":"`+made+`","token":"glc_`+made+`"}`)
		case "DELETE":
			deleted = append(deleted, id)
			delete(live, id)
		case "GET":
			if !live[id] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, `{"id":"`+id+`"}`)
		}
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"region": "us", "name_prefix": "ci", "expire_after": "24h",
		"early_rotation_window": "1h", "writeSecretRef": map[string]any{"name": "ci-token"}})
	r.Wait = func(context.Context, time.Duration) error { return nil }
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	now, lose = now.Add(23*time.Hour+30*time.Minute), true
	_, _ = r.Reconcile(ctx, req) // t2 is made, and the answer says nothing
	reannotate(t, c, &k, req, AnnAdoptID, "mistyped")
	_, _ = r.Reconcile(ctx, req)
	if _, reason, _ := condOf(objectOf(t, c, &k, req)); reason != CreateUnknownReason || n != 2 || len(deleted) != 0 {
		t.Fatalf("a mistyped adopt-id: %s, %d made, deleted %v", reason, n, deleted)
	}
	reannotate(t, c, &k, req, AnnAdoptID, "t2")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	obj := objectOf(t, c, &k, req)
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	_, retired := rotationState(obj)
	if status, reason, msg := condOf(obj); status != "True" || id != "t3" || len(retired) != 0 || !live["t3"] || len(live) != 1 {
		t.Fatalf("Ready=%s %s %s: id %s, retired %v, live %v", status, reason, msg, id, retired, live)
	}
	// adopt-id is still there: the next rotation is not answered by it.
	now, lose = now.Add(23*time.Hour+30*time.Minute), true
	_, _ = r.Reconcile(ctx, req)
	_, _ = r.Reconcile(ctx, req)
	if _, reason, _ := condOf(objectOf(t, c, &k, req)); reason != CreateUnknownReason || n != 4 {
		t.Fatalf("%s, %d made", reason, n)
	}
}
