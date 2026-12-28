package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Projekt = wklejony plik docker-compose.yaml, przetłumaczony na kontenery Quadlet
// w jednej wspólnej sieci (usługi widzą się po nazwach). Kopia pliku leży na koncie klienta:
// ~/podhost/<projekt>/docker-compose.yaml (0600), a katalog ~/podhost/<projekt>/ jest jedynym
// miejscem, z którego wolno robić bind mounty (./katalog:/cel).

type Project struct {
	Name      string    `json:"name"`
	Compose   string    `json:"compose"`
	Services  []string  `json:"services"` // nazwy kontenerów
	Volumes   []string  `json:"volumes"`  // pełne nazwy wolumenów podmana
	Warnings  []string  `json:"warnings,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ProjectInfo struct {
	Project
	Containers []ContainerInfo `json:"containers"`
}

type CreateProjectRequest struct {
	Name    string `json:"name"`
	Compose string `json:"compose"`
	Start   bool   `json:"start"`
}

type UpdateProjectRequest struct {
	Compose string `json:"compose"`
	Restart bool   `json:"restart"` // zrestartuj usługi po zapisaniu, żeby zastosować zmiany
}

type projectStore struct{ dir string }

func (s projectStore) path(account string) (string, error) {
	if err := validateName(account); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "projects", account+".json"), nil
}

func (s projectStore) load(account string) ([]Project, error) {
	p, err := s.path(account)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Project
	return list, json.Unmarshal(data, &list)
}

func (s projectStore) save(account string, list []Project) error {
	p, err := s.path(account)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, append(data, '\n'), 0o600)
}

func findProject(list []Project, name string) int {
	for i := range list {
		if list[i].Name == name {
			return i
		}
	}
	return -1
}

func projectContainers(list []Container, project string) []Container {
	var out []Container
	for _, c := range list {
		if c.Project == project {
			out = append(out, c)
		}
	}
	return out
}

func services(cs []Container) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = unitService(c.Name)
	}
	return out
}

func composeRel(project string) string { return projectDirRel(project) + "/docker-compose.yaml" }

// applyDefinitions zapisuje pliki wszystkich kontenerów projektu (bez przeładowania).
func (m *Manager) applyDefinitions(ctx context.Context, acc *Account, project string, cs []Container) error {
	var dirs []string
	for _, c := range cs {
		dirs = append(dirs, bindDirs(c)...)
	}
	if len(dirs) > 0 {
		if err := m.mkdirs(ctx, acc, dirs...); err != nil {
			return fmt.Errorf("tworzenie katalogów projektu: %w", err)
		}
	}
	if err := m.checkBinds(ctx, acc, project, cs...); err != nil {
		return err
	}
	for _, c := range cs {
		if err := m.writeContainerFiles(ctx, acc, c); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) loadProjectState(account string) (*Account, []Container, []Project, error) {
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, nil, nil, err
	}
	cs, err := m.containers.load(account)
	if err != nil {
		return nil, nil, nil, err
	}
	ps, err := m.projects.load(account)
	if err != nil {
		return nil, nil, nil, err
	}
	return acc, cs, ps, nil
}

func (m *Manager) CreateProject(ctx context.Context, account string, req CreateProjectRequest) (*ProjectInfo, error) {
	res, err := ParseCompose(req.Name, []byte(req.Compose))
	if err != nil {
		return nil, err
	}
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return nil, err
	}
	if findProject(ps, req.Name) >= 0 {
		return nil, conflictf("projekt %q już istnieje", req.Name)
	}
	if len(all)+len(res.Containers) > m.cfg.MaxContainers {
		return nil, conflictf("przekroczono limit kontenerów (%d): masz %d, projekt dodaje %d", m.cfg.MaxContainers, len(all), len(res.Containers))
	}
	for _, c := range res.Containers {
		if findContainer(all, c.Name) >= 0 {
			return nil, conflictf("kontener %q już istnieje", c.Name)
		}
	}
	now := m.now().UTC()
	for i := range res.Containers {
		res.Containers[i].CreatedAt = now
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return nil, err
	}

	rollback := func() {
		for _, c := range res.Containers {
			_ = m.removeRel(ctx, acc, unitFileRel(c.Name), envFileRel(c.Name))
		}
		_ = m.removeRel(ctx, acc, quadletDir+"/"+networkFile(req.Name))
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload")
	}
	if err := m.mkdirs(ctx, acc, projectDirRel(req.Name)); err != nil {
		return nil, fmt.Errorf("tworzenie katalogu projektu: %w", err)
	}
	if err := m.writeRel(ctx, acc, composeRel(req.Name), req.Compose); err != nil {
		return nil, fmt.Errorf("zapis pliku compose: %w", err)
	}
	if err := m.applyDefinitions(ctx, acc, req.Name, res.Containers); err != nil {
		rollback()
		return nil, err
	}
	if err := m.reloadVerify(ctx, acc, append(services(res.Containers), networkService(req.Name))...); err != nil {
		rollback()
		return nil, err
	}
	p := Project{
		Name: req.Name, Compose: req.Compose, Volumes: res.Volumes, Warnings: res.Warnings,
		CreatedAt: now, UpdatedAt: now,
	}
	for _, c := range res.Containers {
		p.Services = append(p.Services, c.Name)
	}
	if err := m.containers.save(account, append(all, res.Containers...)); err != nil {
		rollback()
		return nil, err
	}
	if err := m.projects.save(account, append(ps, p)); err != nil {
		_ = m.containers.save(account, all)
		rollback()
		return nil, err
	}
	if req.Start {
		args := append([]string{"--user", "start", "--no-block"}, services(res.Containers)...)
		if _, err := m.userCmd(ctx, acc, "", "systemctl", args...); err != nil {
			log.Printf("projekt %s/%s utworzony, ale start nie powiódł się: %v", account, req.Name, err)
		}
	}
	return &ProjectInfo{Project: p, Containers: m.infos(ctx, acc, res.Containers)}, nil
}

func (m *Manager) UpdateProject(ctx context.Context, account, name string, req UpdateProjectRequest) (*ProjectInfo, error) {
	res, err := ParseCompose(name, []byte(req.Compose))
	if err != nil {
		return nil, err
	}
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return nil, err
	}
	pi := findProject(ps, name)
	if pi < 0 {
		return nil, fmt.Errorf("%w: projekt %q", ErrNotFound, name)
	}
	old := projectContainers(all, name)
	var others []Container
	for _, c := range all {
		if c.Project != name {
			others = append(others, c)
		}
	}
	if len(others)+len(res.Containers) > m.cfg.MaxContainers {
		return nil, conflictf("przekroczono limit kontenerów (%d)", m.cfg.MaxContainers)
	}
	oldByName := map[string]Container{}
	for _, c := range old {
		oldByName[c.Name] = c
	}
	for i := range res.Containers {
		c := &res.Containers[i]
		if findContainer(others, c.Name) >= 0 {
			return nil, conflictf("kontener %q już istnieje poza tym projektem", c.Name)
		}
		if o, ok := oldByName[c.Name]; ok {
			c.CreatedAt = o.CreatedAt
		} else {
			c.CreatedAt = m.now().UTC()
		}
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return nil, err
	}

	// Błąd po zapisie nowych plików przywraca poprzednią, działającą definicję projektu.
	restore := func() {
		newNames := map[string]bool{}
		for _, c := range res.Containers {
			newNames[c.Name] = true
			if _, existed := oldByName[c.Name]; !existed {
				_ = m.removeRel(ctx, acc, unitFileRel(c.Name), envFileRel(c.Name))
			}
		}
		_ = m.applyDefinitions(ctx, acc, name, old)
		_ = m.writeRel(ctx, acc, composeRel(name), ps[pi].Compose)
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload")
	}
	if err := m.applyDefinitions(ctx, acc, name, res.Containers); err != nil {
		restore()
		return nil, err
	}
	if err := m.reloadVerify(ctx, acc, append(services(res.Containers), networkService(name))...); err != nil {
		restore()
		return nil, err
	}
	if err := m.writeRel(ctx, acc, composeRel(name), req.Compose); err != nil {
		restore()
		return nil, fmt.Errorf("zapis pliku compose: %w", err)
	}

	// usługi usunięte z pliku compose: zatrzymaj i usuń definicje
	newNames := map[string]bool{}
	for _, c := range res.Containers {
		newNames[c.Name] = true
	}
	var removed []Container
	for _, c := range old {
		if !newNames[c.Name] {
			removed = append(removed, c)
		}
	}
	if len(removed) > 0 {
		args := append([]string{"--user", "stop"}, services(removed)...)
		if _, err := m.userCmd(ctx, acc, "", "systemctl", args...); err != nil {
			log.Printf("update %s/%s: stop usuniętych usług: %v", account, name, err)
		}
		for _, c := range removed {
			if err := m.removeRel(ctx, acc, unitFileRel(c.Name), envFileRel(c.Name)); err != nil {
				log.Printf("update %s/%s: usuwanie %s: %v", account, name, c.Name, err)
			}
		}
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload")
	}

	p := ps[pi]
	// Wolumeny usunięte z pliku compose nadal istnieją w magazynie podmana (dane zostają),
	// więc projekt pamięta wszystkie, żeby usunięcie z danymi mogło je skasować.
	p.Compose, p.Volumes, p.Warnings, p.UpdatedAt = req.Compose, mergeUnique(p.Volumes, res.Volumes), res.Warnings, m.now().UTC()
	p.Services = nil
	for _, c := range res.Containers {
		p.Services = append(p.Services, c.Name)
	}
	ps[pi] = p
	if err := m.containers.save(account, append(others, res.Containers...)); err != nil {
		return nil, err
	}
	if err := m.projects.save(account, ps); err != nil {
		return nil, err
	}
	if req.Restart {
		args := append([]string{"--user", "restart", "--no-block"}, services(res.Containers)...)
		if _, err := m.userCmd(ctx, acc, "", "systemctl", args...); err != nil {
			log.Printf("update %s/%s: restart: %v", account, name, err)
		}
	}
	return &ProjectInfo{Project: p, Containers: m.infos(ctx, acc, res.Containers)}, nil
}

func (m *Manager) ListProjects(ctx context.Context, account string) ([]ProjectInfo, error) {
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return nil, err
	}
	infos := m.infos(ctx, acc, all) // jedno zapytanie o stany dla wszystkich kontenerów
	out := make([]ProjectInfo, 0, len(ps))
	for _, p := range ps {
		pi := ProjectInfo{Project: p}
		for _, ci := range infos {
			if ci.Project == p.Name {
				pi.Containers = append(pi.Containers, ci)
			}
		}
		out = append(out, pi)
	}
	return out, nil
}

func (m *Manager) GetProject(ctx context.Context, account, name string) (*ProjectInfo, error) {
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return nil, err
	}
	i := findProject(ps, name)
	if i < 0 {
		return nil, fmt.Errorf("%w: projekt %q", ErrNotFound, name)
	}
	return &ProjectInfo{Project: ps[i], Containers: m.infos(ctx, acc, projectContainers(all, name))}, nil
}

// ProjectAction: start, stop lub restart wszystkich usług projektu.
func (m *Manager) ProjectAction(ctx context.Context, account, name, action string) error {
	if action != "start" && action != "stop" && action != "restart" {
		return invalidf("nieznana akcja %q", action)
	}
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return err
	}
	if findProject(ps, name) < 0 {
		return fmt.Errorf("%w: projekt %q", ErrNotFound, name)
	}
	cs := projectContainers(all, name)
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return err
	}
	args := []string{"--user", action}
	if action != "stop" {
		// start i restart odtwarzają pliki z rejestru (jedno przeładowanie dla całego projektu)
		if err := m.applyDefinitions(ctx, acc, name, cs); err != nil {
			return err
		}
		if err := m.reloadVerify(ctx, acc, append(services(cs), networkService(name))...); err != nil {
			return err
		}
		args = append(args, "--no-block")
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", append(args, services(cs)...)...); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

// DeleteProject usuwa usługi, definicje i sieć projektu. Wolumeny nazwane i katalog
// ~/podhost/<projekt> (dane bind mountów) zostają, chyba że purgeData=true.
func (m *Manager) DeleteProject(ctx context.Context, account, name string, purgeData bool) error {
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return err
	}
	pi := findProject(ps, name)
	if pi < 0 {
		return fmt.Errorf("%w: projekt %q", ErrNotFound, name)
	}
	cs := projectContainers(all, name)
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		log.Printf("delete projekt %s/%s: %v", account, name, err)
	}
	if len(cs) > 0 {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", append([]string{"--user", "stop"}, services(cs)...)...); err != nil {
			log.Printf("delete projekt %s/%s: stop: %v", account, name, err)
		}
	}
	var rels []string
	for _, c := range cs {
		rels = append(rels, unitFileRel(c.Name), envFileRel(c.Name))
	}
	rels = append(rels, quadletDir+"/"+networkFile(name))
	if err := m.removeRel(ctx, acc, rels...); err != nil {
		return fmt.Errorf("usuwanie definicji projektu: %w", err)
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	for _, c := range cs {
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "reset-failed", unitService(c.Name))
	}
	_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "reset-failed", networkService(name))
	if _, err := m.userCmd(ctx, acc, "", "podman", "network", "rm", "--force", networkName(name)); err != nil {
		log.Printf("delete projekt %s/%s: usuwanie sieci: %v", account, name, err)
	}
	if purgeData {
		if vols := ps[pi].Volumes; len(vols) > 0 {
			args := append([]string{"volume", "rm", "--force"}, vols...)
			if _, err := m.userCmd(ctx, acc, "", "podman", args...); err != nil {
				log.Printf("delete projekt %s/%s: usuwanie wolumenów: %v", account, name, err)
			}
		}
		if _, err := m.userCmd(ctx, acc, "", "sh", "-c", rmTreeScript, "sh", projectDirRel(name)); err != nil {
			log.Printf("delete projekt %s/%s: usuwanie katalogu: %v", account, name, err)
		}
	}
	var rest []Container
	for _, c := range all {
		if c.Project != name {
			rest = append(rest, c)
		}
	}
	if err := m.containers.save(account, rest); err != nil {
		return err
	}
	return m.projects.save(account, append(ps[:pi], ps[pi+1:]...))
}

// Compose bez końcowych białych znaków (do wyświetlenia).
func (p Project) ComposeText() string { return strings.TrimRight(p.Compose, "\n") + "\n" }

func mergeUnique(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range [][]string{a, b} {
		for _, v := range l {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	sort.Strings(out)
	return out
}
