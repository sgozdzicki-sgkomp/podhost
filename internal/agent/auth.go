package agent

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	RoleAdmin    = "admin"    // członek grupy AdminGroup (domyślnie podhost-admin)
	RoleCustomer = "customer" // konto zarządzane przez agenta (ma rekord w rejestrze)
)

var (
	ErrAuth        = errors.New("authentication failed")
	ErrRateLimited = errors.New("too many failed attempts")
)

// loginNameRe: nazwy kont do logowania (szersze niż nazwy klientów – obejmuje konta adminów).
var loginNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Identity opisuje zalogowanego użytkownika.
type Identity struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	Role string `json:"role"`
}

func validatePassword(pw string) error {
	if n := utf8.RuneCountInString(pw); n < 10 || n > 128 {
		return invalidf("hasło musi mieć od 10 do 128 znaków")
	}
	if strings.ContainsAny(pw, "\x00\r\n") {
		return invalidf("hasło zawiera niedozwolone znaki")
	}
	return nil
}

// Authenticate weryfikuje hasło systemowe konta (przez unix_chkpwd, jako root)
// i ustala rolę. Loguje się mogą tylko administratorzy (grupa AdminGroup)
// oraz konta klientów zarządzane przez agenta – nikt inny, np. root czy konta usług.
func (m *Manager) Authenticate(ctx context.Context, username, password string) (*Identity, error) {
	if !loginNameRe.MatchString(username) || password == "" || len(password) > 1024 || strings.ContainsRune(password, 0) {
		return nil, ErrAuth
	}
	if m.authLimit.Blocked(username) {
		return nil, ErrRateLimited
	}
	id, err := m.authenticate(ctx, username, password)
	switch {
	case err == nil:
		m.authLimit.Reset(username)
		return id, nil
	case errors.Is(err, ErrAuth):
		m.authLimit.Fail(username)
	}
	return nil, err
}

func (m *Manager) authenticate(ctx context.Context, username, password string) (*Identity, error) {
	e, err := m.lookup(ctx, username)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrAuth
	}
	if err != nil {
		return nil, err
	}
	role, err := m.roleOf(ctx, e)
	if err != nil {
		return nil, err
	}
	if role == "" {
		return nil, ErrAuth
	}
	ok, err := m.checkPassword(ctx, username, password)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrAuth
	}
	return &Identity{Name: e.Name, UID: e.UID, Role: role}, nil
}

func (m *Manager) roleOf(ctx context.Context, e *passwdEntry) (string, error) {
	admin, err := m.isAdmin(ctx, e)
	if err != nil {
		return "", err
	}
	if admin {
		return RoleAdmin, nil
	}
	rec, err := m.store.get(e.Name)
	// ErrInvalid: nazwa (np. root) nie może być kontem klienta, więc rekordu mieć nie może
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// rekord po zmianie UID-a (np. konto skasowane i założone ponownie poza agentem) jest nieważny
	if rec.UID != e.UID {
		return "", nil
	}
	return RoleCustomer, nil
}

func (m *Manager) isAdmin(ctx context.Context, e *passwdEntry) (bool, error) {
	out, err := m.cmd(ctx, "getent", "group", m.cfg.AdminGroup)
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode == 2 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	f := strings.Split(line, ":")
	if len(f) != 4 {
		return false, nil
	}
	if gid, err := strconv.Atoi(f[2]); err == nil && gid == e.GID {
		return true, nil
	}
	for _, member := range strings.Split(f[3], ",") {
		if member == e.Name {
			return true, nil
		}
	}
	return false, nil
}

// checkPassword używa unix_chkpwd (część PAM: libpam-modules-bin / pam). Wołany jako
// root potrafi sprawdzić hasło dowolnego użytkownika z /etc/shadow, bez CGO.
// Hasło idzie przez stdin zakończone NUL-em, nigdy w argumentach.
//
// Ograniczenie: konta z LDAP/sssd nie mają haseł w /etc/shadow – dla nich potrzebny
// będzie backend PAM (patrz docs/agent-api.md).
func (m *Manager) checkPassword(ctx context.Context, username, password string) (bool, error) {
	_, err := m.cmdInput(ctx, password+"\x00", "unix_chkpwd", username, "nonull")
	if err == nil {
		return true, nil
	}
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode > 0 {
		return false, nil // zły login/hasło, konto zablokowane, brak wpisu w shadow
	}
	return false, err // np. brak unix_chkpwd – to błąd serwera, nie "złe hasło"
}

func (m *Manager) chpasswd(ctx context.Context, name, password string) error {
	_, err := m.cmdInput(ctx, name+":"+password+"\n", "chpasswd")
	if err == nil {
		return nil
	}
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode > 0 {
		// stderr chpasswd (np. "BAD PASSWORD") tylko do logu; nie zawiera hasła
		log.Printf("chpasswd %s: %s", name, ce.Stderr)
		return invalidf("hasło odrzucone przez system (polityka haseł)")
	}
	return err
}

// SetPassword ustawia hasło konta lokalnego zarządzanego przez agenta.
func (m *Manager) SetPassword(ctx context.Context, name, password string) error {
	if err := validateName(name); err != nil {
		return err
	}
	if err := validatePassword(password); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.store.get(name)
	if err != nil {
		return err
	}
	if acc.Source != SourceLocal {
		return invalidf("hasło konta zewnętrznego (LDAP) jest zarządzane poza panelem")
	}
	return m.chpasswd(ctx, name, password)
}
