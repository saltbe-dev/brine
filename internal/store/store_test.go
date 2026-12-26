package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "brine.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.AddProject(ctx, Project{ID: "p-1", Name: "api", HostPath: "/src/api", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddProject(ctx, Project{ID: "p-2", Name: "api", HostPath: "/src/other", CreatedAt: now}); err == nil {
		t.Fatal("duplicate project name accepted")
	}
	x := Session{ID: "s-000000000001", ProjectID: "p-1", Name: "api-1", CLI: "claude", Status: StatusCreating,
		ContainerName: "brine-s-000000000001", ClonePath: "/d/ws", Branch: "brine/api-1", CreatedBy: "user", CreatedAt: now, UpdatedAt: now}
	if err := s.AddSession(ctx, x); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, x.ID, StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.Session(ctx, "api-1")
	if err != nil || got.Status != StatusRunning || got.Branch != "brine/api-1" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if n, _ := s.CountActive(ctx, ""); n != 1 {
		t.Fatalf("active = %d", n)
	}
	// a deleted session frees its name
	if err := s.SetStatus(ctx, x.ID, StatusDeleted, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, "api-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted session still found: %v", err)
	}
	x.ID, x.ContainerName = "s-000000000002", "brine-s-000000000002"
	if err := s.AddSession(ctx, x); err != nil {
		t.Fatalf("name not reusable after delete: %v", err)
	}
	s.Close()

	// reopening keeps data and does not re-run migrations
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, _ := s.Sessions(ctx, true)
	if len(all) != 2 {
		t.Fatalf("sessions after reopen = %d", len(all))
	}
}
