// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
			_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "POST":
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
			left := fails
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
