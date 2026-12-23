package agent

import (
	"fmt"
	"path/filepath"
	"strconv"
	"time"
)

// maxSubID to największy dozwolony koniec zakresu (UID 4294967295 jest nieprawidłowy).
const maxSubID = uint64(1<<32 - 1)

// Config opisuje politykę agenta. Wartości domyślne pasują do typowej instalacji.
type Config struct {
	// Zakres UID, którymi agent może zarządzać. Konta spoza zakresu są ignorowane
	// (nie da się ich utworzyć, przejąć ani usunąć).
	UIDMin, UIDMax uint32

	// Deterministyczne zakresy subuid/subgid: start = SubIDBase + (uid-UIDMin)*SubIDCount.
	// SubIDBase musi leżeć powyżej UIDMax, żeby zakresy nie nachodziły na prawdziwe UID-y.
	SubIDBase, SubIDCount uint32

	MaxContainers int           // limit kontenerów na konto
	MaxShells     int           // limit jednocześnie otwartych terminali na konto
	ShellIdle     time.Duration // zamknij terminal po tylu bezczynności
	ShellMax      time.Duration // bezwzględny czas życia terminala

	AdminGroup   string // członkowie tej grupy logują się do panelu jako administratorzy
	HomeBase     string // gdzie tworzyć katalogi domowe kont lokalnych
	DefaultShell string // powłoka nowych kont lokalnych
	StateDir     string // rejestr kont zarządzanych przez agenta (tylko root)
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

// ConfigFromEnv nakłada zmienne PODHOST_* na wartości domyślne.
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
		return fmt.Errorf("UID_MIN (%d) musi być >= 1000", c.UIDMin)
	case c.UIDMax < c.UIDMin:
		return fmt.Errorf("UID_MAX (%d) < UID_MIN (%d)", c.UIDMax, c.UIDMin)
	case c.SubIDCount < 65536:
		return fmt.Errorf("SUBID_COUNT (%d) musi być >= 65536", c.SubIDCount)
	case c.SubIDBase <= c.UIDMax:
		return fmt.Errorf("SUBID_BASE (%d) musi być > UID_MAX (%d)", c.SubIDBase, c.UIDMax)
	case c.MaxContainers < 1 || c.MaxContainers > 1000:
		return fmt.Errorf("MAX_CONTAINERS (%d) poza zakresem 1-1000", c.MaxContainers)
	case c.MaxShells < 1 || c.MaxShells > 100:
		return fmt.Errorf("MAX_SHELLS (%d) poza zakresem 1-100", c.MaxShells)
	case c.ShellIdle <= 0 || c.ShellMax <= 0:
		return fmt.Errorf("SHELL_IDLE i SHELL_MAX muszą być dodatnie")
	case !loginNameRe.MatchString(c.AdminGroup):
		return fmt.Errorf("ADMIN_GROUP %q: niepoprawna nazwa grupy", c.AdminGroup)
	case !filepath.IsAbs(c.HomeBase), !filepath.IsAbs(c.DefaultShell), !filepath.IsAbs(c.StateDir):
		return fmt.Errorf("HOME_BASE, DEFAULT_SHELL i AGENT_STATE muszą być ścieżkami bezwzględnymi")
	}
	n := uint64(c.UIDMax-c.UIDMin) + 1
	if end := uint64(c.SubIDBase) + n*uint64(c.SubIDCount); end > maxSubID {
		return fmt.Errorf("zakres subuid wychodzi poza 2^32 (koniec=%d); zmniejsz zakres UID albo SUBID_BASE", end)
	}
	return nil
}
