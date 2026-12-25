package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseStreamLogLineKeepsLastUpstreamAfterRetry(t *testing.T) {
	entry, ok := parseStreamLogLine("10.0.0.1 [06/Nov/2025:13:58:36 +0000] TCP 200 1 2 0.3 [10.0.0.2:80] -> 10.0.0.3:80, 10.0.0.4:80")
	if !ok || entry.UpstreamAddr != "10.0.0.4:80" {
		t.Fatalf("ok=%v upstream=%q", ok, entry.UpstreamAddr)
	}
}

func TestRewriteStreamLogKeepsLiveInode(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(streamLogPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line := " [06/Nov/2025:13:58:36 +0000] TCP 200 1 2 0.3 [10.0.0.2:80] -> 10.0.0.3:80\n"
	if err := os.WriteFile(streamLogPath, []byte("10.0.0.1"+line+"10.0.0.9"+line), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(streamLogPath)
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := rewriteStreamLogFamily(func(e streamLogEntry) bool { return e.ClientIP == "10.0.0.1" })
	if err != nil || deleted != 1 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
	after, err := os.Stat(streamLogPath)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("live log was replaced: %v", err)
	}
	if data, _ := os.ReadFile(streamLogPath); string(data) != "10.0.0.9"+line {
		t.Fatalf("content = %q", data)
	}
}
