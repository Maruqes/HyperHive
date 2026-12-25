package nfs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIsSafePathChecksRawString(t *testing.T) {
	if err := IsSafePath("/srv/$(reboot)/.."); err == nil {
		t.Fatal("shell syntax hidden behind .. accepted")
	}
	if err := IsSafePath("/srv/share/"); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadRejectsTraversalAndRemovesPartialFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := DownloadISO(context.Background(), "http://127.0.0.1:1", "../x.iso", dir); err == nil {
		t.Fatal("traversal accepted")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("short"))
	}))
	defer server.Close()
	dest := filepath.Join(dir, "x.iso")
	if err := downloadFile(context.Background(), server.URL, dest); err == nil {
		t.Fatal("truncated download succeeded")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("partial file kept")
	}
}

func TestPendingRetryDoesNotRemountAfterUnmount(t *testing.T) {
	original := mountOnce
	defer func() { mountOnce = original }()
	mounted := false
	mountOnce = func(FolderMount) error { mounted = true; return nil }

	const target = "/mnt/test-retry-race"
	retryStateMu.Lock()
	retryStates[target] = &mountRetryState{}
	retryStateMu.Unlock()

	unlock := lockTarget(target) // unmount in progress
	done := make(chan struct{})
	go func() { runMountRetry(FolderMount{Target: target}, target); close(done) }()
	time.Sleep(20 * time.Millisecond)
	cancelMountRetry(target)
	unlock()
	<-done
	checkTrackedMount(FolderMount{Target: target})
	if mounted {
		t.Fatal("unmounted share was remounted")
	}
}
