package agent

import (
	"fmt"
	"path/filepath"
	"strconv"
	"time"
)

// maxSubID is the largest allowed end of a range (UID 4294967295 is invalid).
const maxSubID = uint64(1<<32 - 1)

// Config describes agent policy. Defaults are suitable for a typical installation.
type Config struct {
	// UID range managed by the agent. Accounts outside this range are ignored
	// and cannot be created, adopted, or deleted.
	UIDMin, UIDMax uint32

	// Deterministyczne zakresy subuid/subgid: start = SubIDBase + (uid-UIDMin)*SubIDCount.
	// SubIDBase must be greater than UIDMax so ranges do not overlap real UIDs.
	SubIDBase, SubIDCount uint32

	MaxContainers int           // Maximum containers per account.
	MaxShells     int           // Maximum concurrently open terminals per account.
	ShellIdle     time.Duration // Close a terminal after this much inactivity.
	ShellMax      time.Duration // Maximum terminal session duration.

	AdminGroup   string // Members of this group sign in as administrators.
	HomeBase     string // Base directory for local account home directories.
	DefaultShell string // Default shell for new local accounts.
	StateDir     string // Registry of agent-managed accounts (root only).
	SubUIDFile   string
	SubGIDFile   string
}

func DefaultConfig() Config {
	return Config{
		UIDMin:        10000,
		UIDMax:        59999,
		SubIDBase:     1000000,
		SubIDCount:    65536,
		MaxContainers: 10,
		MaxShells:     5,
		ShellIdle:     30 * time.Minute,
		ShellMax:      4 * time.Hour,
		AdminGroup:    "podhost-admin",
		HomeBase:      "/home",
		DefaultShell:  "/usr/sbin/nologin",
		StateDir:      "/var/lib/podhost-agent",
		SubUIDFile:    "/etc/subuid",
		SubGIDFile:    "/etc/subgid",
	}
}

// ConfigFromEnv applies PODHOST_* environment variables to the default configuration.
func ConfigFromEnv(get func(string) string) (Config, error) {
	c := DefaultConfig()
	for _, f := range []struct {
		key string
		dst *uint32
	}{
		{"PODHOST_UID_MIN", &c.UIDMin},
		{"PODHOST_UID_MAX", &c.UIDMax},
		{"PODHOST_SUBID_BASE", &c.SubIDBase},
		{"PODHOST_SUBID_COUNT", &c.SubIDCount},
	} {
		if v := get(f.key); v != "" {
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil {
				return c, fmt.Errorf("%s: %w", f.key, err)
			}
			*f.dst = uint32(n)
		}
	}
	for _, f := range []struct {
		key string
		dst *int
	}{
		{"PODHOST_MAX_CONTAINERS", &c.MaxContainers},
		{"PODHOST_MAX_SHELLS", &c.MaxShells},
	} {
		if v := get(f.key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return c, fmt.Errorf("%s: %w", f.key, err)
			}
			*f.dst = n
		}
	}
	for _, f := range []struct {
		key string
		dst *time.Duration
	}{
		{"PODHOST_SHELL_IDLE", &c.ShellIdle},
		{"PODHOST_SHELL_MAX", &c.ShellMax},
	} {
		if v := get(f.key); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				return c, fmt.Errorf("%s: %w", f.key, err)
			}
			*f.dst = d
		}
	}
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"PODHOST_ADMIN_GROUP", &c.AdminGroup},
		{"PODHOST_HOME_BASE", &c.HomeBase},
		{"PODHOST_DEFAULT_SHELL", &c.DefaultShell},
		{"PODHOST_AGENT_STATE", &c.StateDir},
	} {
		if v := get(f.key); v != "" {
			*f.dst = v
		}
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	switch {
	case c.UIDMin < 1000:
		return fmt.Errorf("UID_MIN (%d) must be >= 1000", c.UIDMin)
	case c.UIDMax < c.UIDMin:
		return fmt.Errorf("UID_MAX (%d) is less than UID_MIN (%d)", c.UIDMax, c.UIDMin)
	case c.SubIDCount < 65536:
		return fmt.Errorf("SUBID_COUNT (%d) must be >= 65536", c.SubIDCount)
	case c.SubIDBase <= c.UIDMax:
		return fmt.Errorf("SUBID_BASE (%d) must be > UID_MAX (%d)", c.SubIDBase, c.UIDMax)
	case c.MaxContainers < 1 || c.MaxContainers > 1000:
		return fmt.Errorf("MAX_CONTAINERS (%d) is outside the range 1–1000", c.MaxContainers)
	case c.MaxShells < 1 || c.MaxShells > 100:
		return fmt.Errorf("MAX_SHELLS (%d) is outside the range 1–100", c.MaxShells)
	case c.ShellIdle <= 0 || c.ShellMax <= 0:
		return fmt.Errorf("SHELL_IDLE and SHELL_MAX must be positive")
	case !loginNameRe.MatchString(c.AdminGroup):
		return fmt.Errorf("ADMIN_GROUP %q: invalid group name", c.AdminGroup)
	case !filepath.IsAbs(c.HomeBase), !filepath.IsAbs(c.DefaultShell), !filepath.IsAbs(c.StateDir):
		return fmt.Errorf("HOME_BASE, DEFAULT_SHELL, and AGENT_STATE must be absolute paths")
	}
	n := uint64(c.UIDMax-c.UIDMin) + 1
	if end := uint64(c.SubIDBase) + n*uint64(c.SubIDCount); end > maxSubID {
		return fmt.Errorf("subuid range exceeds 2^32 (end=%d); reduce the UID range or SUBID_BASE", end)
	}
	return nil
}
