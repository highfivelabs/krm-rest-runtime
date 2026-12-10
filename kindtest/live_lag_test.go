// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// The harness reads a resource as the controller does: where the read's
// envelope holds a list that is now empty, it is gone (Datadog's datastore
// item answers 200 with data: []). A driftFull write leaves out the fields
// driftOmit names, which a read answers and a write refuses.
func TestLiveReadEnvelopeAndDriftOmit(t *testing.T) {
	items := `{"data":[]}`
	var sent string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/items":
			_, _ = io.WriteString(w, items)
		case req.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"data":{"id":"1","type":"suites","attributes":{"public_id":"1","note":"a"}}}`)
		default:
			b, _ := io.ReadAll(req.Body)
			sent = string(b)
		}
	}))
	defer api.Close()
	r := &liveRun{api: rest.New(&rest.Vendor{Authorize: func(*http.Request, map[string]string) {}}, api.URL, nil)}
	ctx := context.Background()

	list := &descriptor.Kind{Envelope: "data/attributes", Read: descriptor.Op{Method: "GET", Path: "/items", Envelope: "data/0/attributes"}}
	if _, err := r.readObject(ctx, list, map[string]string{}, nil); !errors.Is(err, rest.ErrNotFound) {
		t.Errorf("an empty list read as %v, want not found", err)
	}
	items = `{"data":[{"attributes":{"note":"a"}}]}`
	if obj, err := r.readObject(ctx, list, map[string]string{}, nil); err != nil || obj["note"] != "a" {
		t.Errorf("the item read as %v, %v", obj, err)
	}

	suite := &descriptor.Kind{Envelope: "data", BodyEnvelope: "data", Read: descriptor.Op{Method: "GET", Path: "/suite"}, Update: &descriptor.Op{Method: "PUT", Path: "/suite"}}
	spec := map[string]any{"attributes": map[string]any{"note": "a"}}
	if err := r.outOfBand(ctx, suite, map[string]string{}, spec, "attributes", map[string]any{"note": "b"}, true, []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if want := `{"data":{"attributes":{"note":"b"},"type":"suites"}}`; sent != want {
		t.Errorf("sent %s, want %s", sent, want)
	}
}
