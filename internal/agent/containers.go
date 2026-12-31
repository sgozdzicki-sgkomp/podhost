package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Customer containers use rootless Podman through Quadlet in the systemd user manager.
// The agent registry (StateDir/containers/<account>.json) is the source
// of truth; files in the customer's home directory are generated from it on creation, start,
// and restart, so manual changes to those files are overwritten:
//
//	~/.config/containers/systemd/podhost-<name>.container  Quadlet definition
//	~/.config/podhost/env/podhost-<name>.env               environment variables (0600)

type Mount struct {
	Kind         string `json:"kind"`   // "volume" | "bind"
	Source       string `json:"source"` // volume: full volume name; bind: relative path within the project directory
	SharedVolume string `json:"shared_volume,omitempty"`
	Target       string `json:"target"`            // Path in the container.
	Options      string `json:"options,omitempty"` // Supported subset: ro, z, Z (comma-separated).
}

type Container struct {
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Env         map[string]string `json:"env,omitempty"`
	DataPath    string            `json:"data_path,omitempty"`   // Container path for a persistent volume.
	Command     []string          `json:"command,omitempty"`     // Arguments after the image name (replace the image's CMD).
	Interactive bool              `json:"interactive,omitempty"` // --interactive --tty: keep the image shell from exiting immediately.
	CreatedAt   time.Time         `json:"created_at"`
	Public      *PublicAccess     `json:"public,omitempty"`

	// Fields used by containers created from a Compose project.
	Project   string   `json:"project,omitempty"`
	Service   string   `json:"service,omitempty"`
	Mounts    []Mount  `json:"mounts,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"` // Names of containers in the same project.
	Restart   string   `json:"restart,omitempty"`    // no | on-failure | always (defaults to on-failure).
	WorkDir   string   `json:"work_dir,omitempty"`
	User      string   `json:"user,omitempty"` // uid[:gid] or name[:group] from the image
}

// ContainerInfo contains a container and its systemd service state.
type ContainerInfo struct {
	Container
	State  string `json:"state"`  // active, activating, deactivating, inactive, failed, missing, unknown
	Detail string `json:"detail"` // np. running, exited, failed
}

type PublicAccess struct {
	Hostname      string `json:"hostname"`
	ContainerPort uint16 `json:"container_port"`
	HostPort      uint16 `json:"host_port"`
	Scheme        string `json:"scheme"`
}

type SetPublicAccessRequest struct {
	ContainerPort uint16 `json:"container_port"`
	Domain        string `json:"domain,omitempty"`
	Subdomain     string `json:"subdomain,omitempty"`
}

type CreateContainerRequest struct {
	Name          string              `json:"name"`
	Image         string              `json:"image"`
	Env           map[string]string   `json:"env,omitempty"`
	DataPath      string              `json:"data_path,omitempty"`
	SharedVolumes []SharedVolumeMount `json:"shared_volumes,omitempty"`
	Command       []string            `json:"command,omitempty"`
	Interactive   bool                `json:"interactive,omitempty"`
	Start         bool                `json:"start"`
}

type ContainerLogs struct {
	Service   string `json:"service"`   // systemd service messages (image pulls and startup errors)
	Container string `json:"container"` // Container output (podman logs).
}

var (
	containerNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	envKeyRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	imageRe         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,254}$`)
	dataPathRe      = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`)
	safeHomeRe      = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
)

func validateContainerName(n string) error {
	if !containerNameRe.MatchString(n) {
		return invalidf("container name %q: must match [a-z][a-z0-9-] and be 2–31 characters long", n)
	}
	return nil
}

// normalizeImage adds the default registry (docker.io) because short names such as "nginx"
// require an interactive registry selection, which cannot be performed by a systemd service.
func normalizeImage(img string) (string, error) {
	img = strings.TrimSpace(img)
	if !imageRe.MatchString(img) || strings.Contains(img, "//") || strings.Contains(img, "..") ||
		strings.HasSuffix(img, "/") {
		return "", invalidf("invalid image name %q", img)
	}
	first, _, hasSlash := strings.Cut(img, "/")
	switch {
	case hasSlash && (strings.ContainsAny(first, ".:") || first == "localhost"):
		return img, nil
	case hasSlash:
		return "docker.io/" + img, nil
	default:
		return "docker.io/library/" + img, nil
	}
}

func validateDataPath(p string) error {
	if !dataPathRe.MatchString(p) || path.Clean(p) != p || p == "/" {
		return invalidf("path %q: expected a normalized absolute path, e.g. /var/lib/data", p)
	}
	return nil
}

func validateContainer(req CreateContainerRequest) (Container, error) {
	c := Container{Name: req.Name}
	if err := validateContainerName(req.Name); err != nil {
		return c, err
	}
	img, err := normalizeImage(req.Image)
	if err != nil {
		return c, err
	}
	c.Image = img
	if err := validateEnv(req.Env); err != nil {
		return c, err
	}
	if len(req.Env) > 0 {
		c.Env = req.Env
	}
	if req.DataPath != "" {
		if err := validateDataPath(req.DataPath); err != nil {
			return c, err
		}
		c.DataPath = req.DataPath
	}
	if len(req.SharedVolumes) > 10 {
		return c, invalidf("a container can mount at most 10 shared volumes")
	}
	targets := map[string]bool{}
	if c.DataPath != "" {
		targets[c.DataPath] = true
	}
	for _, shared := range req.SharedVolumes {
		if err := validateSharedVolumeName(shared.Name); err != nil {
			return c, err
		}
		if err := validateDataPath(shared.Target); err != nil {
			return c, err
		}
		if targets[shared.Target] {
			return c, invalidf("mount target %q is used more than once", shared.Target)
		}
		targets[shared.Target] = true
		options := ""
		if shared.ReadOnly {
			options = "ro"
		}
		podmanName := sharedVolumePodmanName(shared.Name)
		c.Mounts = append(c.Mounts, Mount{
			Kind: "volume", Source: podmanName, SharedVolume: shared.Name,
			Target: shared.Target, Options: options,
		})
	}
	if err := validateCommand(req.Command); err != nil {
		return c, err
	}
	c.Command = req.Command
	c.Interactive = req.Interactive
	return c, nil
}

func unitBase(name string) string       { return "podhost-" + name }
func unitFile(name string) string       { return unitBase(name) + ".container" }
func unitService(name string) string    { return unitBase(name) + ".service" }
func volumeName(name string) string     { return unitBase(name) + "-data" }
func networkName(project string) string { return unitBase(project) }
func networkFile(project string) string { return networkName(project) + ".network" }
func networkService(project string) string {
	return networkName(project) + "-network.service"
}

const (
	quadletDir  = ".config/containers/systemd"
	envDir      = ".config/podhost/env"
	projectsDir = "podhost"
)

func envFileRel(name string) string       { return envDir + "/" + unitBase(name) + ".env" }
func unitFileRel(name string) string      { return quadletDir + "/" + unitFile(name) }
func projectDirRel(project string) string { return projectsDir + "/" + project }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renderQuadlet generates a Quadlet definition. Values have passed allowlist validation or
// have been encoded (commands), so they cannot introduce new lines or sections.
// home is needed only for environment files and bind mounts (absolute paths).
func renderQuadlet(c Container, home string) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }

	w("# Managed by podhost - manual edits are overwritten.\n[Unit]\nDescription=podhost container %s\n", c.Name)
	for _, d := range c.DependsOn {
		w("After=%s\nRequires=%s\n", unitService(d), unitService(d))
	}
	w("\n[Container]\nImage=%s\nContainerName=%s\nLabel=io.podhost.managed=true\n", c.Image, unitBase(c.Name))
	if c.Public != nil {
		w("PublishPort=127.0.0.1:%d:%d/tcp\n", c.Public.HostPort, c.Public.ContainerPort)
	}
	if len(c.Env) > 0 {
		w("EnvironmentFile=%s/%s\n", home, envFileRel(c.Name))
	}
	if c.DataPath != "" {
		w("Volume=%s:%s\n", volumeName(c.Name), c.DataPath)
	}
	for _, m := range c.Mounts {
		src := m.Source
		if m.Kind == "bind" {
			src = home + "/" + projectDirRel(c.Project)
			if m.Source != "." {
				src += "/" + m.Source
			}
		}
		opt := ""
		if m.Options != "" {
			opt = ":" + m.Options
		}
		w("Volume=%s:%s%s\n", src, m.Target, opt)
	}
	if c.Project != "" {
		w("Network=%s\nPodmanArgs=--network-alias=%s\n", networkFile(c.Project), c.Service)
	}
	if c.Interactive {
		w("PodmanArgs=--interactive --tty\n")
	}
	if c.WorkDir != "" {
		w("WorkingDir=%s\n", c.WorkDir)
	}
	if c.User != "" {
		u, g, hasG := strings.Cut(c.User, ":")
		w("User=%s\n", u)
		if hasG {
			w("Group=%s\n", g)
		}
	}
	if len(c.Command) > 0 {
		w("Exec=%s\n", execLine(c.Command))
	}
	restart := c.Restart
	if restart == "" {
		restart = "on-failure"
	}
	// Images can be large, so the default 90-second startup timeout may not allow a pull to finish.
	w("\n[Service]\nRestart=%s\nTimeoutStartSec=900\n\n[Install]\nWantedBy=default.target\n", restart)
	return b.String()
}

func renderNetwork(project string) string {
	return fmt.Sprintf("# Managed by podhost - manual edits are overwritten.\n[Network]\nNetworkName=%s\n", networkName(project))
}

// ---------- rejestr ----------

type containerStore struct{ dir string }

func (s containerStore) path(account string) (string, error) {
	if err := validateName(account); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "containers", account+".json"), nil
}

func (s containerStore) load(account string) ([]Container, error) {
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
	var list []Container
	return list, json.Unmarshal(data, &list)
}

func (s containerStore) save(account string, list []Container) error {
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

// ---------- operations as the customer ----------
//
// Scripts receive paths only as positional arguments (never interpolated into text),
// relative to $HOME and built from validated names.

const (
	writeRelScript  = `set -e; umask 077; cd "$HOME"; mkdir -p -- "$(dirname -- "$1")"; cat > "$1.tmp"; mv -f -- "$1.tmp" "$1"`
	removeRelScript = `cd "$HOME"; for f in "$@"; do rm -f -- "$f"; done`
	mkdirsScript    = `set -e; umask 077; cd "$HOME"; for d in "$@"; do mkdir -p -- "$d"; done`
	rmTreeScript    = `cd "$HOME"; rm -rf -- "$1"`
	// Verify that bind mount directories still resolve within the project directory.
	// This is defense in depth, not a security boundary: the customer could replace a symlink
	// between this check and startup. The actual boundary is the customer's UID permissions.
	checkBindsScript = `set -e; cd "$HOME"; base=$(realpath -m -- "$1"); shift; for d in "$@"; do r=$(realpath -m -- "$d"); case "$r" in "$base"|"$base"/*) ;; *) echo "bind mount $d points outside the project directory" >&2; exit 3;; esac; done`
)

func (m *Manager) cred(acc *Account) Cred {
	return Cred{Name: acc.Name, UID: uint32(acc.UID), GID: uint32(acc.GID), Home: acc.Home}
}

// userCmd runs a command as the account user.
func (m *Manager) userCmd(ctx context.Context, acc *Account, stdin, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return m.run.RunAs(ctx, m.cred(acc), stdin, name, args...)
}

func (m *Manager) writeRel(ctx context.Context, acc *Account, rel, content string) error {
	_, err := m.userCmd(ctx, acc, content, "sh", "-c", writeRelScript, "sh", rel)
	return err
}

func (m *Manager) removeRel(ctx context.Context, acc *Account, rels ...string) error {
	_, err := m.userCmd(ctx, acc, "", "sh", append([]string{"-c", removeRelScript, "sh"}, rels...)...)
	return err
}

func (m *Manager) mkdirs(ctx context.Context, acc *Account, rels ...string) error {
	_, err := m.userCmd(ctx, acc, "", "sh", append([]string{"-c", mkdirsScript, "sh"}, rels...)...)
	return err
}

// ensureUserManager starts user@UID.service (idempotently). It may not yet be running after
// enable-linger is first enabled; without it, /run/user/UID and the D-Bus session bus are absent.
func (m *Manager) ensureUserManager(ctx context.Context, uid int) error {
	if _, err := m.cmd(ctx, "systemctl", "start", fmt.Sprintf("user@%d.service", uid)); err != nil {
		return fmt.Errorf("start user@%d.service: %w", uid, err)
	}
	return nil
}

// lockAccount serializes container operations for one account without blocking other accounts.
func (m *Manager) lockAccount(account string) func() {
	v, _ := m.cLocks.LoadOrStore(account, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (m *Manager) containerAccount(account string) (*Account, error) {
	if err := validateName(account); err != nil {
		return nil, err
	}
	return m.store.get(account)
}

func findContainer(list []Container, name string) int {
	for i := range list {
		if list[i].Name == name {
			return i
		}
	}
	return -1
}

func needsHome(c Container) bool {
	if len(c.Env) > 0 {
		return true
	}
	for _, mt := range c.Mounts {
		if mt.Kind == "bind" {
			return true
		}
	}
	return false
}

// writeContainerFiles writes the Quadlet definition and environment file as the customer.
func (m *Manager) writeContainerFiles(ctx context.Context, acc *Account, c Container) error {
	if needsHome(c) && !safeHomeRe.MatchString(acc.Home) {
		return invalidf("account home directory (%q) contains characters that are not supported in environment files or bind mounts", acc.Home)
	}
	if len(c.Env) > 0 {
		if err := m.writeRel(ctx, acc, envFileRel(c.Name), renderEnvFile(c.Env)); err != nil {
			return fmt.Errorf("writing environment variables: %w", err)
		}
	} else if err := m.removeRel(ctx, acc, envFileRel(c.Name)); err != nil {
		return fmt.Errorf("removing environment variables: %w", err)
	}
	if c.Project != "" {
		if err := m.writeRel(ctx, acc, quadletDir+"/"+networkFile(c.Project), renderNetwork(c.Project)); err != nil {
			return fmt.Errorf("writing network definition: %w", err)
		}
	}
	if err := m.writeRel(ctx, acc, unitFileRel(c.Name), renderQuadlet(c, acc.Home)); err != nil {
		return fmt.Errorf("writing container definition: %w", err)
	}
	return nil
}

// reloadVerify reloads the user manager and verifies that Quadlet generated all services.
func (m *Manager) reloadVerify(ctx context.Context, acc *Account, services ...string) error {
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	args := append([]string{"--user", "show", "--property=Id,LoadState"}, services...)
	out, err := m.userCmd(ctx, acc, "", "systemctl", args...)
	if err != nil {
		return fmt.Errorf("systemctl show: %w", err)
	}
	for _, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		if !strings.Contains(block, "LoadState=loaded") {
			return invalidf("Quadlet rejected the definition (check the image and settings)")
		}
	}
	return nil
}

// checkBinds validates project bind mounts (see checkBindsScript).
func (m *Manager) checkBinds(ctx context.Context, acc *Account, project string, cs ...Container) error {
	var dirs []string
	for _, c := range cs {
		for _, mt := range c.Mounts {
			if mt.Kind == "bind" {
				dirs = append(dirs, projectDirRel(project)+"/"+mt.Source)
			}
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	args := append([]string{"-c", checkBindsScript, "sh", projectDirRel(project)}, dirs...)
	if _, err := m.userCmd(ctx, acc, "", "sh", args...); err != nil {
		var ce *CmdError
		if errors.As(err, &ce) && ce.ExitCode == 3 {
			return invalidf("%s", ce.Stderr)
		}
		return fmt.Errorf("checking bind mounts: %w", err)
	}
	return nil
}

// installUnit writes the container files, reloads the user manager, and verifies the service.
func (m *Manager) installUnit(ctx context.Context, acc *Account, c Container) error {
	if c.Project != "" {
		if err := m.mkdirs(ctx, acc, bindDirs(c)...); err != nil {
			return fmt.Errorf("creating project directories: %w", err)
		}
		if err := m.checkBinds(ctx, acc, c.Project, c); err != nil {
			return err
		}
	}
	if err := m.writeContainerFiles(ctx, acc, c); err != nil {
		return err
	}
	if err := m.reloadVerify(ctx, acc, unitService(c.Name)); err != nil {
		_ = m.removeRel(ctx, acc, unitFileRel(c.Name), envFileRel(c.Name))
		_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload")
		return err
	}
	return nil
}

func bindDirs(c Container) []string {
	var d []string
	for _, mt := range c.Mounts {
		if mt.Kind == "bind" {
			d = append(d, projectDirRel(c.Project)+"/"+mt.Source)
		}
	}
	return d
}

func (m *Manager) removeUnit(ctx context.Context, acc *Account, name string) error {
	if err := m.removeRel(ctx, acc, unitFileRel(name), envFileRel(name)); err != nil {
		return fmt.Errorf("removing container definition: %w", err)
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	return nil
}

func (m *Manager) CreateContainer(ctx context.Context, account string, req CreateContainerRequest) (*ContainerInfo, error) {
	c, err := validateContainer(req)
	if err != nil {
		return nil, err
	}
	defer m.lockAccount(account)()
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, err
	}
	list, err := m.containers.load(account)
	if err != nil {
		return nil, err
	}
	if len(list) >= m.cfg.MaxContainers {
		return nil, conflictf("container limit reached (%d)", m.cfg.MaxContainers)
	}
	if findContainer(list, c.Name) >= 0 {
		return nil, conflictf("container %q already exists", c.Name)
	}
	if err := m.validateSharedVolumeMounts(ctx, acc, []Container{c}); err != nil {
		return nil, err
	}
	c.CreatedAt = m.now().UTC()

	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return nil, err
	}
	if err := m.installUnit(ctx, acc, c); err != nil {
		return nil, err
	}
	if err := m.containers.save(account, append(list, c)); err != nil {
		_ = m.removeUnit(ctx, acc, c.Name)
		return nil, err
	}
	if req.Start {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "start", "--no-block", unitService(c.Name)); err != nil {
			log.Printf("container %s/%s created, but startup failed: %v", account, c.Name, err)
		}
	}
	return m.containerInfo(ctx, acc, c), nil
}

func (m *Manager) ListContainers(ctx context.Context, account string) ([]ContainerInfo, error) {
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, err
	}
	list, err := m.containers.load(account)
	if err != nil {
		return nil, err
	}
	return m.infos(ctx, acc, list), nil
}

func (m *Manager) infos(ctx context.Context, acc *Account, list []Container) []ContainerInfo {
	states := m.unitStates(ctx, acc, list)
	out := make([]ContainerInfo, 0, len(list))
	for _, c := range list {
		st := states[unitService(c.Name)]
		out = append(out, ContainerInfo{Container: c, State: st.state, Detail: st.detail})
	}
	return out
}

func (m *Manager) GetContainer(ctx context.Context, account, name string) (*ContainerInfo, error) {
	acc, c, err := m.findOwned(account, name)
	if err != nil {
		return nil, err
	}
	return m.containerInfo(ctx, acc, c), nil
}

func (m *Manager) findOwned(account, name string) (*Account, Container, error) {
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, Container{}, err
	}
	if err := validateContainerName(name); err != nil {
		return nil, Container{}, err
	}
	list, err := m.containers.load(account)
	if err != nil {
		return nil, Container{}, err
	}
	i := findContainer(list, name)
	if i < 0 {
		return nil, Container{}, fmt.Errorf("%w: container %q", ErrNotFound, name)
	}
	return acc, list[i], nil
}

func (m *Manager) containerInfo(ctx context.Context, acc *Account, c Container) *ContainerInfo {
	st := m.unitStates(ctx, acc, []Container{c})[unitService(c.Name)]
	return &ContainerInfo{Container: c, State: st.state, Detail: st.detail}
}

type unitState struct{ state, detail string }

// unitStates queries the user manager for all service states in one call. If that fails
// (for example, because the user manager is not running), it returns "unknown" so the list can render.
func (m *Manager) unitStates(ctx context.Context, acc *Account, list []Container) map[string]unitState {
	res := map[string]unitState{}
	unknown := unitState{"unknown", ""}
	for _, c := range list {
		res[unitService(c.Name)] = unknown
	}
	if len(list) == 0 {
		return res
	}
	args := []string{"--user", "show", "--property=Id,LoadState,ActiveState,SubState,Result"}
	for _, c := range list {
		args = append(args, unitService(c.Name))
	}
	out, err := m.userCmd(ctx, acc, "", "systemctl", args...)
	if err != nil {
		return res
	}
	for _, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		kv := map[string]string{}
		for _, ln := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(ln, "="); ok {
				kv[k] = v
			}
		}
		id := kv["Id"]
		if _, known := res[id]; !known {
			continue
		}
		if kv["LoadState"] == "not-found" {
			res[id] = unitState{"missing", "definition missing"}
			continue
		}
		detail := kv["SubState"]
		if r := kv["Result"]; r != "" && r != "success" {
			detail += " (" + r + ")"
		}
		res[id] = unitState{kv["ActiveState"], detail}
	}
	return res
}

// ContainerAction starts, stops, or restarts a container. Start and restart first regenerate
// files from the registry, so manual edits by the customer have no effect.
func (m *Manager) ContainerAction(ctx context.Context, account, name, action string) error {
	if action != "start" && action != "stop" && action != "restart" {
		return invalidf("unknown action %q", action)
	}
	defer m.lockAccount(account)()
	acc, c, err := m.findOwned(account, name)
	if err != nil {
		return err
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return err
	}
	if action == "stop" {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "stop", unitService(name)); err != nil {
			return fmt.Errorf("stop: %w", err)
		}
		return nil
	}
	if err := m.installUnit(ctx, acc, c); err != nil {
		return err
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", action, "--no-block", unitService(name)); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

// DeleteContainer stops the container and removes its definition. Volume data is kept unless
// purgeData is true. Containers from a Compose project must be removed with the project.
func (m *Manager) DeleteContainer(ctx context.Context, account, name string, purgeData bool) (retErr error) {
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	defer m.lockAccount(account)()
	acc, c, err := m.findOwned(account, name)
	if err != nil {
		return err
	}
	if c.Project != "" {
		return conflictf("container belongs to project %q; delete the entire project or edit its Compose file", c.Project)
	}
	list, err := m.containers.load(account)
	if err != nil {
		return err
	}
	if c.Public != nil {
		rest := make([]Container, 0, len(list)-1)
		for _, item := range list {
			if item.Name != name {
				rest = append(rest, item)
			}
		}
		if err := m.syncProxyRoutesFor(ctx, account, rest); err != nil {
			return err
		}
		defer func() {
			if retErr != nil {
				if restoreErr := m.syncProxyRoutes(ctx); restoreErr != nil {
					retErr = fmt.Errorf("%w (restoring reverse proxy route: %v)", retErr, restoreErr)
				}
			}
		}()
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		log.Printf("delete %s/%s: %v", account, name, err)
	}
	if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "stop", unitService(name)); err != nil {
		log.Printf("delete %s/%s: stop: %v", account, name, err)
	}
	if err := m.removeUnit(ctx, acc, name); err != nil {
		return err
	}
	_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "reset-failed", unitService(name))
	if purgeData {
		if _, err := m.userCmd(ctx, acc, "", "podman", "volume", "rm", "--force", volumeName(name)); err != nil {
			log.Printf("delete %s/%s: removing volume: %v", account, name, err)
		}
	}
	if i := findContainer(list, name); i >= 0 {
		list = append(list[:i], list[i+1:]...)
	}
	if err := m.containers.save(account, list); err != nil {
		return err
	}
	return nil
}

const maxLogBytes = 64 << 10

func tail(s string) string {
	if len(s) > maxLogBytes {
		return "…\n" + s[len(s)-maxLogBytes:]
	}
	return s
}

// ContainerLogs returns service messages (from the journal, read as root and filtered by UID
// and unit) and container output (podman logs, run as the customer). Each is best-effort:
// failure to retrieve one does not prevent returning the other.
func (m *Manager) ContainerLogs(ctx context.Context, account, name string, lines int) (*ContainerLogs, error) {
	acc, _, err := m.findOwned(account, name)
	if err != nil {
		return nil, err
	}
	if lines < 1 || lines > 500 {
		lines = 100
	}
	n := strconv.Itoa(lines)
	logs := &ContainerLogs{}
	if out, err := m.cmd(ctx, "journalctl",
		"_SYSTEMD_USER_UNIT="+unitService(name), "_UID="+strconv.Itoa(acc.UID),
		"-n", n, "--no-pager", "-o", "short-iso"); err == nil {
		logs.Service = tail(out)
	}
	if out, err := m.userCmd(ctx, acc, "", "podman", "logs", "--tail", n, unitBase(name)); err == nil {
		logs.Container = tail(out)
	}
	return logs, nil
}

// ---------- terminal ----------

func podmanShellArgv(container string) []string {
	return []string{
		"podman", "exec", "--interactive", "--tty", "--env", "TERM=xterm-256color", container,
		"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash -l || exec sh",
	}
}

// OpenShell runs `podman exec -it` in the customer's container on a PTY, as that customer.
// Returns a session and a function that releases its terminal-limit slot.
func (m *Manager) OpenShell(ctx context.Context, account, name string, cols, rows uint16) (*ptySession, func(), error) {
	acc, _, err := m.findOwned(account, name)
	if err != nil {
		return nil, nil, err
	}
	c := m.cred(acc)
	st := m.unitStates(ctx, acc, []Container{{Name: name}})[unitService(name)]
	if st.state != "active" {
		return nil, nil, conflictf("container is not running (state: %s)", st.state)
	}

	m.shellMu.Lock()
	if m.shells[account] >= m.cfg.MaxShells {
		m.shellMu.Unlock()
		return nil, nil, conflictf("too many open terminals (limit %d)", m.cfg.MaxShells)
	}
	m.shells[account]++
	m.shellMu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			m.shellMu.Lock()
			if m.shells[account]--; m.shells[account] <= 0 {
				delete(m.shells, account)
			}
			m.shellMu.Unlock()
		})
	}

	argv := m.shellArgv(unitBase(name))
	bin, err := lookupBinary(argv[0])
	if err != nil {
		release()
		return nil, nil, err
	}
	argv[0] = bin
	env := append(c.env(), "TERM=xterm-256color", "LANG=C.UTF-8")
	p, err := m.spawn(&c, argv, env, cols, rows)
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("starting terminal: %w", err)
	}
	return p, release, nil
}
