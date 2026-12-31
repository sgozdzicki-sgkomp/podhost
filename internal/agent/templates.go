package agent

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed app_templates/*.yaml
var appTemplateFiles embed.FS

type AppTemplate struct {
	Name        string    `json:"name"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Compose     string    `json:"compose"`
	BuiltIn     bool      `json:"built_in"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

type SaveTemplateRequest struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Compose     string `json:"compose"`
}

var appTemplateNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

var builtinAppTemplates = []AppTemplate{
	{Name: "wordpress", Title: "WordPress + MariaDB", Description: "A WordPress site and MariaDB database with persistent storage."},
	{Name: "joomla", Title: "Joomla + MariaDB", Description: "A Joomla site and MariaDB database with persistent storage."},
	{Name: "drupal", Title: "Drupal + MariaDB", Description: "A Drupal site and MariaDB database; finish setup in the browser."},
	{Name: "nextcloud-collabora", Title: "Nextcloud + Collabora", Description: "Nextcloud, MariaDB, Redis, and Collabora Online. Configure the public hostnames after deployment."},
	{Name: "owncloud", Title: "ownCloud + MariaDB", Description: "An ownCloud server and MariaDB database with persistent storage."},
	{Name: "ghost", Title: "Ghost + MySQL", Description: "A Ghost publishing site and MySQL database with persistent storage."},
	{Name: "gitea", Title: "Gitea + PostgreSQL", Description: "A Gitea Git service and PostgreSQL database with persistent storage."},
}

func builtinTemplate(name string) (*AppTemplate, error) {
	for _, item := range builtinAppTemplates {
		if item.Name != name {
			continue
		}
		content, err := appTemplateFiles.ReadFile("app_templates/" + name + ".yaml")
		if err != nil {
			return nil, fmt.Errorf("reading built-in app template %q: %w", name, err)
		}
		item.Compose = string(content)
		item.BuiltIn = true
		return &item, nil
	}
	return nil, ErrNotFound
}

type templateStore struct{ dir string }

func (s templateStore) accountDir(account string) (string, error) {
	if err := validateName(account); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "templates", account), nil
}

func (s templateStore) list(account string) ([]AppTemplate, error) {
	dir, err := s.accountDir(account)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []AppTemplate
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var item AppTemplate
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("reading custom template %q: %w", entry.Name(), err)
		}
		if item.BuiltIn || !appTemplateNameRe.MatchString(item.Name) || item.Name+".json" != entry.Name() {
			return nil, fmt.Errorf("invalid custom template record %q", entry.Name())
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s templateStore) save(account string, item *AppTemplate) error {
	dir, err := s.accountDir(account)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, item.Name+".json"), append(data, '\n'), 0o600)
}

func (s templateStore) delete(account, name string) error {
	dir, err := s.accountDir(account)
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, name+".json"))
	if os.IsNotExist(err) {
		return ErrNotFound
	}
	return err
}

func validateTemplate(req SaveTemplateRequest) (AppTemplate, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Title = strings.TrimSpace(req.Title)
	req.Description = strings.TrimSpace(req.Description)
	if !appTemplateNameRe.MatchString(req.Name) {
		return AppTemplate{}, invalidf("template name must be 2–31 lowercase letters, digits, or hyphens and start with a letter")
	}
	if len(req.Title) < 2 || len(req.Title) > 80 {
		return AppTemplate{}, invalidf("template title must be 2–80 characters long")
	}
	if len(req.Description) > 500 {
		return AppTemplate{}, invalidf("template description must be at most 500 characters")
	}
	if len(req.Compose) == 0 || len(req.Compose) > 64<<10 {
		return AppTemplate{}, invalidf("Compose template must be between 1 byte and 64 KiB")
	}
	if _, err := ParseCompose("template", []byte(req.Compose)); err != nil {
		return AppTemplate{}, err
	}
	return AppTemplate{Name: req.Name, Title: req.Title, Description: req.Description, Compose: req.Compose}, nil
}

func (m *Manager) ListTemplates(_ context.Context, account string) ([]AppTemplate, error) {
	defer m.lockAccount(account)()
	if _, err := m.containerAccount(account); err != nil {
		return nil, err
	}
	out := make([]AppTemplate, 0, len(builtinAppTemplates))
	for _, item := range builtinAppTemplates {
		builtIn, err := builtinTemplate(item.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, *builtIn)
	}
	custom, err := m.templates.list(account)
	if err != nil {
		return nil, err
	}
	return append(out, custom...), nil
}

func (m *Manager) GetTemplate(_ context.Context, account, name string) (*AppTemplate, error) {
	defer m.lockAccount(account)()
	if _, err := m.containerAccount(account); err != nil {
		return nil, err
	}
	if item, err := builtinTemplate(name); err == nil {
		return item, nil
	}
	if !appTemplateNameRe.MatchString(name) {
		return nil, ErrNotFound
	}
	custom, err := m.templates.list(account)
	if err != nil {
		return nil, err
	}
	for i := range custom {
		if custom[i].Name == name {
			return &custom[i], nil
		}
	}
	return nil, ErrNotFound
}

func (m *Manager) SaveTemplate(_ context.Context, account string, req SaveTemplateRequest) (*AppTemplate, error) {
	item, err := validateTemplate(req)
	if err != nil {
		return nil, err
	}
	if _, err := builtinTemplate(item.Name); err == nil {
		return nil, conflictf("template name %q is reserved for a built-in template", item.Name)
	}
	defer m.lockAccount(account)()
	if _, err := m.containerAccount(account); err != nil {
		return nil, err
	}
	custom, err := m.templates.list(account)
	if err != nil {
		return nil, err
	}
	found := false
	for _, existing := range custom {
		if existing.Name == item.Name {
			found = true
			break
		}
	}
	if !found && len(custom) >= 50 {
		return nil, conflictf("an account can have at most 50 custom templates")
	}
	item.UpdatedAt = m.now().UTC()
	if err := m.templates.save(account, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (m *Manager) DeleteTemplate(_ context.Context, account, name string) error {
	if _, err := builtinTemplate(name); err == nil {
		return invalidf("built-in templates cannot be deleted")
	}
	if !appTemplateNameRe.MatchString(name) {
		return invalidf("invalid template name")
	}
	defer m.lockAccount(account)()
	if _, err := m.containerAccount(account); err != nil {
		return err
	}
	return m.templates.delete(account, name)
}
