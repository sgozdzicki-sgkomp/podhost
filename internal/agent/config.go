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

	// Deterministic subuid/subgid ranges: start = SubIDBase + (uid-UIDMin)*SubIDCount.
	// SubIDBase must be greater than UIDMax so ranges do not overlap real UIDs.
	SubIDBase, SubIDCount uint32

	ProxyType          string
	PublicDomain       string
	ProxyPortStart     uint16
	ProxyPortEnd       uint16
	ProxyMaxPerAccount int
	ProxyService       string
	ProxyRoutesFile    string
	ProxyTLSMode       string
	ProxyTLSCert       string
	ProxyTLSKey        string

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
		UIDMin:             10000,
		UIDMax:             59999,
		SubIDBase:          1000000,
		SubIDCount:         65536,
		ProxyType:          "none",
		ProxyPortStart:     20000,
		ProxyPortEnd:       29999,
		ProxyMaxPerAccount: 10,
		ProxyRoutesFile:    "/etc/podhost/proxy/routes.generated",
		ProxyTLSMode:       "auto",
		MaxContainers:      10,
		MaxShells:          5,
		ShellIdle:          30 * time.Minute,
		ShellMax:           4 * time.Hour,
		AdminGroup:         "podhost-admin",
		HomeBase:           "/home",
		DefaultShell:       "/usr/sbin/nologin",
		StateDir:           "/var/lib/podhost-agent",
		SubUIDFile:         "/etc/subuid",
		SubGIDFile:         "/etc/subgid",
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
		dst *uint16
	}{
		{"PODHOST_PROXY_PORT_START", &c.ProxyPortStart},
		{"PODHOST_PROXY_PORT_END", &c.ProxyPortEnd},
	} {
		if v := get(f.key); v != "" {
			n, err := strconv.ParseUint(v, 10, 16)
			if err != nil {
				return c, fmt.Errorf("%s: %w", f.key, err)
			}
			*f.dst = uint16(n)
		}
	}
	if v := get("PODHOST_PROXY_MAX_PER_ACCOUNT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return c, fmt.Errorf("PODHOST_PROXY_MAX_PER_ACCOUNT: %w", err)
		}
		c.ProxyMaxPerAccount = n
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
		{"PODHOST_PROXY_TYPE", &c.ProxyType},
		{"PODHOST_PUBLIC_DOMAIN", &c.PublicDomain},
		{"PODHOST_PROXY_SERVICE", &c.ProxyService},
		{"PODHOST_PROXY_ROUTES_FILE", &c.ProxyRoutesFile},
		{"PODHOST_PROXY_TLS_MODE", &c.ProxyTLSMode},
		{"PODHOST_PROXY_TLS_CERT", &c.ProxyTLSCert},
		{"PODHOST_PROXY_TLS_KEY", &c.ProxyTLSKey},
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
	case c.ProxyType != "none" && c.ProxyType != "caddy" && c.ProxyType != "nginx" && c.ProxyType != "apache":
		return fmt.Errorf("PROXY_TYPE %q must be none, caddy, nginx, or apache", c.ProxyType)
	case c.ProxyPortStart < 1024 || c.ProxyPortEnd < c.ProxyPortStart:
		return fmt.Errorf("proxy port range must be ordered and use unprivileged ports")
	case c.ProxyMaxPerAccount < 1 || c.ProxyMaxPerAccount > 1000:
		return fmt.Errorf("PROXY_MAX_PER_ACCOUNT (%d) is outside the range 1–1000", c.ProxyMaxPerAccount)
	case c.ProxyType != "none" && !validPublicDomain(c.PublicDomain):
		return fmt.Errorf("PUBLIC_DOMAIN must be a valid DNS suffix when a proxy is enabled")
	case c.ProxyType != "none" && len(c.PublicDomain) > 180:
		return fmt.Errorf("PUBLIC_DOMAIN must be 180 characters or shorter")
	case c.ProxyTLSMode != "auto" && c.ProxyTLSMode != "internal" && c.ProxyTLSMode != "manual" && c.ProxyTLSMode != "none":
		return fmt.Errorf("PROXY_TLS_MODE must be auto, internal, manual, or none")
	case c.ProxyType == "caddy" && c.ProxyTLSMode != "auto" && c.ProxyTLSMode != "internal":
		return fmt.Errorf("Caddy PROXY_TLS_MODE must be auto or internal")
	case c.ProxyType == "caddy" && c.ProxyTLSCert != "":
		return fmt.Errorf("Caddy manages certificates; PROXY_TLS_CERT and PROXY_TLS_KEY must be empty")
	case (c.ProxyType == "nginx" || c.ProxyType == "apache") &&
		c.ProxyTLSMode != "manual" && c.ProxyTLSMode != "none":
		return fmt.Errorf("Nginx and Apache PROXY_TLS_MODE must be manual or none")
	case (c.ProxyType == "nginx" || c.ProxyType == "apache") &&
		((c.ProxyTLSMode == "manual") != (c.ProxyTLSCert != "")):
		return fmt.Errorf("manual Nginx/Apache TLS requires both certificate paths; HTTP-only mode requires neither")
	case !validProxyPath(c.ProxyRoutesFile):
		return fmt.Errorf("PROXY_ROUTES_FILE must be a safe absolute path")
	case c.ProxyTLSCert != "" && !validProxyPath(c.ProxyTLSCert):
		return fmt.Errorf("PROXY_TLS_CERT must be a safe absolute path")
	case c.ProxyTLSKey != "" && !validProxyPath(c.ProxyTLSKey):
		return fmt.Errorf("PROXY_TLS_KEY must be a safe absolute path")
	case (c.ProxyTLSCert == "") != (c.ProxyTLSKey == ""):
		return fmt.Errorf("PROXY_TLS_CERT and PROXY_TLS_KEY must be set together")
	case c.ShellIdle <= 0 || c.ShellMax <= 0:
		return fmt.Errorf("SHELL_IDLE and SHELL_MAX must be positive")
	case !loginNameRe.MatchString(c.AdminGroup):
		return fmt.Errorf("ADMIN_GROUP %q: invalid group name", c.AdminGroup)
	case !filepath.IsAbs(c.HomeBase), !filepath.IsAbs(c.DefaultShell), !filepath.IsAbs(c.StateDir):
		return fmt.Errorf("HOME_BASE, DEFAULT_SHELL, and AGENT_STATE must be absolute paths")
	}
	if c.ProxyService != "" {
		valid := (c.ProxyType == "caddy" && c.ProxyService == "caddy") ||
			(c.ProxyType == "nginx" && c.ProxyService == "nginx") ||
			(c.ProxyType == "apache" && (c.ProxyService == "apache2" || c.ProxyService == "httpd"))
		if !valid {
			return fmt.Errorf("PROXY_SERVICE %q does not match PROXY_TYPE %q", c.ProxyService, c.ProxyType)
		}
	}
	n := uint64(c.UIDMax-c.UIDMin) + 1
	if end := uint64(c.SubIDBase) + n*uint64(c.SubIDCount); end > maxSubID {
		return fmt.Errorf("subuid range exceeds 2^32 (end=%d); reduce the UID range or SUBID_BASE", end)
	}
	return nil
}
