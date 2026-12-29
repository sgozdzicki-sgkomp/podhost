package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner records calls and mocks getent/useradd.
type fakeRunner struct {
	mu      sync.Mutex
	calls   []string
	users   map[string]string // nazwa -> linia passwd
	failOn  string            // Prefix of the command that should fail.
	homeDir string
	nextUID int

	units          map[string]string // Unit file (written "as the user") -> contents.
	active         map[string]string // Service -> ActiveState.
	volumes        map[string]bool   // Podman volume names.
	stdins         []string          // stdin from RunAs calls (for assertions).
	escapeBind     bool              // Simulate a bind mount resolving outside the project directory.
	quadletRejects bool              // Simulates Quadlet rejecting a definition.
	groups         map[string]string // nazwa -> linia /etc/group
	passwords      map[string]string // Username -> password (set by chpasswd).
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return f.RunInput(ctx, "", name, args...)
}

func (f *fakeRunner) RunInput(_ context.Context, stdin string, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	if f.failOn != "" && strings.HasPrefix(line, f.failOn) {
		return "", &CmdError{Cmd: name, Args: args, ExitCode: 1, Stderr: "boom"}
	}
	switch name {
	case "getent":
		if args[0] == "group" {
			if l, ok := f.groups[args[1]]; ok {
				return l + "\n", nil
			}
			return "", &CmdError{Cmd: name, Args: args, ExitCode: 2}
		}
		if l, ok := f.users[args[1]]; ok {
			return l + "\n", nil
		}
		return "", &CmdError{Cmd: name, Args: args, ExitCode: 2}
	case "useradd":
		user := args[len(args)-1]
		home := filepath.Join(f.homeDir, user)
		os.MkdirAll(home, 0o755)
		f.users[user] = fmt.Sprintf("%s:x:%d:%d:podhost account:%s:/usr/sbin/nologin", user, f.nextUID, f.nextUID, home)
		f.nextUID++
	case "userdel":
		delete(f.users, args[len(args)-1])
	case "chpasswd":
		user, pw, _ := strings.Cut(strings.TrimSuffix(stdin, "\n"), ":")
		f.passwords[user] = pw
	case "unix_chkpwd":
		pw := strings.TrimSuffix(stdin, "\x00")
		if want, ok := f.passwords[args[0]]; !ok || pw == "" || pw != want {
			return "", &CmdError{Cmd: name, Args: args, ExitCode: 7}
		}
	}
	return "", nil
}

func (f *fakeRunner) has(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeRunner) index(prefix string) int {
	for i, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func newTestManager(t *testing.T) (*Manager, *fakeRunner) {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.HomeBase = filepath.Join(dir, "home")
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.SubUIDFile = filepath.Join(dir, "subuid")
	cfg.SubGIDFile = filepath.Join(dir, "subgid")
	os.MkdirAll(cfg.HomeBase, 0o755)
	fr := &fakeRunner{
		users: map[string]string{}, groups: map[string]string{}, passwords: map[string]string{},
		units: map[string]string{}, active: map[string]string{}, volumes: map[string]bool{},
		homeDir: cfg.HomeBase, nextUID: 10000,
	}
	m := NewManager(cfg, fr)
	m.chown = func(string, int, int) error { return nil }
	m.spawn = func(*Cred, []string, []string, uint16, uint16) (*ptySession, error) {
		return nil, errors.New("spawn niepodmieniony")
	}
	m.now = func() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) }
	return m, fr
}

func TestCreateAccount(t *testing.T) {
	m, fr := newTestManager(t)
	lim := Limits{MemoryMax: "512M", CPUQuota: "50%", TasksMax: "256", IOWeight: 100}
	acc, err := m.Create(context.Background(), CreateRequest{Name: "alice", Limits: lim})
	if err != nil {
		t.Fatal(err)
	}
	if acc.UID != 10000 || acc.Source != SourceLocal || acc.SubIDStart != 1000000 || acc.SubIDCount != 65536 {
		t.Fatalf("%+v", acc)
	}
	for _, f := range []string{m.cfg.SubUIDFile, m.cfg.SubGIDFile} {
		if got := readFile(t, f); got != "alice:1000000:65536\n" {
			t.Errorf("%s: %q", f, got)
		}
	}
	if !fr.has("useradd --create-home --home-dir " + filepath.Join(m.cfg.HomeBase, "alice")) {
		t.Errorf("missing useradd: %v", fr.calls)
	}
	if !fr.has("useradd") || !strings.Contains(strings.Join(fr.calls, "\n"), "-K UID_MIN=10000 -K UID_MAX=59999 alice") {
		t.Errorf("useradd bez zakresu UID: %v", fr.calls)
	}
	if !(fr.index("loginctl enable-linger alice") < fr.index("systemctl set-property")) {
		t.Errorf("linger should be enabled before limits are applied: %v", fr.calls)
	}
	if !fr.has("systemctl set-property user-10000.slice MemoryMax=512M CPUQuota=50% TasksMax=256 IOWeight=100") {
		t.Errorf("missing set-property: %v", fr.calls)
	}
	if st, _ := os.Stat(acc.Home); st.Mode().Perm() != 0o700 {
		t.Errorf("home ma prawa %v", st.Mode().Perm())
	}
	got, err := m.Get("alice")
	if err != nil || got.UID != 10000 || got.Limits != lim {
		t.Fatalf("rekord: %+v %v", got, err)
	}

	// Repeating the operation returns a conflict.
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
}

func TestCreateValidation(t *testing.T) {
	m, fr := newTestManager(t)
	for _, name := range []string{"", "A", "-rf", "root", "a b", "../x", "x;y", strings.Repeat("a", 40), "podhost"} {
		if _, err := m.Create(context.Background(), CreateRequest{Name: name}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: expected ErrInvalid, got %v", name, err)
		}
	}
	if _, err := m.Create(context.Background(), CreateRequest{Name: "ok-user", Limits: Limits{MemoryMax: "x"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid limits: %v", err)
	}
	if len(fr.calls) != 0 {
		t.Errorf("validation should not run commands: %v", fr.calls)
	}
}

func TestCreateRollsBackOnFailure(t *testing.T) {
	m, fr := newTestManager(t)
	fr.failOn = "systemctl set-property"
	_, err := m.Create(context.Background(), CreateRequest{Name: "bob", Limits: Limits{MemoryMax: "1G"}})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !fr.has("userdel --remove bob") {
		t.Errorf("missing userdel rollback: %v", fr.calls)
	}
	if _, ok := fr.users["bob"]; ok {
		t.Error("user should have been deleted")
	}
	if _, err := m.Get("bob"); !errors.Is(err, ErrNotFound) {
		t.Errorf("record should not exist: %v", err)
	}
	if got := readFile(t, m.cfg.SubUIDFile); got != "" {
		t.Errorf("subuid was not cleaned up: %q", got)
	}
}

func TestAdoptExternal(t *testing.T) {
	m, fr := newTestManager(t)
	home := filepath.Join(m.cfg.HomeBase, "carol")
	fr.users["carol"] = "carol:*:10005:10005:LDAP:" + home + ":/bin/bash" // Home does not exist yet.

	acc, err := m.Adopt(context.Background(), "carol", Limits{TasksMax: "100"})
	if err != nil {
		t.Fatal(err)
	}
	if acc.Source != SourceExternal || acc.SubIDStart != 1000000+5*65536 {
		t.Fatalf("%+v", acc)
	}
	if st, err := os.Stat(home); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("home was not created correctly: %v %v", st, err)
	}
	if fr.has("useradd") {
		t.Error("adopt must not create an account")
	}

	// Deleting an external account must not call userdel or change its home directory.
	if err := m.Delete(context.Background(), "carol", false); err != nil {
		t.Fatal(err)
	}
	if fr.has("userdel") {
		t.Errorf("userdel called for an external account: %v", fr.calls)
	}
	if _, err := os.Stat(home); err != nil {
		t.Error("external account home directory should remain")
	}
	if got := readFile(t, m.cfg.SubUIDFile); got != "" {
		t.Errorf("subuid: %q", got)
	}
}

func TestAdoptRefusesOutOfRange(t *testing.T) {
	m, fr := newTestManager(t)
	fr.users["root"] = "root:x:0:0:root:/root:/bin/bash"
	fr.users["dave"] = "dave:x:1000:1000::/home/dave:/bin/bash"
	fr.users["erin"] = "erin:x:70000:70000::/home/erin:/bin/bash"
	for _, n := range []string{"dave", "erin"} {
		if _, err := m.Adopt(context.Background(), n, Limits{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", n, err)
		}
	}
	if _, err := m.Adopt(context.Background(), "root", Limits{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("root should be rejected (reserved name): %v", err)
	}
	if _, err := m.Adopt(context.Background(), "ghost", Limits{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("nonexistent account: %v", err)
	}
	if fr.has("loginctl") || fr.has("systemctl") {
		t.Errorf("no changes should have been made: %v", fr.calls)
	}
}

func TestDeleteLocal(t *testing.T) {
	m, fr := newTestManager(t)
	acc, err := m.Create(context.Background(), CreateRequest{Name: "frank"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(context.Background(), "frank", false); err != nil {
		t.Fatal(err)
	}
	if !fr.has("userdel frank") || fr.has("userdel --remove") {
		t.Errorf("home directory must not be removed without purge: %v", fr.calls)
	}
	if !(fr.index("loginctl disable-linger frank") < fr.index("loginctl terminate-user frank")) {
		t.Errorf("call order: %v", fr.calls)
	}
	if !fr.has("systemctl revert " + sliceUnit(acc.UID)) {
		t.Errorf("missing revert: %v", fr.calls)
	}
	if _, err := m.Get("frank"); !errors.Is(err, ErrNotFound) {
		t.Error("record should have been removed")
	}
}

func TestDeletePurge(t *testing.T) {
	m, fr := newTestManager(t)
	m.Create(context.Background(), CreateRequest{Name: "gina"})
	if err := m.Delete(context.Background(), "gina", true); err != nil {
		t.Fatal(err)
	}
	if !fr.has("userdel --remove gina") {
		t.Errorf("%v", fr.calls)
	}
}

func TestDeleteRefusesUnmanaged(t *testing.T) {
	m, fr := newTestManager(t)
	fr.users["henry"] = "henry:x:10010:10010::/home/henry:/bin/bash"
	if err := m.Delete(context.Background(), "henry", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if fr.has("userdel") || fr.has("loginctl") {
		t.Errorf("accounts without a record must not be modified: %v", fr.calls)
	}
}

func TestPurgeRefusedForExternal(t *testing.T) {
	m, fr := newTestManager(t)
	fr.users["ivy"] = "ivy:x:10020:10020::" + filepath.Join(m.cfg.HomeBase, "ivy") + ":/bin/bash"
	if _, err := m.Adopt(context.Background(), "ivy", Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(context.Background(), "ivy", true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestSetLimits(t *testing.T) {
	m, fr := newTestManager(t)
	m.Create(context.Background(), CreateRequest{Name: "jack", Limits: Limits{MemoryMax: "1G"}})
	fr.calls = nil
	acc, err := m.SetLimits(context.Background(), "jack", Limits{CPUQuota: "100%"})
	if err != nil {
		t.Fatal(err)
	}
	if acc.Limits != (Limits{CPUQuota: "100%"}) {
		t.Fatalf("%+v", acc.Limits)
	}
	if !(fr.index("systemctl revert") < fr.index("systemctl set-property")) {
		t.Errorf("revert przed set-property: %v", fr.calls)
	}
	if _, err := m.SetLimits(context.Background(), "nikt", Limits{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func TestParsePasswd(t *testing.T) {
	e, err := parsePasswd("alice:x:10000:10001:gecos:/home/alice:/bin/sh\n")
	if err != nil || e.UID != 10000 || e.GID != 10001 || e.Home != "/home/alice" {
		t.Fatalf("%+v %v", e, err)
	}
	if _, err := parsePasswd("garbage"); err == nil {
		t.Error("expected an error")
	}
}

// RunAs mocks commands run on behalf of a user: writing/removing a unit file,
// systemctl --user (show/start/stop) i podman.
func (f *fakeRunner) RunAs(_ context.Context, c Cred, stdin string, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := fmt.Sprintf("as:%d %s %s", c.UID, name, strings.Join(args, " "))
	f.calls = append(f.calls, line)
	f.stdins = append(f.stdins, stdin)
	if f.failOn != "" && strings.HasPrefix(line, f.failOn) {
		return "", &CmdError{Cmd: name, Args: args, ExitCode: 1, Stderr: "boom"}
	}
	switch name {
	case "sh":
		// args: -c <script> sh <paths relative to $HOME...>; f.units is keyed by file name.
		script, rels := args[1], args[3:]
		switch script {
		case writeRelScript:
			f.units[path.Base(rels[0])] = stdin
		case removeRelScript:
			for _, r := range rels {
				delete(f.units, path.Base(r))
			}
		case checkBindsScript:
			if f.escapeBind {
				return "", &CmdError{Cmd: name, Args: args, ExitCode: 3, Stderr: "bind mount " + rels[1] + " points outside the project directory"}
			}
		}
	case "systemctl":
		return f.systemctlUser(args), nil
	case "podman":
		if len(args) >= 2 && args[0] == "volume" {
			switch args[1] {
			case "ls":
				return strings.Join(sortedKeys(f.volumes), "\n"), nil
			case "create":
				name := args[len(args)-1]
				if f.volumes[name] {
					return "", &CmdError{Cmd: name, Args: args, ExitCode: 1, Stderr: "volume already exists"}
				}
				f.volumes[name] = true
				return name, nil
			case "rm":
				names := args[2:]
				if len(names) > 0 && names[0] == "--force" {
					names = names[1:]
				}
				for _, name := range names {
					if !f.volumes[name] {
						return "", &CmdError{Cmd: name, Args: args, ExitCode: 1, Stderr: "no such volume"}
					}
				}
				for _, name := range names {
					delete(f.volumes, name)
				}
				return strings.Join(names, "\n"), nil
			}
		}
	}
	return "", nil
}

func (f *fakeRunner) systemctlUser(args []string) string {
	verb := args[1] // args[0] == "--user"
	var units []string
	for _, a := range args[2:] {
		if strings.HasSuffix(a, ".service") {
			units = append(units, a)
		}
	}
	switch verb {
	case "start", "restart":
		for _, u := range units {
			f.active[u] = "active"
		}
	case "stop":
		for _, u := range units {
			f.active[u] = "inactive"
		}
	case "show":
		var b strings.Builder
		for _, u := range units {
			load := "not-found"
			base := strings.TrimSuffix(u, ".service")
			file := base + ".container"
			if strings.HasSuffix(base, "-network") {
				file = strings.TrimSuffix(base, "-network") + ".network"
			}
			if _, ok := f.units[file]; ok && !f.quadletRejects {
				load = "loaded"
			}
			st := f.active[u]
			if st == "" {
				st = "inactive"
			}
			fmt.Fprintf(&b, "Id=%s\nLoadState=%s\nActiveState=%s\nSubState=x\nResult=success\n\n", u, load, st)
		}
		return b.String()
	}
	return ""
}

// anyCall returns the number of calls containing a substring.
func (f *fakeRunner) anyCall(sub string) int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}
