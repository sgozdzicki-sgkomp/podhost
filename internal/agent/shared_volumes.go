package agent

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
)

const sharedVolumePrefix = "podhost-shared_"

var sharedVolumeNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

type SharedVolume struct {
	Name string `json:"name"`
}

type SharedVolumeMount struct {
	Name     string `json:"name"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

type CreateSharedVolumeRequest struct {
	Name string `json:"name"`
}

func validateSharedVolumeName(name string) error {
	if !sharedVolumeNameRe.MatchString(name) {
		return invalidf("shared storage name %q: must match [a-z][a-z0-9-] and be 2–31 characters long", name)
	}
	return nil
}

func sharedVolumePodmanName(name string) string {
	return sharedVolumePrefix + name
}

func sharedVolumeNameFromPodman(name string) (string, bool) {
	if !strings.HasPrefix(name, sharedVolumePrefix) {
		return "", false
	}
	shortName := strings.TrimPrefix(name, sharedVolumePrefix)
	if validateSharedVolumeName(shortName) != nil {
		return "", false
	}
	return shortName, true
}

func (m *Manager) listSharedVolumes(ctx context.Context, acc *Account) ([]SharedVolume, error) {
	out, err := m.userCmd(ctx, acc, "", "podman", "volume", "ls", "--format", "{{.Name}}")
	if err != nil {
		return nil, fmt.Errorf("listing shared volumes: %w", err)
	}
	var volumes []SharedVolume
	for _, name := range strings.Fields(out) {
		if shortName, ok := sharedVolumeNameFromPodman(name); ok {
			volumes = append(volumes, SharedVolume{Name: shortName})
		}
	}
	sort.Slice(volumes, func(i, j int) bool { return volumes[i].Name < volumes[j].Name })
	return volumes, nil
}

func (m *Manager) ListSharedVolumes(ctx context.Context, account string) ([]SharedVolume, error) {
	defer m.lockAccount(account)()
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, err
	}
	return m.listSharedVolumes(ctx, acc)
}

func (m *Manager) CreateSharedVolume(ctx context.Context, account string, req CreateSharedVolumeRequest) (*SharedVolume, error) {
	if err := validateSharedVolumeName(req.Name); err != nil {
		return nil, err
	}
	defer m.lockAccount(account)()
	acc, err := m.containerAccount(account)
	if err != nil {
		return nil, err
	}
	volumes, err := m.listSharedVolumes(ctx, acc)
	if err != nil {
		return nil, err
	}
	for _, volume := range volumes {
		if volume.Name == req.Name {
			return nil, conflictf("shared storage %q already exists", req.Name)
		}
	}
	if _, err := m.userCmd(ctx, acc, "", "podman", "volume", "create", "--label", "io.podhost.shared=true", sharedVolumePodmanName(req.Name)); err != nil {
		return nil, fmt.Errorf("creating shared storage: %w", err)
	}
	return &SharedVolume{Name: req.Name}, nil
}

func (m *Manager) DeleteSharedVolume(ctx context.Context, account, name string) error {
	if err := validateSharedVolumeName(name); err != nil {
		return err
	}
	defer m.lockAccount(account)()
	acc, err := m.containerAccount(account)
	if err != nil {
		return err
	}
	volumes, err := m.listSharedVolumes(ctx, acc)
	if err != nil {
		return err
	}
	found := false
	for _, volume := range volumes {
		if volume.Name == name {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: shared storage %q", ErrNotFound, name)
	}
	containers, err := m.containers.load(account)
	if err != nil {
		return err
	}
	for _, container := range containers {
		for _, mount := range container.Mounts {
			if mount.SharedVolume == name {
				return conflictf("shared storage %q is mounted by container %q", name, container.Name)
			}
		}
	}
	if _, err := m.userCmd(ctx, acc, "", "podman", "volume", "rm", sharedVolumePodmanName(name)); err != nil {
		log.Printf("delete shared storage %s/%s: %v", account, name, err)
		return conflictf("shared storage %q could not be removed; ensure no container is using it", name)
	}
	return nil
}

func (m *Manager) validateSharedVolumeMounts(ctx context.Context, acc *Account, containers []Container) error {
	required := map[string]bool{}
	for _, container := range containers {
		for _, mount := range container.Mounts {
			if mount.SharedVolume != "" {
				required[mount.SharedVolume] = true
			}
		}
	}
	if len(required) == 0 {
		return nil
	}
	volumes, err := m.listSharedVolumes(ctx, acc)
	if err != nil {
		return err
	}
	for _, volume := range volumes {
		delete(required, volume.Name)
	}
	for _, name := range sortedKeys(required) {
		return invalidf("shared storage %q does not exist; create it on the Storage page first", name)
	}
	return nil
}
