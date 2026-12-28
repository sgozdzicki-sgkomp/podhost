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

// Kontenery klienta to rootless Podman uruchamiany przez Quadlet w user managerze
// systemd tego klienta. Źródłem prawdy jest rejestr agenta (StateDir/containers/<konto>.json);
// pliki w katalogu domowym klienta są z niego wyprowadzane (przy tworzeniu, starcie i restarcie),
// więc ręczne zmiany tych plików są nadpisywane:
//
//	~/.config/containers/systemd/podhost-<nazwa>.container  definicja Quadlet
//	~/.config/podhost/env/podhost-<nazwa>.env               zmienne środowiskowe (0600)

type Mount struct {
	Kind    string `json:"kind"`              // "volume" | "bind"
	Source  string `json:"source"`            // volume: pełna nazwa wolumenu; bind: ścieżka względna w katalogu projektu
	Target  string `json:"target"`            // ścieżka w kontenerze
	Options string `json:"options,omitempty"` // podzbiór: ro, z, Z (rozdzielone przecinkami)
}

type Container struct {
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Env         map[string]string `json:"env,omitempty"`
	DataPath    string            `json:"data_path,omitempty"`   // ścieżka w kontenerze na trwały wolumen
	Command     []string          `json:"command,omitempty"`     // argumenty po nazwie obrazu (zastępują CMD obrazu)
	Interactive bool              `json:"interactive,omitempty"` // --interactive --tty: powłoka obrazu nie kończy się od razu
	CreatedAt   time.Time         `json:"created_at"`

	// Pola kontenerów z projektu compose.
	Project   string   `json:"project,omitempty"`
	Service   string   `json:"service,omitempty"`
	Mounts    []Mount  `json:"mounts,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"` // nazwy kontenerów tego samego projektu
	Restart   string   `json:"restart,omitempty"`    // no | on-failure | always (domyślnie on-failure)
	WorkDir   string   `json:"work_dir,omitempty"`
	User      string   `json:"user,omitempty"` // uid[:gid] lub nazwa[:grupa] z obrazu
}

// ContainerInfo to kontener wraz ze stanem usługi systemd.
type ContainerInfo struct {
	Container
	State  string `json:"state"`  // active, activating, deactivating, inactive, failed, missing, unknown
	Detail string `json:"detail"` // np. running, exited, failed
}

type CreateContainerRequest struct {
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Env         map[string]string `json:"env,omitempty"`
	DataPath    string            `json:"data_path,omitempty"`
	Command     []string          `json:"command,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
	Start       bool              `json:"start"`
}

type ContainerLogs struct {
	Service   string `json:"service"`   // komunikaty usługi systemd (pobieranie obrazu, błędy startu)
	Container string `json:"container"` // wyjście kontenera (podman logs)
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
		return invalidf("nazwa kontenera %q: dozwolone [a-z][a-z0-9-], 2-31 znaków", n)
	}
	return nil
}

// normalizeImage dopisuje domyślny rejestr (docker.io), bo krótkie nazwy (np. "nginx")
// wymagałyby interaktywnego wyboru rejestru, którego nie da się zrobić z usługi systemd.
func normalizeImage(img string) (string, error) {
	img = strings.TrimSpace(img)
	if !imageRe.MatchString(img) || strings.Contains(img, "//") || strings.Contains(img, "..") ||
		strings.HasSuffix(img, "/") {
		return "", invalidf("niepoprawna nazwa obrazu %q", img)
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
		return invalidf("ścieżka %q: oczekiwano znormalizowanej ścieżki bezwzględnej, np. /var/lib/data", p)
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

// renderQuadlet generuje definicję Quadlet. Wartości przeszły walidację whitelistową lub są
// kodowane (komenda), więc nie ma w nich znaków, które otwierałyby nowe linie czy sekcje.
// home jest potrzebny tylko dla zmiennych środowiskowych i bind mountów (ścieżki bezwzględne).
func renderQuadlet(c Container, home string) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }

	w("# Managed by podhost - manual edits are overwritten.\n[Unit]\nDescription=podhost container %s\n", c.Name)
	for _, d := range c.DependsOn {
		w("After=%s\nRequires=%s\n", unitService(d), unitService(d))
	}
	w("\n[Container]\nImage=%s\nContainerName=%s\nLabel=io.podhost.managed=true\n", c.Image, unitBase(c.Name))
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
	// Obraz bywa duży: domyślne 90 s na start nie wystarcza na pobranie.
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

// ---------- operacje jako użytkownik ----------
//
// Skrypty dostają ścieżki wyłącznie jako argumenty pozycyjne (nigdy sklejane w tekście),
// względne do $HOME, zbudowane z zwalidowanych nazw.

const (
	writeRelScript  = `set -e; umask 077; cd "$HOME"; mkdir -p -- "$(dirname -- "$1")"; cat > "$1.tmp"; mv -f -- "$1.tmp" "$1"`
	removeRelScript = `cd "$HOME"; for f in "$@"; do rm -f -- "$f"; done`
	mkdirsScript    = `set -e; umask 077; cd "$HOME"; for d in "$@"; do mkdir -p -- "$d"; done`
	rmTreeScript    = `cd "$HOME"; rm -rf -- "$1"`
	// Sprawdza, że katalogi bind mountów po rozwinięciu dowiązań nadal leżą w katalogu projektu.
	// To obrona warstwowa, nie granica bezpieczeństwa: między sprawdzeniem a startem użytkownik
	// mógłby podmienić dowiązanie. Prawdziwą granicą są uprawnienia UID klienta.
	checkBindsScript = `set -e; cd "$HOME"; base=$(realpath -m -- "$1"); shift; for d in "$@"; do r=$(realpath -m -- "$d"); case "$r" in "$base"|"$base"/*) ;; *) echo "bind mount $d wskazuje poza katalog projektu" >&2; exit 3;; esac; done`
)

func (m *Manager) cred(acc *Account) Cred {
	return Cred{Name: acc.Name, UID: uint32(acc.UID), GID: uint32(acc.GID), Home: acc.Home}
}

// userCmd uruchamia polecenie jako użytkownik konta.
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

// ensureUserManager startuje user@UID.service (idempotentnie), bo po świeżym enable-linger
// może jeszcze nie działać, a bez niego nie ma /run/user/UID ani magistrali D-Bus.
func (m *Manager) ensureUserManager(ctx context.Context, uid int) error {
	if _, err := m.cmd(ctx, "systemctl", "start", fmt.Sprintf("user@%d.service", uid)); err != nil {
		return fmt.Errorf("start user@%d.service: %w", uid, err)
	}
	return nil
}

// lockAccount serializuje operacje na kontenerach jednego konta (bez blokowania innych kont).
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

// writeContainerFiles zapisuje (jako użytkownik) definicję Quadlet i plik zmiennych.
func (m *Manager) writeContainerFiles(ctx context.Context, acc *Account, c Container) error {
	if needsHome(c) && !safeHomeRe.MatchString(acc.Home) {
		return invalidf("katalog domowy konta (%q) zawiera znaki, z którymi zmienne środowiskowe i bind mounty nie działają", acc.Home)
	}
	if len(c.Env) > 0 {
		if err := m.writeRel(ctx, acc, envFileRel(c.Name), renderEnvFile(c.Env)); err != nil {
			return fmt.Errorf("zapis zmiennych środowiskowych: %w", err)
		}
	} else if err := m.removeRel(ctx, acc, envFileRel(c.Name)); err != nil {
		return fmt.Errorf("usuwanie zmiennych środowiskowych: %w", err)
	}
	if c.Project != "" {
		if err := m.writeRel(ctx, acc, quadletDir+"/"+networkFile(c.Project), renderNetwork(c.Project)); err != nil {
			return fmt.Errorf("zapis definicji sieci: %w", err)
		}
	}
	if err := m.writeRel(ctx, acc, unitFileRel(c.Name), renderQuadlet(c, acc.Home)); err != nil {
		return fmt.Errorf("zapis definicji kontenera: %w", err)
	}
	return nil
}

// reloadVerify przeładowuje user managera i sprawdza, że Quadlet wygenerował wszystkie usługi.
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
			return invalidf("Quadlet odrzucił definicję (sprawdź obraz i ustawienia)")
		}
	}
	return nil
}

// checkBinds weryfikuje bind mounty projektu (patrz checkBindsScript).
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
		return fmt.Errorf("sprawdzanie bind mountów: %w", err)
	}
	return nil
}

// installUnit zapisuje pliki kontenera, przeładowuje user managera i weryfikuje usługę.
func (m *Manager) installUnit(ctx context.Context, acc *Account, c Container) error {
	if c.Project != "" {
		if err := m.mkdirs(ctx, acc, bindDirs(c)...); err != nil {
			return fmt.Errorf("tworzenie katalogów projektu: %w", err)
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
		return fmt.Errorf("usuwanie definicji kontenera: %w", err)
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
		return nil, conflictf("osiągnięto limit kontenerów (%d)", m.cfg.MaxContainers)
	}
	if findContainer(list, c.Name) >= 0 {
		return nil, conflictf("kontener %q już istnieje", c.Name)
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
			log.Printf("kontener %s/%s utworzony, ale start nie powiódł się: %v", account, c.Name, err)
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
		return nil, Container{}, fmt.Errorf("%w: kontener %q", ErrNotFound, name)
	}
	return acc, list[i], nil
}

func (m *Manager) containerInfo(ctx context.Context, acc *Account, c Container) *ContainerInfo {
	st := m.unitStates(ctx, acc, []Container{c})[unitService(c.Name)]
	return &ContainerInfo{Container: c, State: st.state, Detail: st.detail}
}

type unitState struct{ state, detail string }

// unitStates pyta user managera o stan usług jednym wywołaniem. Gdy się nie da
// (np. user manager nie działa), zwraca "unknown" zamiast błędu: lista ma się wyświetlić.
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
			res[id] = unitState{"missing", "brak definicji"}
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

// ContainerAction wykonuje start, stop lub restart. Start i restart najpierw odtwarzają
// pliki z rejestru, więc ręczne zmiany użytkownika w nich nie mają wpływu.
func (m *Manager) ContainerAction(ctx context.Context, account, name, action string) error {
	if action != "start" && action != "stop" && action != "restart" {
		return invalidf("nieznana akcja %q", action)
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

// DeleteContainer zatrzymuje kontener i usuwa jego definicję. Dane z wolumenu zostają,
// chyba że purgeData=true. Kontenery z projektu compose usuwa się razem z projektem.
func (m *Manager) DeleteContainer(ctx context.Context, account, name string, purgeData bool) error {
	defer m.lockAccount(account)()
	acc, c, err := m.findOwned(account, name)
	if err != nil {
		return err
	}
	if c.Project != "" {
		return conflictf("kontener należy do projektu %q; usuń cały projekt albo zmień jego plik compose", c.Project)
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
			log.Printf("delete %s/%s: usuwanie wolumenu: %v", account, name, err)
		}
	}
	list, err := m.containers.load(account)
	if err != nil {
		return err
	}
	if i := findContainer(list, name); i >= 0 {
		list = append(list[:i], list[i+1:]...)
	}
	return m.containers.save(account, list)
}

const maxLogBytes = 64 << 10

func tail(s string) string {
	if len(s) > maxLogBytes {
		return "…\n" + s[len(s)-maxLogBytes:]
	}
	return s
}

// ContainerLogs zwraca dwie części: komunikaty usługi (z dziennika, czytanego jako root
// z filtrem po UID i jednostce) oraz wyjście kontenera (podman logs, jako użytkownik).
// Każda część jest "best effort": brak jednej nie przeszkadza drugiej.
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

// OpenShell uruchamia `podman exec -it` w kontenerze klienta, na PTY, jako ten klient.
// Zwraca sesję i funkcję zwalniającą miejsce w limicie terminali.
func (m *Manager) OpenShell(ctx context.Context, account, name string, cols, rows uint16) (*ptySession, func(), error) {
	acc, _, err := m.findOwned(account, name)
	if err != nil {
		return nil, nil, err
	}
	c := m.cred(acc)
	st := m.unitStates(ctx, acc, []Container{{Name: name}})[unitService(name)]
	if st.state != "active" {
		return nil, nil, conflictf("kontener nie działa (stan: %s)", st.state)
	}

	m.shellMu.Lock()
	if m.shells[account] >= m.cfg.MaxShells {
		m.shellMu.Unlock()
		return nil, nil, conflictf("zbyt wiele otwartych terminali (limit %d)", m.cfg.MaxShells)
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
		return nil, nil, fmt.Errorf("uruchomienie terminala: %w", err)
	}
	return p, release, nil
}
