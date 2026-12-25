package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDownloadIsoRejectsPathInName(t *testing.T) {
	w := httptest.NewRecorder()
	downloadIso(w, httptest.NewRequest(http.MethodPost, "/isos/download", strings.NewReader(`{"iso_name":"../../x.iso","url":"http://example.invalid/x.iso","nfs_share_id":1}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
}
