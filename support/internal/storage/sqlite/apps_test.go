package sqlite

import (
	"errors"
	"path/filepath"
	"testing"

	"hyperhive/support/internal/domain"
)

func TestAuthenticateAppSeparatesStoreFailures(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "support.db"))
	if err != nil {
		t.Fatal(err)
	}
	var problem *domain.Error
	if err := store.AuthenticateApp("missing", "secret"); !errors.As(err, &problem) || problem.Kind != domain.AuthenticationRequired {
		t.Fatalf("unknown App: %v", err)
	}
	store.Close()
	if err := store.AuthenticateApp("missing", "secret"); err == nil || errors.As(err, &problem) {
		t.Fatalf("store failure reported as a domain error: %v", err)
	}
}
