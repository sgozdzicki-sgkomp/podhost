package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnsureSubID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "subuid")
	os.WriteFile(p, []byte("# comment\nbob:100000:65536\n"), 0o644)

	if err := ensureSubID(p, "alice", 1000000, 65536); err != nil {
		t.Fatal(err)
	}
	want := "# comment\nbob:100000:65536\nalice:1000000:65536\n"
	if got := readFile(t, p); got != want {
		t.Fatalf("got %q want %q", got, want)
	}

	// Idempotency: the second call makes no changes.
	st1, _ := os.Stat(p)
	if err := ensureSubID(p, "alice", 1000000, 65536); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != want {
		t.Fatalf("after second call: %q", got)
	}
	st2, _ := os.Stat(p)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Error("file was rewritten despite no changes")
	}
}

func TestEnsureSubIDReplacesAutoAllocated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "subuid")
	// useradd added its own range starting at 100000.
	os.WriteFile(p, []byte("alice:100000:65536\n"), 0o644)
	if err := ensureSubID(p, "alice", 1000000, 65536); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "alice:1000000:65536\n" {
		t.Fatalf("got %q", got)
	}
}

func TestEnsureSubIDOverlap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "subuid")
	orig := "bob:1000100:65536\n"
	os.WriteFile(p, []byte(orig), 0o644)
	err := ensureSubID(p, "alice", 1000000, 65536)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	if readFile(t, p) != orig {
		t.Error("file changed despite conflict")
	}
}

func TestEnsureSubIDMissingFileAndBounds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "subgid")
	if err := ensureSubID(p, "alice", 200000, 65536); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "alice:200000:65536\n" {
		t.Fatalf("got %q", got)
	}
	if err := ensureSubID(p, "x", maxSubID-10, 65536); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestRemoveSubID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "subuid")
	os.WriteFile(p, []byte("bob:100000:65536\nalice:1000000:65536\n"), 0o644)
	if err := removeSubID(p, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "bob:100000:65536\n" {
		t.Fatalf("got %q", got)
	}
	if err := removeSubID(p, "alice"); err != nil { // A missing entry is not an error.
		t.Fatal(err)
	}
	if err := removeSubID(filepath.Join(t.TempDir(), "nie-ma"), "alice"); err != nil {
		t.Fatal(err)
	}
}
