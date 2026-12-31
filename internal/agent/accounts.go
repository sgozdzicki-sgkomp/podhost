package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sgozdzicki-sgkomp/podhost/internal/ratelimit"
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)

var reservedNames = map[string]bool{
	"root": true, "podhost": true, "nobody": true, "daemon": true, "bin": true,
	"sys": true, "sync": true, "games": true, "man": true, "lp": true,
	"mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true,
	"backup": true, "list": true, "irc": true, "sshd": true, "caddy": true,
	"admin": true, "postmaster": true, "systemd-network": true,
}

func validateName(name string) error {
	if !nameRe.MatchString(name) {
		return invalidf("account name %q: must match [a-z][a-z0-9_-] and be 2–31 characters long", name)
	}
	if reservedNames[name] {
		return invalidf("account name %q is reserved", name)
	}
	return nil
}

type CreateRequest struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"` // Optional; an account without a password is locked.
	Limits   Limits `json:"limits"`
}

type AdoptRequest struct {
	Limits Limits `json:"limits"`
}

type passwdEntry struct {
	Name     string
	UID, GID int
	Home     string
}

// Manager performs account operations. Mutating operations are serialized (mu)
// because they modify shared files such as /etc/passwd and subuid.
type Manager struct {
	cfg   Config
	run   Runner
	store store
	mu    sync.Mutex

	authLimit *ratelimit.Limiter // Failed sign-ins per username.

	containers containerStore
	projects   projectStore
	templates  templateStore
	cLocks     sync.Map // account -> *sync.Mutex (container operations)
	exposureMu sync.Mutex
	shellMu    sync.Mutex
	shells     map[string]int // account -> number of open terminals

	// podmieniane w testach
	spawn     func(c *Cred, argv, env []string, cols, rows uint16) (*ptySession, error)
	shellArgv func(container string) []string

	chown func(path string, uid, gid int) error // podmieniane w testach
	now   func() time.Time
}

func NewManager(cfg Config, r Runner) *Manager {
	return &Manager{
		cfg: cfg, run: r, store: store{dir: cfg.StateDir},
		authLimit:  ratelimit.New(5, 10*time.Minute),
		containers: containerStore{dir: cfg.StateDir}, projects: projectStore{dir: cfg.StateDir},
		templates: templateStore{dir: cfg.StateDir}, shells: map[string]int{},
		spawn: startPTY, shellArgv: podmanShellArgv,
		chown: os.Chown, now: time.Now,
	}
}

func (m *Manager) cmd(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return m.run.Run(ctx, name, args...)
}

func (m *Manager) cmdInput(ctx context.Context, stdin, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return m.run.RunInput(ctx, stdin, name, args...)
}

// lookup queries NSS through getent (also supporting sssd/LDAP). We do not use os/user
// because with CGO_ENABLED=0 it reads only /etc/passwd.
func (m *Manager) lookup(ctx context.Context, name string) (*passwdEntry, error) {
	out, err := m.cmd(ctx, "getent", "passwd", name)
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode == 2 {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return parsePasswd(out)
}

func parsePasswd(out string) (*passwdEntry, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	f := strings.Split(line, ":")
	if len(f) != 7 {
		return nil, fmt.Errorf("unexpected getent format: %q", line)
	}
	uid, err1 := strconv.Atoi(f[2])
	gid, err2 := strconv.Atoi(f[3])
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("invalid UID/GID in: %q", line)
	}
	return &passwdEntry{Name: f[0], UID: uid, GID: gid, Home: f[5]}, nil
}

func (m *Manager) checkRange(uid int) error {
	if uid < 0 || uint32(uid) < m.cfg.UIDMin || uint32(uid) > m.cfg.UIDMax {
		return invalidf("UID %d is outside the agent-managed range (%d–%d)", uid, m.cfg.UIDMin, m.cfg.UIDMax)
	}
	return nil
}

func (m *Manager) subIDStart(uid int) (uint64, error) {
	if err := m.checkRange(uid); err != nil {
		return 0, err
	}
	count := uint64(m.cfg.SubIDCount)
	start := uint64(m.cfg.SubIDBase) + uint64(uint32(uid)-m.cfg.UIDMin)*count
	if start+count > maxSubID {
		return 0, invalidf("subid range for UID %d exceeds 2^32", uid)
	}
	return start, nil
}

func (m *Manager) ensureHome(e *passwdEntry, harden bool) error {
	if !filepath.IsAbs(e.Home) || filepath.Clean(e.Home) != e.Home || e.Home == "/" {
		return invalidf("unsafe home directory %q", e.Home)
	}
	st, err := os.Stat(e.Home)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(e.Home, 0o700); err != nil {
			return err
		}
		if err := m.chown(e.Home, e.UID, e.GID); err != nil {
			return err
		}
	case err != nil:
		return err
	case !st.IsDir():
		return invalidf("home directory %q is not a directory", e.Home)
	}
	if harden {
		return os.Chmod(e.Home, 0o700)
	}
	return nil
}

// provision is idempotent: subordinate IDs, linger, and limits can be applied repeatedly.
func (m *Manager) provision(ctx context.Context, e *passwdEntry, source string, lim Limits, harden bool, created time.Time) (*Account, error) {
	start, err := m.subIDStart(e.UID)
	if err != nil {
		return nil, err
	}
	if err := m.ensureHome(e, harden); err != nil {
		return nil, err
	}
	count := uint64(m.cfg.SubIDCount)
	if err := ensureSubID(m.cfg.SubUIDFile, e.Name, start, count); err != nil {
		return nil, fmt.Errorf("subuid: %w", err)
	}
	if err := ensureSubID(m.cfg.SubGIDFile, e.Name, start, count); err != nil {
		return nil, fmt.Errorf("subgid: %w", err)
	}
	// Linger keeps the user manager (and Quadlet containers) running without a logged-in user.
	if _, err := m.cmd(ctx, "loginctl", "enable-linger", e.Name); err != nil {
		return nil, fmt.Errorf("enable-linger: %w", err)
	}
	if err := m.applyLimits(ctx, e.UID, lim); err != nil {
		return nil, err
	}
	acc := &Account{
		Name: e.Name, UID: e.UID, GID: e.GID, Source: source, Home: e.Home,
		SubIDStart: start, SubIDCount: count, Limits: lim, CreatedAt: created,
	}
	if err := m.store.save(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

// applyLimits sets limits using `systemctl set-property` (persistent and immediate).
// Revert first so PUT replaces the complete set of limits.
func (m *Manager) applyLimits(ctx context.Context, uid int, lim Limits) error {
	unit := sliceUnit(uid)
	if _, err := m.cmd(ctx, "systemctl", "revert", unit); err != nil {
		log.Printf("warning: systemctl revert %s: %v", unit, err)
	}
	props := lim.properties()
	if len(props) == 0 {
		return nil
	}
	args := append([]string{"set-property", unit}, props...)
	if _, err := m.cmd(ctx, "systemctl", args...); err != nil {
		return fmt.Errorf("set-property: %w", err)
	}
	return nil
}

// Create creates and configures a local system account. Changes are rolled back on failure.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (*Account, error) {
	if err := validateName(req.Name); err != nil {
		return nil, err
	}
	if err := req.Limits.Validate(); err != nil {
		return nil, err
	}
	if req.Password != "" {
		if err := validatePassword(req.Password); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.store.get(req.Name); err == nil {
		return nil, conflictf("account %q is already managed", req.Name)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if _, err := m.lookup(ctx, req.Name); err == nil {
		return nil, conflictf("user %q already exists (use adopt for LDAP accounts)", req.Name)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	_, err := m.cmd(ctx, "useradd",
		"--create-home", "--home-dir", filepath.Join(m.cfg.HomeBase, req.Name),
		"--user-group", "--shell", m.cfg.DefaultShell,
		"--comment", "podhost account", "--no-log-init",
		"-K", "UID_MIN="+strconv.FormatUint(uint64(m.cfg.UIDMin), 10),
		"-K", "UID_MAX="+strconv.FormatUint(uint64(m.cfg.UIDMax), 10),
		req.Name)
	if err != nil {
		return nil, fmt.Errorf("useradd: %w", err)
	}

	acc, err := m.finishCreate(ctx, req)
	if err != nil {
		m.rollback(ctx, req.Name)
		return nil, err
	}
	return acc, nil
}

func (m *Manager) finishCreate(ctx context.Context, req CreateRequest) (*Account, error) {
	e, err := m.lookup(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	if err := m.checkRange(e.UID); err != nil {
		return nil, err
	}
	if req.Password != "" {
		if err := m.chpasswd(ctx, req.Name, req.Password); err != nil {
			return nil, err
		}
	}
	return m.provision(ctx, e, SourceLocal, req.Limits, true, m.now().UTC())
}

// rollback cleans up after a failed Create. It looks up the UID through NSS because
// the account record may not exist.
func (m *Manager) rollback(ctx context.Context, name string) {
	ctx = context.WithoutCancel(ctx)
	uid := -1
	if e, err := m.lookup(ctx, name); err == nil && m.checkRange(e.UID) == nil {
		uid = e.UID
	}
	if err := m.teardown(ctx, name, uid, SourceLocal, true); err != nil {
		log.Printf("account rollback for %q was incomplete: %v", name, err)
	}
}

// Adopt brings an existing NSS account (LDAP/sssd or local) under agent management.
// It is idempotent; calling it again updates the limits.
func (m *Manager) Adopt(ctx context.Context, name string, lim Limits) (*Account, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if err := lim.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	source, created := SourceExternal, m.now().UTC()
	if rec, err := m.store.get(name); err == nil {
		source, created = rec.Source, rec.CreatedAt
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	e, err := m.lookup(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: user %q does not exist in NSS", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	if err := m.checkRange(e.UID); err != nil {
		return nil, err
	}
	return m.provision(ctx, e, source, lim, false, created)
}

func (m *Manager) SetLimits(ctx context.Context, name string, lim Limits) (*Account, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if err := lim.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.store.get(name)
	if err != nil {
		return nil, err
	}
	if err := m.applyLimits(ctx, acc.UID, lim); err != nil {
		return nil, err
	}
	acc.Limits = lim
	if err := m.store.save(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

func (m *Manager) Get(name string) (*Account, error) { return m.store.get(name) }

func (m *Manager) List() ([]*Account, error) { return m.store.list() }

// Delete disables an account. For local accounts, it deletes the user (and the
// home directory only when purge=true); external accounts are only detached.
func (m *Manager) Delete(ctx context.Context, name string, purge bool) (retErr error) {
	if err := validateName(name); err != nil {
		return err
	}
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.store.get(name)
	if err != nil {
		return err
	}
	if purge && acc.Source != SourceLocal {
		return invalidf("purge is allowed only for local accounts created by the agent")
	}
	containers, err := m.containers.load(name)
	if err != nil {
		return err
	}
	for _, c := range containers {
		if c.Public == nil {
			continue
		}
		if err := m.syncProxyRoutesFor(ctx, name, nil); err != nil {
			return err
		}
		defer func() {
			if retErr != nil {
				if restoreErr := m.syncProxyRoutes(ctx); restoreErr != nil {
					retErr = fmt.Errorf("%w (restoring reverse proxy routes: %v)", retErr, restoreErr)
				}
			}
		}()
		break
	}
	if err := m.teardown(ctx, name, acc.UID, acc.Source, purge); err != nil {
		return err
	}
	// teardown terminated the user's sessions (and containers); the registries are no longer useful.
	unlock := m.lockAccount(name)
	defer unlock()
	if err := m.containers.save(name, nil); err != nil {
		log.Printf("delete %s: removing container registry: %v", name, err)
	}
	if err := m.projects.save(name, nil); err != nil {
		log.Printf("delete %s: removing project registry: %v", name, err)
	}
	return nil
}

// teardown first performs best-effort operations (linger, sessions, limits), then required
// operations (subids, userdel, registry record). Required errors are returned; others are logged.
func (m *Manager) teardown(ctx context.Context, name string, uid int, source string, purge bool) error {
	if _, err := m.cmd(ctx, "loginctl", "disable-linger", name); err != nil {
		log.Printf("teardown %s: disable-linger: %v", name, err)
	}
	if _, err := m.cmd(ctx, "loginctl", "terminate-user", name); err != nil {
		log.Printf("teardown %s: terminate-user: %v", name, err)
	}
	if uid >= 0 {
		if _, err := m.cmd(ctx, "systemctl", "revert", sliceUnit(uid)); err != nil {
			log.Printf("teardown %s: revert: %v", name, err)
		}
	}
	var errs []error
	errs = append(errs, removeSubID(m.cfg.SubUIDFile, name), removeSubID(m.cfg.SubGIDFile, name))
	if source == SourceLocal {
		args := []string{name}
		if purge {
			args = []string{"--remove", name}
		}
		if _, err := m.cmd(ctx, "userdel", args...); err != nil {
			var ce *CmdError
			// Exit code 6 means the user does not exist (for example, cleanup was repeated).
			if !(errors.As(err, &ce) && ce.ExitCode == 6) {
				errs = append(errs, fmt.Errorf("userdel: %w", err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return m.store.delete(name)
}

// LookupUID returns a user's NSS UID (to determine who may connect to the agent).
func LookupUID(ctx context.Context, r Runner, name string) (uint32, error) {
	out, err := r.Run(ctx, "getent", "passwd", name)
	if err != nil {
		return 0, err
	}
	e, err := parsePasswd(out)
	if err != nil {
		return 0, err
	}
	return uint32(e.UID), nil
}
