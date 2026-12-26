package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// A Phase 1/2 database upgrades in place and keeps its rows.
func TestMigrateFromV1(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "brine.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(migrations[0] + `; PRAGMA user_version = 1;
		INSERT INTO projects VALUES('p-1','api','/src/api',1);
		INSERT INTO sessions(id,project_id,name,cli,status,container_name,clone_path,branch,created_at,updated_at)
		VALUES('s-000000000001','p-1','api-1','shell','running','brine-s-000000000001','/w','brine/api-1',1,1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x, err := s.Session(ctx, "api-1")
	if err != nil || x.FolderID != "" || x.TrashedAt != nil {
		t.Fatalf("%+v %v", x, err)
	}
	if p, err := s.Project(ctx, "api"); err != nil || p.FolderID != "" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestFolders(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Now()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.AddFolder(ctx, Folder{ID: "f-1", Name: "Work", CreatedAt: now}))
	must(s.AddFolder(ctx, Folder{ID: "f-2", Name: "Clients", ParentID: "f-1", CreatedAt: now}))
	if err := s.AddFolder(ctx, Folder{ID: "f-3", Name: "Deep", ParentID: "f-2", CreatedAt: now}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second nesting level accepted: %v", err)
	}
	must(s.AddProject(ctx, Project{ID: "p-1", Name: "api", HostPath: "/src/api", CreatedAt: now}))
	must(s.SetProjectFolder(ctx, "p-1", "f-2"))
	must(s.AddSession(ctx, Session{ID: "s-000000000001", ProjectID: "p-1", Name: "api-1", CLI: "shell", Status: StatusRunning,
		ContainerName: "c", ClonePath: "/w", Branch: "brine/api-1", CreatedBy: "user", FolderID: "f-1", CreatedAt: now, UpdatedAt: now}))
	fs, _ := s.Folders(ctx)
	if len(fs) != 2 || fs[0].ID != "f-1" || fs[1].ParentID != "f-1" {
		t.Fatalf("folders %+v", fs)
	}
	// Deleting the parent removes the child and unfiles what they held.
	must(s.DeleteFolder(ctx, "f-1"))
	if fs, _ := s.Folders(ctx); len(fs) != 0 {
		t.Fatalf("folders left: %+v", fs)
	}
	p, _ := s.Project(ctx, "api")
	x, _ := s.Session(ctx, "api-1")
	if p.FolderID != "" || x.FolderID != "" {
		t.Fatalf("still filed: project %q session %q", p.FolderID, x.FolderID)
	}
	if err := s.SetProjectFolder(ctx, "p-1", "nope"); err == nil {
		t.Fatal("unknown folder accepted")
	}
}

func TestTrashAndSettings(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Now()
	_ = s.AddProject(ctx, Project{ID: "p-1", Name: "api", HostPath: "/src/api", CreatedAt: now})
	_ = s.AddSession(ctx, Session{ID: "s-000000000001", ProjectID: "p-1", Name: "api-1", CLI: "shell", Status: StatusRunning,
		ContainerName: "c", ClonePath: "/w", Branch: "brine/api-1", CreatedBy: "user", CreatedAt: now, UpdatedAt: now})
	if err := s.MarkTrashed(ctx, "s-000000000001", now); err != nil {
		t.Fatal(err)
	}
	x, _ := s.Session(ctx, "api-1")
	if x.Status != StatusTrashed || x.TrashedAt == nil {
		t.Fatalf("%+v", x)
	}
	if n, _ := s.CountActive(ctx, ""); n != 0 {
		t.Fatalf("trashed session counted as active: %d", n)
	}
	if err := s.ClearTrashed(ctx, x.ID, StatusRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearTrashed(ctx, x.ID, StatusRunning); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restored twice: %v", err)
	}
	if _, ok, _ := s.Setting(ctx, "trash.days"); ok {
		t.Fatal("unset setting reported as set")
	}
	_ = s.SetSetting(ctx, "trash.days", "30")
	_ = s.SetSetting(ctx, "trash.days", "7")
	if v, ok, _ := s.Setting(ctx, "trash.days"); !ok || v != "7" {
		t.Fatalf("setting = %q %v", v, ok)
	}
}

func TestDevicesAndPairing(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Now()
	h := bytes.Repeat([]byte{7}, 32)
	if err := s.AddDevice(ctx, Device{ID: "d-1", Name: "Phone", CreatedAt: now}, h); err != nil {
		t.Fatal(err)
	}
	if d, err := s.DeviceByToken(ctx, h); err != nil || d.Name != "Phone" {
		t.Fatalf("%+v %v", d, err)
	}
	if err := s.RevokeDevice(ctx, "d-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceByToken(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked device still authenticates")
	}
	code := bytes.Repeat([]byte{9}, 32)
	_ = s.AddPairingCode(ctx, code, now.Add(10*time.Minute), RoleView)
	if role, err := s.UsePairingCode(ctx, code, now); err != nil || role != RoleView {
		t.Fatal(role, err)
	}
	if _, err := s.UsePairingCode(ctx, code, now); err == nil {
		t.Fatal("pairing code used twice")
	}
	old := bytes.Repeat([]byte{8}, 32)
	_ = s.AddPairingCode(ctx, old, now.Add(-time.Second), "")
	if _, err := s.UsePairingCode(ctx, old, now); err == nil {
		t.Fatal("expired pairing code accepted")
	}
}
