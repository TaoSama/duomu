package duomu

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSmallModelRequestFailuresDoNotAffectAlerts(t *testing.T) {
	base := time.Now()
	sp, h, now := setupSmallModelAlertHub(t, base)
	var nodeStatus atomic.Int32
	nodeStatus.Store(http.StatusNotFound)
	calls := 0
	hub, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := int(nodeStatus.Load())
		if status == http.StatusOK {
			writeJSON(w, status, smallModelNodeResponse{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"choices":[{"message":{"content":"OK"}}]}`),
			})
			return
		}
		http.Error(w, http.StatusText(status), status)
	}), false)
	sp.s.herdr = hub
	original := machine.client.Transport
	machine.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return original.RoundTrip(r)
	})
	outcome := smallModelOutcome{providerID: "provider", model: "model", machine: machine.ID}
	for i := range 3 {
		*now = base.Add(time.Duration(i) * time.Minute)
		outcome.err = &smallModelCallError{message: "offline", failure: smallModelCallMachineOffline}
		sp.observeSmallModelOutcome(outcome)
	}
	call := smallModelCall{proto: smallModelProtoOpenAIChat, baseURL: "https://model.example/v1", machine: machine.ID, model: outcome.model}
	for _, tc := range []struct {
		name   string
		want   smallModelCallFailure
		invoke func() error
	}{
		{"local request construction", smallModelCallLocalRequest, func() error {
			invalid := call
			invalid.baseURL = "invalid"
			_, err := h.smallModel.callProtocol(t.Context(), invalid)
			return err
		}},
		{"unreplayable body", smallModelCallLocalRequest, func() error {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, call.baseURL, io.NopCloser(strings.NewReader("body")))
			if err != nil {
				t.Fatal(err)
			}
			_, err = h.smallModel.doNodeHTTP(req, "", machine.ID)
			return err
		}},
		{"node HTTP 404", smallModelCallNodeIncompatible, func() error {
			nodeStatus.Store(http.StatusNotFound)
			_, err := h.smallModel.callProtocol(t.Context(), call)
			return err
		}},
		{"node HTTP 400", smallModelCallNodeIncompatible, func() error {
			nodeStatus.Store(http.StatusBadRequest)
			_, err := h.smallModel.callProtocol(t.Context(), call)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls
			for range 3 {
				*now = now.Add(time.Minute)
				outcome.err = tc.invoke()
				var callErr *smallModelCallError
				if !errors.As(outcome.err, &callErr) || callErr.failure != tc.want {
					t.Fatalf("error = %v, want class %d", outcome.err, tc.want)
				}
				sp.observeSmallModelOutcome(outcome)
			}
			if tc.want == smallModelCallLocalRequest && calls != before {
				t.Fatal("local error reached the node")
			}
			if views := sp.resourceAlertViews(*now); len(views) != 1 || views[0].Kind != smallModelTunnelAlertKind {
				t.Fatalf("want only the active tunnel alert, got %+v", views)
			}
		})
	}
	nodeStatus.Store(http.StatusOK)
	for range 3 {
		*now = now.Add(time.Minute)
		reply, err := h.smallModel.callProtocol(t.Context(), call)
		if err != nil || reply != "OK" {
			t.Fatalf("reply = %q, err = %v", reply, err)
		}
		outcome.err = nil
		sp.observeSmallModelOutcome(outcome)
	}
	if views := sp.resourceAlertViews(*now); len(views) != 0 {
		t.Fatalf("verified responses did not clear tunnel alert: %+v", views)
	}
}
