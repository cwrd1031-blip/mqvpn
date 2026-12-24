package manager

import (
	"errors"
	"testing"
	"time"
)

// A change that could not be saved must not stay in memory: it used to show
// in the list (and count toward the daily limit) until the next restart.
func TestFailedSaveLeavesNoTrace(t *testing.T) {
	m, _, conf := setup(t)
	if _, _, err := enrollOK(m, "first phone", "dev-1"); err != nil {
		t.Fatal(err)
	}
	m.backups.Files["broken"] = t.TempDir() // a directory: every backup fails now

	if _, err := m.Add("laptop", "Laptop", SourceManual); err == nil {
		t.Fatal("Add succeeded although the backup failed")
	}
	if _, err := m.Enroll("second phone", "dev-2", 0, false); err == nil {
		t.Fatal("Enroll succeeded although the backup failed")
	}
	if _, err := m.Enroll("third phone", "dev-3", 0, true); err == nil {
		t.Fatal("Enroll (approval) succeeded although the backup failed")
	}
	if _, err := m.Disable("master"); err == nil {
		t.Fatal("Disable succeeded although the backup failed")
	}
	conns, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 2 {
		t.Fatalf("list has %d connections after failed changes, want 2: %+v", len(conns), conns)
	}
	for _, c := range conns {
		if c.Disabled || c.Pending {
			t.Fatalf("a failed change stayed in memory: %+v", c)
		}
	}
	if n := m.EnrolledToday(); n != 1 {
		t.Fatalf("failed sign-ins were counted: %d today, want 1", n)
	}
	if u := confUsers(t, conf); len(u) != 2 {
		t.Fatalf("server.conf has %d users, want 2", len(u))
	}

	// Once backups work again, so does everything else, the lock included.
	delete(m.backups.Files, "broken")
	done := make(chan error, 1)
	go func() {
		_, err := m.Enroll("second phone", "dev-2", 0, false)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Enroll hangs after failed changes")
	}
}

// A sign-in that gets no address (the subnet is full) does not use up one of
// the day's new devices.
func TestEnrollCountsOnlyDevicesWithAnAddress(t *testing.T) {
	m, _, _ := setup(t)
	n := 0
	for ; n < 20; n++ {
		if _, err := m.Enroll("phone", "dev-"+string(rune('a'+n)), 0, false); err != nil {
			break
		}
	}
	if n == 0 || n == 20 {
		t.Fatalf("expected the /29 to fill up, enrolled %d", n)
	}
	if got := m.EnrolledToday(); got != n {
		t.Fatalf("counted %d devices today, enrolled %d", got, n)
	}
}

// A device that signed in before gets the same connection back.
func TestEnrollKnownDevice(t *testing.T) {
	m, _, _ := setup(t)
	first, _, err := enrollOK(m, "phone", "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := m.Enroll("phone", "dev-1", 0, false)
	if err != nil || !again.Reused || again.Name != first || again.Link == "" {
		t.Fatalf("second sign-in: %+v, %v", again, err)
	}
	if _, err := m.Disable(first); err != nil {
		t.Fatal(err)
	}
	if r, err := m.Enroll("phone", "dev-1", 0, false); !errors.Is(err, ErrIsDisabled) || r.Name != first {
		t.Fatalf("disabled device: %+v, %v", r, err)
	}
}

func enrollOK(m *Manager, label, id string) (name, link string, err error) {
	r, err := m.Enroll(label, id, 0, false)
	return r.Name, r.Link, err
}
