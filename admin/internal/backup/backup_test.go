package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	live := filepath.Join(dir, "server.conf")
	if err := os.WriteFile(live, []byte("[Auth]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Store{Dir: filepath.Join(dir, "backups"), Keep: 3, Files: map[string]string{"server.conf": live}}, live
}

func TestCreateListPrune(t *testing.T) {
	s, _ := newStore(t)
	for i := 0; i < 5; i++ {
		if _, err := s.Create("change"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("kept %d backups, want 3", len(list))
	}
	if list[0].Reason != "change" || len(list[0].Files) != 1 || list[0].Files[0] != "server.conf" {
		t.Fatalf("unexpected backup: %+v", list[0])
	}
}

// A REASON file left empty (the disk was full when it was written) used to
// make List panic, and with it every later change.
func TestEmptyReasonFile(t *testing.T) {
	s, _ := newStore(t)
	bad := filepath.Join(s.Dir, "20200101-000000")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "REASON"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("after a bad one"); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[1].ID != "20200101-000000" || list[1].Reason != "" {
		t.Fatalf("unexpected list: %+v", list)
	}
}

// A backup that cannot be written whole is not kept.
func TestCreateFailureLeavesNothing(t *testing.T) {
	s, _ := newStore(t)
	s.Files["broken"] = t.TempDir() // a directory: copying it fails
	if _, err := s.Create("x"); err == nil {
		t.Fatal("Create succeeded with an unreadable file")
	}
	list, _ := s.List()
	if len(list) != 0 {
		t.Fatalf("a failed backup was kept: %+v", list)
	}
}
