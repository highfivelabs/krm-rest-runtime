// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"context"
	"encoding/json"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// stored is the object's status as the API server last had it, as far as one
// reconcile knows: what it read, then what it wrote. A status that says the
// same is not written again.
type stored struct{ status []byte }

type storedKey struct{}

func withStored(ctx context.Context, obj *unstructured.Unstructured) context.Context {
	b, _ := json.Marshal(obj.Object["status"])
	return context.WithValue(ctx, storedKey{}, &stored{status: b})
}

func storedFrom(ctx context.Context) *stored {
	s, _ := ctx.Value(storedKey{}).(*stored)
	return s
}

// keepTransitions gives each of status's conditions the lastTransitionTime
// the stored one of its type has, where their status is the same.
func (s *stored) keepTransitions(status map[string]any) {
	if s == nil {
		return
	}
	var was struct {
		Conditions []map[string]any `json:"conditions"`
	}
	_ = json.Unmarshal(s.status, &was)
	now, _ := status["conditions"].([]any)
	for _, c := range now {
		m, _ := c.(map[string]any)
		for _, old := range was.Conditions {
			if m != nil && old["type"] == m["type"] && old["status"] == m["status"] && old["lastTransitionTime"] != nil {
				m["lastTransitionTime"] = old["lastTransitionTime"]
			}
		}
	}
}

// updateStatus writes obj's status, unless it is what is stored.
func (r *Reconciler) updateStatus(ctx context.Context, obj *unstructured.Unstructured) error {
	s := storedFrom(ctx)
	b, err := json.Marshal(obj.Object["status"])
	if err != nil {
		return err
	}
	if s != nil && bytes.Equal(b, s.status) {
		return nil
	}
	if err := r.Client.Status().Update(ctx, obj); err != nil {
		return err
	}
	if s != nil {
		s.status = b
	}
	return nil
}
