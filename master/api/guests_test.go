package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestGetClientIPIgnoresForwardedHeadersFromClients(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/guest_api/guest_vm", nil)
	r.RemoteAddr = "198.51.100.8:12345"
	r.Header.Set("X-Real-IP", "203.0.113.1")
	r.Header.Set("X-Forwarded-For", "203.0.113.2")

	if got := getClientIP(r); got != "198.51.100.8" {
		t.Fatalf("getClientIP() = %q, want remote address", got)
	}
}

func TestGetClientIPAcceptsProxyHeaderOnlyFromLoopback(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/guest_api/guest_vm", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Real-IP", "198.51.100.8")

	if got := getClientIP(r); got != "198.51.100.8" {
		t.Fatalf("getClientIP() = %q, want proxy-provided client address", got)
	}
}

func TestGetClientIPAcceptsRemoteAddressWithoutPort(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/guest_api/guest_vm", nil)
	r.RemoteAddr = "127.0.0.1"
	r.Header.Set("X-Real-IP", "198.51.100.8")

	if got := getClientIP(r); got != "198.51.100.8" {
		t.Fatalf("getClientIP() = %q, want proxy-provided client address", got)
	}
}

func TestGuestPageEscapesVMName(t *testing.T) {
	r := chi.NewRouter()
	r.Get("/guest_page/{vm_name}", serveGuestPage)

	request := httptest.NewRequest(http.MethodGet, "/guest_page/%3Cscript%3Ealert(1)%3C%2Fscript%3E", nil)
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if strings.Contains(response.Body.String(), "<script>alert(1)</script>") {
		t.Fatal("guest page reflected an executable VM name")
	}
}

func TestSPAPageRejectsInvalidPort(t *testing.T) {
	r := chi.NewRouter()
	r.Get("/pageallow/{port}", serveSPAPageAllow)

	request := httptest.NewRequest(http.MethodGet, "/pageallow/%3Cscript%3Ealert(1)%3C%2Fscript%3E", nil)
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestGuestSpriteRejectsOtherVM(t *testing.T) {
	guestTokens.set("sprite-token", "own-vm", time.Minute)
	r := chi.NewRouter()
	setupGuestPublicAPI(r)
	for _, path := range []string{"/guest_api/novnc/sprite/other-vm", "/guest_api/novnc/sprite/other-vm?vm=own-vm"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.AddCookie(&http.Cookie{Name: "guest_token", Value: "sprite-token"})
		response := httptest.NewRecorder()
		r.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d", path, response.Code)
		}
	}
}

func TestGuestRateLimiterCountsInFlightAttempts(t *testing.T) {
	rl := newGuestRateLimiter()
	for i := 0; i < guestRateLimitAttempts; i++ {
		if ok, _ := rl.allow("ip"); !ok {
			t.Fatalf("attempt %d rejected", i)
		}
	}
	if ok, _ := rl.allow("ip"); ok {
		t.Fatal("attempt beyond the limit allowed before any failure was recorded")
	}
	rl.release("ip")
	if ok, _ := rl.allow("ip"); !ok {
		t.Fatal("released attempt not reusable")
	}
}
