package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	SourceLocal    = "local"    // account created by the agent (useradd)
	SourceExternal = "external" // Existing NSS account (for example, LDAP/sssd) adopted by the agent.
)

// Account is a record for an account managed by the agent.
type Account struct {
	Name       string    `json:"name"`
	UID        int       `json:"uid"`
	GID        int       `json:"gid"`
	Source     string    `json:"source"`
	Home       string    `json:"home"`
	SubIDStart uint64    `json:"subid_start"`
	SubIDCount uint64    `json:"subid_count"`
	Limits     Limits    `json:"limits"`
	Domains    []DomainAssignment `json:"domains,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// store holds the account registry in StateDir (root-only). The agent manages
// only accounts with a record here, protecting system accounts from modification.
type store struct{ dir string }

func (s store) path(name string) (string, error) {
	if err := validateName(name); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "accounts", name+".json"), nil
}

func (s store) get(name string) (*Account, error) {
	p, err := s.path(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var a Account
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (s store) save(a *Account) error {
	p, err := s.path(a.Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, append(data, '\n'), 0o600)
}

func (s store) delete(name string) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s store) list() ([]*Account, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "accounts"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Account
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		a, err := s.get(n)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
