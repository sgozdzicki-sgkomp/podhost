package agent

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestSharedVolumeLifecycle(t *testing.T) {
	m, fr := setupProjects(t)
	fr.volumes["podhost-web-data"] = true
	fr.volumes["unmanaged"] = true

	volumes, err := m.ListSharedVolumes(context.Background(), "alice")
	if err != nil || len(volumes) != 0 {
		t.Fatalf("list unmanaged volumes: %+v, %v", volumes, err)
	}
	if _, err := m.CreateSharedVolume(context.Background(), "alice", CreateSharedVolumeRequest{Name: "bad_name"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid shared storage name: %v", err)
	}
	created, err := m.CreateSharedVolume(context.Background(), "alice", CreateSharedVolumeRequest{Name: "assets"})
	if err != nil || created.Name != "assets" {
		t.Fatalf("create shared storage: %+v, %v", created, err)
	}
	if !fr.volumes["podhost-shared_assets"] {
		t.Fatal("Podman shared volume was not created")
	}
	if _, err := m.CreateSharedVolume(context.Background(), "alice", CreateSharedVolumeRequest{Name: "assets"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate shared storage should conflict: %v", err)
	}
	volumes, err = m.ListSharedVolumes(context.Background(), "alice")
	if err != nil || len(volumes) != 1 || volumes[0].Name != "assets" {
		t.Fatalf("list shared storage: %+v, %v", volumes, err)
	}
	if err := m.DeleteSharedVolume(context.Background(), "alice", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing shared storage should return not found: %v", err)
	}
	if err := m.DeleteSharedVolume(context.Background(), "alice", "assets"); err != nil {
		t.Fatalf("delete shared storage: %v", err)
	}
	if fr.volumes["podhost-shared_assets"] {
		t.Fatal("Podman shared volume was not removed")
	}
}

func TestSharedVolumeMountOnStandaloneContainer(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{
		Name: "web", Image: "nginx", SharedVolumes: []SharedVolumeMount{{Name: "missing", Target: "/data"}},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mounting missing shared storage should fail: %v", err)
	}
	if _, err := m.CreateSharedVolume(ctx, "alice", CreateSharedVolumeRequest{Name: "assets"}); err != nil {
		t.Fatal(err)
	}
	info, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{
		Name: "web", Image: "nginx", SharedVolumes: []SharedVolumeMount{{Name: "assets", Target: "/data", ReadOnly: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Mounts) != 1 || info.Mounts[0].SharedVolume != "assets" {
		t.Fatalf("container did not retain shared storage mount: %+v", info.Mounts)
	}
	if unit := fr.units[unitFile("web")]; !strings.Contains(unit, "Volume=podhost-shared_assets:/data:ro") {
		t.Fatalf("shared volume was not rendered into Quadlet:\n%s", unit)
	}
	if err := m.DeleteSharedVolume(ctx, "alice", "assets"); !errors.Is(err, ErrConflict) {
		t.Fatalf("mounted shared storage should not be removable: %v", err)
	}
	if err := m.DeleteContainer(ctx, "alice", "web", false); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteSharedVolume(ctx, "alice", "assets"); err != nil {
		t.Fatalf("shared storage should remain after deleting its container: %v", err)
	}
}

func TestSharedVolumeMountValidation(t *testing.T) {
	bad := []CreateContainerRequest{
		{Name: "web", Image: "nginx", SharedVolumes: []SharedVolumeMount{{Name: "bad_name", Target: "/data"}}},
		{Name: "web", Image: "nginx", SharedVolumes: []SharedVolumeMount{{Name: "assets", Target: "relative"}}},
		{Name: "web", Image: "nginx", DataPath: "/data", SharedVolumes: []SharedVolumeMount{{Name: "assets", Target: "/data"}}},
	}
	for _, req := range bad {
		if _, err := validateContainer(req); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid shared mount accepted: %+v: %v", req.SharedVolumes, err)
		}
	}
}

func TestProjectCanUseAccountSharedVolume(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	compose := "services:\n  web:\n    image: nginx\n    volumes: ['shared-data:/srv/data']\nvolumes:\n  shared-data:\n    external: true\n"
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: compose}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing shared storage should be rejected: %v", err)
	}
	if _, err := m.CreateSharedVolume(ctx, "alice", CreateSharedVolumeRequest{Name: "shared-data"}); err != nil {
		t.Fatal(err)
	}
	project, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: compose})
	if err != nil {
		t.Fatal(err)
	}
	if len(project.Volumes) != 0 || len(project.Containers) != 1 || len(project.Containers[0].Mounts) != 1 ||
		project.Containers[0].Mounts[0].SharedVolume != "shared-data" {
		t.Fatalf("shared storage was not attached correctly: %+v", project)
	}
	if unit := fr.units[unitFile("site-web")]; !strings.Contains(unit, "Volume=podhost-shared_shared-data:/srv/data") {
		t.Fatalf("shared volume was not rendered into Quadlet:\n%s", unit)
	}
	if err := m.DeleteSharedVolume(ctx, "alice", "shared-data"); !errors.Is(err, ErrConflict) {
		t.Fatalf("shared storage attached to a project should not be removable: %v", err)
	}
	if err := m.DeleteProject(ctx, "alice", "site", true); err != nil {
		t.Fatal(err)
	}
	if !fr.volumes["podhost-shared_shared-data"] {
		t.Fatal("purging the project must not delete account shared storage")
	}
	if err := m.DeleteSharedVolume(ctx, "alice", "shared-data"); err != nil {
		t.Fatalf("shared storage should be deletable after removing its project: %v", err)
	}
}

func TestServerSharedVolumeRoutes(t *testing.T) {
	m, _ := setupProjects(t)
	h := NewServer(m).routes()
	if rec := do(t, h, "GET", "/v1/accounts/alice/shared-volumes", ""); rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
		t.Fatalf("list empty shared storage: %d %s", rec.Code, rec.Body)
	}
	rec := do(t, h, "POST", "/v1/accounts/alice/shared-volumes", `{"name":"assets"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"assets"`) {
		t.Fatalf("create shared storage: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/v1/accounts/alice/shared-volumes", `{"name":"bad_name"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid shared storage name: %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/v1/accounts/alice/shared-volumes/assets", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete shared storage: %d %s", rec.Code, rec.Body)
	}
}
