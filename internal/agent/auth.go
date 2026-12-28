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
	RoleAdmin    = "admin"    // Member of AdminGroup (podhost-admin by default).
	RoleCustomer = "customer" // Account managed by the agent (has a registry record).
)

var (
	ErrAuth        = errors.New("authentication failed")
	ErrRateLimited = errors.New("too many failed attempts")
)

// loginNameRe matches sign-in names; it is broader than customer names and includes admin accounts.
var loginNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Identity describes an authenticated user.
type Identity struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	Role string `json:"role"`
}

func validatePassword(pw string) error {
	if n := utf8.RuneCountInString(pw); n < 10 || n > 128 {
		return invalidf("password must be 10 to 128 characters long")
	}
	if strings.ContainsAny(pw, "\x00\r\n") {
		return invalidf("password contains invalid characters")
	}
	return nil
}

// Authenticate verifies the system account password (using unix_chkpwd as root)
// and determines the user's role. Only administrators (members of AdminGroup)
// and customer accounts managed by the agent may sign in.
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
	// ErrInvalid: names such as root cannot be customer accounts and therefore cannot have a record.
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// A record is invalid after a UID change (for example, if an account was recreated outside the agent).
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

// checkPassword uses unix_chkpwd (part of PAM: libpam-modules-bin / pam). When called as
// root, it can verify any user's /etc/shadow password without CGO.
// The password is sent on stdin with a NUL terminator, never as a command-line argument.
//
// Limitation: LDAP/sssd accounts do not have passwords in /etc/shadow; they require
// a PAM authentication backend (see docs/agent-api.md).
func (m *Manager) checkPassword(ctx context.Context, username, password string) (bool, error) {
	_, err := m.cmdInput(ctx, password+"\x00", "unix_chkpwd", username, "nonull")
	if err == nil {
		return true, nil
	}
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode > 0 {
		return false, nil // Invalid credentials, locked account, or no shadow entry.
	}
	return false, err // For example, a missing unix_chkpwd is a server error, not an invalid password.
}

func (m *Manager) chpasswd(ctx context.Context, name, password string) error {
	_, err := m.cmdInput(ctx, name+":"+password+"\n", "chpasswd")
	if err == nil {
		return nil
	}
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode > 0 {
		// chpasswd stderr (e.g. "BAD PASSWORD") goes to the log; it does not contain the password.
		log.Printf("chpasswd %s: %s", name, ce.Stderr)
		return invalidf("password rejected by the system (password policy)")
	}
	return err
}

// SetPassword sets the password for a local account managed by the agent.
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
		return invalidf("the password for an external (LDAP) account is managed outside the panel")
	}
	return m.chpasswd(ctx, name, password)
}
