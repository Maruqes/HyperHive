package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"512SvMan/db"
)

func TestDiskOnShareMatchesWholeComponents(t *testing.T) {
	for disk, want := range map[string]bool{
		"/mnt/shared/data/vm/vm.qcow2":  true,
		"/mnt/shared/data2/vm/vm.qcow2": false,
		"":                              false,
	} {
		if got := onShare(disk, "/mnt/shared/data/"); got != want {
			t.Errorf("onShare(%q) = %v, want %v", disk, got, want)
		}
	}
}

func TestValidateVMNameRejectsPaths(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "a/b"} {
		if validateVMName(name) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if err := validateVMName("web-1.prod"); err != nil {
		t.Error(err)
	}
}

func TestAutomaticBackupFailureKeepsScheduleAndRetention(t *testing.T) {
	original := db.DB
	var err error
	db.DB, err = sql.Open("sqlite3", filepath.Join(t.TempDir(), "autobak.db"))
	if err != nil {
		t.Fatal(err)
	}
	originalRun := runAutomaticBackup
	t.Cleanup(func() { db.DB.Close(); db.DB, runAutomaticBackup = original, originalRun })
	ctx := context.Background()
	for _, create := range []func(context.Context) error{db.CreateTableBackups, db.CreateTableAutomaticBackup} {
		if err := create(ctx); err != nil {
			t.Fatal(err)
		}
	}

	root := t.TempDir()
	count := 0
	insert := func() error {
		count++
		path := filepath.Join(root, fmt.Sprintf("backup-%d", count), "guest.qcow2")
		writeFile(t, path, "disk")
		if err := db.InsertVirshBackup(ctx, &db.VirshBackup{Name: "guest", Path: path, NfsId: 1, Automatic: true}); err != nil {
			return err
		}
		_, err := db.DB.Exec(`UPDATE virsh_backups SET created_at = ? WHERE path = ?`, fmt.Sprintf("2026-01-%02d 00:00:00", count), path)
		return err
	}
	if err := db.AddAutomaticBackup(ctx, &db.AutomaticBackup{VmName: "guest", FrequencyDays: 1, NfsMountId: 1, MaxBackupsRetain: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	schedule := func() db.AutomaticBackup {
		all, err := db.GetAllAutomaticBackups(ctx)
		if err != nil || len(all) != 1 {
			t.Fatal("schedule", all, err)
		}
		return all[0]
	}
	if err := insert(); err != nil {
		t.Fatal(err)
	}

	v := &VirshService{}
	runAutomaticBackup = func(context.Context, *VirshService, string, int) error { return errors.New("copy failed") }
	if err := v.createAutoBak(ctx, schedule()); err == nil {
		t.Fatal("failed copy reported success")
	}
	if schedule().LastBackupTime != nil {
		t.Fatal("failed copy recorded as done")
	}

	runAutomaticBackup = func(context.Context, *VirshService, string, int) error { return insert() }
	if err := v.createAutoBak(ctx, schedule()); err != nil {
		t.Fatal(err)
	}
	backups, err := db.GetAutomaticBackups(ctx, "guest")
	if err != nil || len(backups) != 1 || filepath.Base(filepath.Dir(backups[0].Path)) != "backup-2" {
		t.Fatal("retention kept", len(backups), err)
	}
}

func TestRunningMoveBlocksStart(t *testing.T) {
	f := newRevertFixture(t)
	op := &db.DiskOperation{Kind: "move", Name: "data", VMName: "guest"}
	if err := db.BeginDiskOperation(f.ctx, op); err != nil {
		t.Fatal(err)
	}
	lock, err := diskWorker(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseDuringRevert(f.ctx, "guest"); !errors.Is(err, ErrRevertConflict) {
		t.Fatal("running move allowed start:", err)
	}
	lock.Unlock()
	if err := refuseDuringRevert(f.ctx, "guest"); err != nil {
		t.Fatal("idle unresolved move blocks start:", err)
	}
}
