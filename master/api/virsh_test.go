package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestDecodeCPUPinningAPIRequestAcceptsCamelCase(t *testing.T) {
	req, err := decodeCPUPinningAPIRequest(strings.NewReader(`{
		"rangeStart": 1,
		"rangeEnd": 5,
		"hyperThreading": true,
		"socketId": 1
	}`))
	if err != nil {
		t.Fatalf("decodeCPUPinningAPIRequest() error = %v", err)
	}

	if req.RangeStart != 1 || req.RangeEnd != 5 || !req.HyperThreading || req.SocketID != 1 {
		t.Fatalf("decoded request = %+v", req)
	}
}

func TestDecodeCPUPinningAPIRequestAcceptsSnakeCase(t *testing.T) {
	req, err := decodeCPUPinningAPIRequest(strings.NewReader(`{
		"range_start": 1,
		"range_end": 5,
		"hyper_threading": true,
		"socket_id": 1
	}`))
	if err != nil {
		t.Fatalf("decodeCPUPinningAPIRequest() error = %v", err)
	}

	if req.RangeStart != 1 || req.RangeEnd != 5 || !req.HyperThreading || req.SocketID != 1 {
		t.Fatalf("decoded request = %+v", req)
	}
}

func TestDedicateSocketRejectsInvalidRequests(t *testing.T) {
	router := chi.NewRouter()
	setupVirshAPI(router)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"missing socket":  {`{}`, http.StatusBadRequest},
		"null socket":     {`{"socket_id":null}`, http.StatusBadRequest},
		"negative socket": {`{"socket_id":-1}`, http.StatusBadRequest},
		"wrong type":      {`{"socket_id":"1"}`, http.StatusBadRequest},
		"invalid JSON":    {`{`, http.StatusBadRequest},
		// Passes validation: no slave is connected, so the service reports the VM as unknown.
		"socket 0": {`{"socket_id":0}`, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/virsh/dedicatesocket/no-such-vm", strings.NewReader(tc.body)))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body)
			}
		})
	}
}
