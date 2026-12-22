package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const goodPW = "Dlugie-Haslo-123"

func setupAuth(t *testing.T) (*Manager, *fakeRunner) {
	t.Helper()
	m, fr := newTestManager(t)
	fr.users["moon"] = "moon:x:1000:1000::/home/moon:/bin/bash"
	fr.users["root"] = "root:x:0:0:root:/root:/bin/bash"
	fr.users["daemon2"] = "daemon2:x:1500:1500::/nonexistent:/usr/sbin/nologin"
	fr.groups["podhost-admin"] = "podhost-admin:x:990:moon"
	fr.passwords["moon"] = goodPW
	fr.passwords["root"] = goodPW
	fr.passwords["daemon2"] = goodPW
	return m, fr
}

func TestAuthenticateAdminByGroupMember(t *testing.T) {
	m, _ := setupAuth(t)
	id, err := m.Authenticate(context.Background(), "moon", goodPW)
	if err != nil || id.Role != RoleAdmin || id.UID != 1000 {
		t.Fatalf("%+v %v", id, err)
	}
}

func TestAuthenticateAdminByPrimaryGroup(t *testing.T) {
	m, fr := setupAuth(t)
	fr.users["ola"] = "ola:x:1001:990::/home/ola:/bin/bash" // gid 990 = podhost-admin
	fr.passwords["ola"] = goodPW
	id, err := m.Authenticate(context.Background(), "ola", goodPW)
	if err != nil || id.Role != RoleAdmin {
		t.Fatalf("%+v %v", id, err)
	}
}

func TestAuthenticateCustomer(t *testing.T) {
	m, _ := setupAuth(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice", Password: goodPW}); err != nil {
		t.Fatal(err)
	}
	id, err := m.Authenticate(context.Background(), "alice", goodPW)
	if err != nil || id.Role != RoleCustomer || id.Name != "alice" {
		t.Fatalf("%+v %v", id, err)
	}
}

func TestAuthenticateDenied(t *testing.T) {
	m, fr := setupAuth(t)
	ctx := context.Background()
	// root i konto usługi mają poprawne hasło, ale nie są ani adminem, ani klientem
	for _, u := range []string{"root", "daemon2"} {
		if _, err := m.Authenticate(ctx, u, goodPW); !errors.Is(err, ErrAuth) {
			t.Errorf("%s: oczekiwano ErrAuth, jest %v", u, err)
		}
	}
	// zły login, nieistniejący, puste hasło, niepoprawna nazwa
	for _, c := range [][2]string{{"moon", "zle"}, {"ghost", goodPW}, {"moon", ""}, {"../etc", goodPW}, {"Moon", goodPW}} {
		if _, err := m.Authenticate(ctx, c[0], c[1]); !errors.Is(err, ErrAuth) {
			t.Errorf("%v: oczekiwano ErrAuth, jest %v", c, err)
		}
	}
	// rekord klienta po zmianie UID-a jest nieważny
	m.Create(ctx, CreateRequest{Name: "bob", Password: goodPW})
	fr.users["bob"] = "bob:x:10999:10999::/home/bob:/bin/bash"
	if _, err := m.Authenticate(ctx, "bob", goodPW); !errors.Is(err, ErrAuth) {
		t.Errorf("stary rekord z innym UID: %v", err)
	}
}

func TestAuthenticateRateLimit(t *testing.T) {
	m, _ := setupAuth(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := m.Authenticate(ctx, "moon", "zle-haslo"); !errors.Is(err, ErrAuth) {
			t.Fatalf("próba %d: %v", i, err)
		}
	}
	// teraz nawet poprawne hasło jest blokowane
	if _, err := m.Authenticate(ctx, "moon", goodPW); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("oczekiwano ErrRateLimited, jest %v", err)
	}
	// inne konto nie jest dotknięte
	fr := m.run.(*fakeRunner)
	fr.users["ola"] = "ola:x:1001:990::/home/ola:/bin/bash"
	fr.passwords["ola"] = goodPW
	if _, err := m.Authenticate(ctx, "ola", goodPW); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticateMissingHelperIsServerError(t *testing.T) {
	m, fr := setupAuth(t)
	fr.failOn = "unix_chkpwd"
	// failOn zwraca CmdError z exit 1 (jak zły login) – sprawdzamy, że to nie daje sukcesu
	if _, err := m.Authenticate(context.Background(), "moon", goodPW); err == nil {
		t.Fatal("oczekiwano błędu")
	}
}

func TestCreateWithPassword(t *testing.T) {
	m, fr := setupAuth(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice", Password: goodPW}); err != nil {
		t.Fatal(err)
	}
	if fr.passwords["alice"] != goodPW {
		t.Fatal("hasło nie ustawione")
	}
	for _, c := range fr.calls {
		if strings.Contains(c, goodPW) {
			t.Fatalf("hasło wyciekło do argumentów polecenia: %q", c)
		}
	}
	// za krótkie hasło odrzucone zanim cokolwiek się wykona
	fr.calls = nil
	if _, err := m.Create(context.Background(), CreateRequest{Name: "carl", Password: "krotkie"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if len(fr.calls) != 0 {
		t.Errorf("walidacja hasła powinna być przed poleceniami: %v", fr.calls)
	}
}

func TestSetPassword(t *testing.T) {
	m, fr := setupAuth(t)
	ctx := context.Background()
	m.Create(ctx, CreateRequest{Name: "alice"})
	if err := m.SetPassword(ctx, "alice", "Nowe-Haslo-456!"); err != nil {
		t.Fatal(err)
	}
	if fr.passwords["alice"] != "Nowe-Haslo-456!" {
		t.Error("hasło nie zmienione")
	}
	for _, bad := range []string{"", "krotkie", "ma\nnowa-linia-123", strings.Repeat("x", 200)} {
		if err := m.SetPassword(ctx, "alice", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := m.SetPassword(ctx, "moon", goodPW); !errors.Is(err, ErrNotFound) {
		t.Errorf("konto bez rekordu: %v", err)
	}
	// konto zewnętrzne (LDAP): hasło poza panelem
	fr.users["ext"] = "ext:*:10050:10050::/tmp/x:/bin/bash"
	if _, err := m.Adopt(ctx, "ext", Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetPassword(ctx, "ext", goodPW); !errors.Is(err, ErrInvalid) {
		t.Errorf("zewnętrzne: %v", err)
	}
}
