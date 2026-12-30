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

// A project is a submitted docker-compose.yaml file translated into Quadlet containers
// on a shared network (services can reach each other by name). A copy of the file is stored
// in the customer's account:
// ~/podhost/<project>/docker-compose.yaml (0600); ~/podhost/<project>/ is the only
// location from which bind mounts are allowed (./directory:/target).

type Project struct {
	Name      string    `json:"name"`
	Compose   string    `json:"compose"`
	Services  []string  `json:"services"` // Container names.
	Volumes   []string  `json:"volumes"`  // Full Podman volume names.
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
	Restart bool   `json:"restart"` // Restart services after saving to apply changes.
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

// applyDefinitions writes files for all project containers without reloading the user manager.
func (m *Manager) applyDefinitions(ctx context.Context, acc *Account, project string, cs []Container) error {
	var dirs []string
	for _, c := range cs {
		dirs = append(dirs, bindDirs(c)...)
	}
	if len(dirs) > 0 {
		if err := m.mkdirs(ctx, acc, dirs...); err != nil {
			return fmt.Errorf("creating project directories: %w", err)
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
	if err := m.validateSharedVolumeMounts(ctx, acc, res.Containers); err != nil {
		return nil, err
	}
	if findProject(ps, req.Name) >= 0 {
		return nil, conflictf("project %q already exists", req.Name)
	}
	if len(all)+len(res.Containers) > m.cfg.MaxContainers {
		return nil, conflictf("container limit exceeded (%d): currently %d, project adds %d", m.cfg.MaxContainers, len(all), len(res.Containers))
	}
	for _, c := range res.Containers {
		if findContainer(all, c.Name) >= 0 {
			return nil, conflictf("container %q already exists", c.Name)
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
		return nil, fmt.Errorf("creating project directory: %w", err)
	}
	if err := m.writeRel(ctx, acc, composeRel(req.Name), req.Compose); err != nil {
		return nil, fmt.Errorf("writing Compose file: %w", err)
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
			log.Printf("project %s/%s created, but startup failed: %v", account, req.Name, err)
		}
	}
	return &ProjectInfo{Project: p, Containers: m.infos(ctx, acc, res.Containers)}, nil
}

func (m *Manager) UpdateProject(ctx context.Context, account, name string, req UpdateProjectRequest) (result *ProjectInfo, retErr error) {
	res, err := ParseCompose(name, []byte(req.Compose))
	if err != nil {
		return nil, err
	}
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return nil, err
	}
	if err := m.validateSharedVolumeMounts(ctx, acc, res.Containers); err != nil {
		return nil, err
	}
	pi := findProject(ps, name)
	if pi < 0 {
		return nil, fmt.Errorf("%w: project %q", ErrNotFound, name)
	}
	old := projectContainers(all, name)
	var others []Container
	for _, c := range all {
		if c.Project != name {
			others = append(others, c)
		}
	}
	if len(others)+len(res.Containers) > m.cfg.MaxContainers {
		return nil, conflictf("container limit exceeded (%d)", m.cfg.MaxContainers)
	}
	oldByName := map[string]Container{}
	for _, c := range old {
		oldByName[c.Name] = c
	}
	for i := range res.Containers {
		c := &res.Containers[i]
		if findContainer(others, c.Name) >= 0 {
			return nil, conflictf("container %q already exists outside this project", c.Name)
		}
		if o, ok := oldByName[c.Name]; ok {
			c.CreatedAt = o.CreatedAt
			c.Public = o.Public
		} else {
			c.CreatedAt = m.now().UTC()
		}
	}
	routesChanged := false
	for _, c := range old {
		if c.Public != nil && findContainer(res.Containers, c.Name) < 0 {
			routesChanged = true
			break
		}
	}
	if routesChanged {
		proposed := append(append([]Container(nil), others...), res.Containers...)
		if err := m.syncProxyRoutesFor(ctx, account, proposed); err != nil {
			return nil, err
		}
		defer func() {
			if retErr != nil {
				if restoreErr := m.syncProxyRoutes(ctx); restoreErr != nil {
					retErr = fmt.Errorf("%w (restoring reverse proxy routes: %v)", retErr, restoreErr)
				}
			}
		}()
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return nil, err
	}

	// An error after writing the new files restores the previous working project definition.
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
		return nil, fmt.Errorf("writing Compose file: %w", err)
	}

	// Stop services removed from the Compose file and delete their definitions.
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
			log.Printf("update %s/%s: stopping removed services: %v", account, name, err)
		}
		for _, c := range removed {
			if err := m.removeRel(ctx, acc, unitFileRel(c.Name), envFileRel(c.Name)); err != nil {
				log.Printf("update %s/%s: removing %s: %v", account, name, c.Name, err)
			}
		}
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload")
	}

	p := ps[pi]
	// Volumes removed from the Compose file remain in Podman's storage (their data is kept),
	// so the project tracks all volumes to allow deleting them when purging project data.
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
		_ = m.containers.save(account, all)
		restore()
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
	infos := m.infos(ctx, acc, all) // Query the state of all containers at once.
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
		return nil, fmt.Errorf("%w: project %q", ErrNotFound, name)
	}
	return &ProjectInfo{Project: ps[i], Containers: m.infos(ctx, acc, projectContainers(all, name))}, nil
}

// ProjectAction starts, stops, or restarts all project services.
func (m *Manager) ProjectAction(ctx context.Context, account, name, action string) error {
	if action != "start" && action != "stop" && action != "restart" {
		return invalidf("unknown action %q", action)
	}
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return err
	}
	if findProject(ps, name) < 0 {
		return fmt.Errorf("%w: project %q", ErrNotFound, name)
	}
	cs := projectContainers(all, name)
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return err
	}
	args := []string{"--user", action}
	if action != "stop" {
		// Start and restart regenerate files from the registry (one reload for the whole project).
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

// DeleteProject removes services, definitions, and the project network. Named volumes and
// ~/podhost/<project> (bind mount data) are kept unless purgeData is true.
func (m *Manager) DeleteProject(ctx context.Context, account, name string, purgeData bool) (retErr error) {
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	defer m.lockAccount(account)()
	acc, all, ps, err := m.loadProjectState(account)
	if err != nil {
		return err
	}
	pi := findProject(ps, name)
	if pi < 0 {
		return fmt.Errorf("%w: project %q", ErrNotFound, name)
	}
	cs := projectContainers(all, name)
	rest := make([]Container, 0, len(all)-len(cs))
	hasPublicAccess := false
	for _, c := range all {
		if c.Project != name {
			rest = append(rest, c)
		} else if c.Public != nil {
			hasPublicAccess = true
		}
	}
	if hasPublicAccess {
		if err := m.syncProxyRoutesFor(ctx, account, rest); err != nil {
			return err
		}
		defer func() {
			if retErr != nil {
				if restoreErr := m.syncProxyRoutes(ctx); restoreErr != nil {
					retErr = fmt.Errorf("%w (restoring reverse proxy routes: %v)", retErr, restoreErr)
				}
			}
		}()
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		log.Printf("delete project %s/%s: %v", account, name, err)
	}
	if len(cs) > 0 {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", append([]string{"--user", "stop"}, services(cs)...)...); err != nil {
			log.Printf("delete project %s/%s: stop: %v", account, name, err)
		}
	}
	var rels []string
	for _, c := range cs {
		rels = append(rels, unitFileRel(c.Name), envFileRel(c.Name))
	}
	rels = append(rels, quadletDir+"/"+networkFile(name))
	if err := m.removeRel(ctx, acc, rels...); err != nil {
		return fmt.Errorf("removing project definitions: %w", err)
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	for _, c := range cs {
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "reset-failed", unitService(c.Name))
	}
	_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "reset-failed", networkService(name))
	if _, err := m.userCmd(ctx, acc, "", "podman", "network", "rm", "--force", networkName(name)); err != nil {
		log.Printf("delete project %s/%s: removing network: %v", account, name, err)
	}
	if purgeData {
		if vols := ps[pi].Volumes; len(vols) > 0 {
			args := append([]string{"volume", "rm", "--force"}, vols...)
			if _, err := m.userCmd(ctx, acc, "", "podman", args...); err != nil {
				log.Printf("delete project %s/%s: removing volumes: %v", account, name, err)
			}
		}
		if _, err := m.userCmd(ctx, acc, "", "sh", "-c", rmTreeScript, "sh", projectDirRel(name)); err != nil {
			log.Printf("delete project %s/%s: removing directory: %v", account, name, err)
		}
	}
	if err := m.containers.save(account, rest); err != nil {
		return err
	}
	if err := m.projects.save(account, append(ps[:pi], ps[pi+1:]...)); err != nil {
		_ = m.containers.save(account, all)
		return err
	}
	return nil
}

// trimCompose removes trailing whitespace before display.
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
