package services

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"512SvMan/db"
)

// Fake ipset/iptables: port 80 always fails, every other command succeeds.
func TestSPAReapplyContinuesPastFailingPort(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\ncase \"$*\" in *spa_allow_80*) exit 2;; esac\ncase \"$*\" in *' -C '*) exit 1;; esac\n"
	for _, name := range []string{"ipset", "iptables"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	database, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "spa.db"))
	if err != nil {
		t.Fatal(err)
	}
	old := db.DB
	db.DB = database
	t.Cleanup(func() { db.DB = old; database.Close() })
	ctx := context.Background()
	if err := db.CreateSPAPortsTable(ctx); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{80, 443} {
		if err := db.UpsertSPAPort(ctx, port, "hash"); err != nil {
			t.Fatal(err)
		}
	}
	err = (&SPAService{}).Reapply(ctx)
	if err == nil || !strings.Contains(err.Error(), "port 80") {
		t.Fatalf("error = %v", err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "--dport 443 -j DROP") {
		t.Fatalf("port 443 was not protected:\n%s", calls)
	}
}
