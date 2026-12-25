package npm

import (
	"512SvMan/db"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

type noopRuntime struct{}

func (noopRuntime) Apply(context.Context, int64, []Upstream) error { return nil }
func (noopRuntime) Verify(context.Context) error                   { return nil }

// A 4xx from NPM is a known outcome; it must not leave upstreams in recovery.
func TestRejectedPoolWriteDoesNotRequireRecovery(t *testing.T) {
	database, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "u.db"))
	if err != nil {
		t.Fatal(err)
	}
	oldDB, oldRuntime, oldReady, oldRecovery := db.DB, upstreamCoordinator.runtime, upstreamCoordinator.ready, upstreamCoordinator.recovery
	db.DB, upstreamCoordinator.runtime, upstreamCoordinator.ready, upstreamCoordinator.recovery = database, noopRuntime{}, true, 0
	t.Cleanup(func() {
		db.DB, upstreamCoordinator.runtime, upstreamCoordinator.ready, upstreamCoordinator.recovery = oldDB, oldRuntime, oldReady, oldRecovery
		database.Close()
	})
	ctx := context.Background()
	if err := db.CreateNPMUpstreamTables(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := SaveUpstream(ctx, Upstream{Name: "pool", Method: "round_robin", Members: []UpstreamMember{{IP: "10.0.0.1", Port: 80}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	npmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "domain already in use", http.StatusBadRequest)
	}))
	defer npmServer.Close()
	raw, _ := json.Marshal(pool.ID)
	_, err = CreateProxy(npmServer.URL, "token", Proxy{UpstreamID: raw, DomainNames: []string{"a.test"}, ForwardScheme: "http"})
	if !isNPMRejection(err) {
		t.Fatalf("error = %v", err)
	}
	pending, err := db.PendingNPMUpstreamOperations(ctx)
	if err != nil || len(pending) != 0 || upstreamCoordinator.recovery != 0 {
		t.Fatalf("pending=%v recovery=%d err=%v", pending, upstreamCoordinator.recovery, err)
	}
}
