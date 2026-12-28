package agent

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestNormalizeImage(t *testing.T) {
	ok := map[string]string{
		"nginx":                                   "docker.io/library/nginx",
		"nginx:1.27-alpine":                       "docker.io/library/nginx:1.27-alpine",
		"bitnami/redis:7":                         "docker.io/bitnami/redis:7",
		"ghcr.io/org/app:latest":                  "ghcr.io/org/app:latest",
		"localhost/mine:dev":                      "localhost/mine:dev",
		"registry.example.com:5000/a/b":           "registry.example.com:5000/a/b",
		"  alpine  ":                              "docker.io/library/alpine",
		"nginx@sha256:" + strings.Repeat("a", 64): "docker.io/library/nginx@sha256:" + strings.Repeat("a", 64),
	}
	for in, want := range ok {
		if got, err := normalizeImage(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-x", "a b", "nginx\nExec=/bin/sh", "a//b", "a/../b", "nginx/", "img;rm", `img"`, "img%n", "img$x"} {
		if _, err := normalizeImage(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: expected ErrInvalid, got %v", in, err)
		}
	}
}

func TestValidateContainer(t *testing.T) {
	good := CreateContainerRequest{Name: "web", Image: "nginx", DataPath: "/var/lib/data",
		Env:     map[string]string{"A": "b", "PASS": `p@ss w"ord$HOME %h #!\`, "EMPTY": ""},
		Command: []string{"sh", "-c", `while true; do echo "hi $USER"; sleep 1; done`}, Interactive: true}
	if _, err := validateContainer(good); err != nil {
		t.Fatal(err)
	}
	bad := []CreateContainerRequest{
		{Name: "W", Image: "nginx"}, {Name: "a", Image: "nginx"}, {Name: "-ab", Image: "nginx"}, {Name: "web;x", Image: "nginx"},
		{Name: "web", Image: ""},
		{Name: "web", Image: "nginx", Env: map[string]string{"1A": "x"}},
		{Name: "web", Image: "nginx", Env: map[string]string{"A B": "x"}},
		{Name: "web", Image: "nginx", Env: map[string]string{"A": "x\nExec=/bin/evil"}},
		{Name: "web", Image: "nginx", Env: map[string]string{"A": "x\ry"}},
		{Name: "web", Image: "nginx", Env: map[string]string{"A": "x\x00y"}},
		{Name: "web", Image: "nginx", Env: map[string]string{"A": strings.Repeat("x", 5000)}},
		{Name: "web", Image: "nginx", Command: []string{""}},
		{Name: "web", Image: "nginx", Command: []string{"sh", ";"}},
		{Name: "web", Image: "nginx", Command: []string{"a\nb"}},
		{Name: "web", Image: "nginx", Command: []string{"a\x00b"}},
		{Name: "web", Image: "nginx", DataPath: "relative"},
		{Name: "web", Image: "nginx", DataPath: "/a/../b"},
		{Name: "web", Image: "nginx", DataPath: "/"},
		{Name: "web", Image: "nginx", DataPath: "/a//b"},
		{Name: "web", Image: "nginx", DataPath: "/a b"},
		{Name: "web", Image: "nginx", DataPath: "/a/"},
	}
	for i, r := range bad {
		if _, err := validateContainer(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("#%d %+v: expected ErrInvalid, got %v", i, r, err)
		}
	}
	many := map[string]string{}
	for i := 0; i < 51; i++ {
		many["K"+strconv.Itoa(i)] = "x"
	}
	if _, err := validateContainer(CreateContainerRequest{Name: "web", Image: "nginx", Env: many}); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many environment variables: %v", err)
	}
}

func TestRenderQuadlet(t *testing.T) {
	c := Container{Name: "web", Image: "docker.io/library/nginx:alpine",
		Env: map[string]string{"B": "2", "A": "1"}, DataPath: "/usr/share/nginx/html",
		Command: []string{"sh", "-c", `echo "a b" $HOME`}, Interactive: true}
	want := `# Managed by podhost - manual edits are overwritten.
[Unit]
Description=podhost container web

[Container]
Image=docker.io/library/nginx:alpine
ContainerName=podhost-web
Label=io.podhost.managed=true
EnvironmentFile=/home/alice/.config/podhost/env/podhost-web.env
Volume=podhost-web-data:/usr/share/nginx/html
PodmanArgs=--interactive --tty
Exec="sh" "-c" "echo \"a b\" $$HOME"

[Service]
Restart=on-failure
TimeoutStartSec=900

[Install]
WantedBy=default.target
`
	if got := renderQuadlet(c, "/home/alice"); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	plain := renderQuadlet(Container{Name: "x1", Image: "a/b"}, "/home/alice")
	for _, absent := range []string{"Volume=", "EnvironmentFile=", "Exec=", "PodmanArgs=", "Network="} {
		if strings.Contains(plain, absent) {
			t.Errorf("simple container should not have %s:\n%s", absent, plain)
		}
	}
	if got := renderEnvFile(c.Env); got != "A=1\nB=2\n" {
		t.Errorf("env file: %q", got)
	}
}

func setupContainers(t *testing.T) (*Manager, *fakeRunner) {
	t.Helper()
	m, fr := newTestManager(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	fr.calls, fr.stdins = nil, nil
	return m, fr
}

func TestCreateContainer(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	info, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{
		Name: "web", Image: "nginx:alpine", Env: map[string]string{"MODE": "prod"}, DataPath: "/data", Start: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Image != "docker.io/library/nginx:alpine" || info.State != "active" {
		t.Fatalf("%+v", info)
	}
	// File written as the customer (UID 10000), not as root.
	content, ok := fr.units["podhost-web.container"]
	if !ok || !strings.Contains(content, "Image=docker.io/library/nginx:alpine") || !strings.Contains(content, "EnvironmentFile=") {
		t.Fatalf("unit: %q", content)
	}
	if strings.Contains(content, "MODE=prod") {
		t.Error("environment variable values must not be written to the unit file (which is not mode 0600)")
	}
	if fr.units["podhost-web.env"] != "MODE=prod\n" {
		t.Errorf("environment file: %q", fr.units["podhost-web.env"])
	}
	for _, c := range fr.calls {
		if strings.HasPrefix(c, "systemctl --user") || strings.HasPrefix(c, "sh -c") || strings.HasPrefix(c, "podman") {
			t.Errorf("customer command ran without RunAs (as root): %q", c)
		}
	}
	for _, want := range []string{
		"systemctl start user@10000.service",
		"as:10000 sh -c",
		"as:10000 systemctl --user daemon-reload",
		"as:10000 systemctl --user show --property=Id,LoadState podhost-web.service",
		"as:10000 systemctl --user start --no-block podhost-web.service",
	} {
		if !fr.has(want) {
			t.Errorf("call %q missing from %v", want, fr.calls)
		}
	}
	if !(fr.index("systemctl start user@") < fr.index("as:10000 sh -c") && fr.index("as:10000 sh -c") < fr.index("as:10000 systemctl --user start")) {
		t.Errorf("incorrect order: %v", fr.calls)
	}
	// rejestr
	list, _ := m.ListContainers(ctx, "alice")
	if len(list) != 1 || list[0].Name != "web" || list[0].State != "active" {
		t.Fatalf("%+v", list)
	}
	// Duplicate.
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate: %v", err)
	}
}

func TestCreateContainerWithoutStart(t *testing.T) {
	m, fr := setupContainers(t)
	info, err := m.CreateContainer(context.Background(), "alice", CreateContainerRequest{Name: "db", Image: "redis"})
	if err != nil || info.State != "inactive" {
		t.Fatalf("%+v %v", info, err)
	}
	if fr.has("as:10000 systemctl --user start") {
		t.Error("should not start")
	}
}

func TestCreateContainerQuadletRejects(t *testing.T) {
	m, fr := setupContainers(t)
	fr.quadletRejects = true
	_, err := m.CreateContainer(context.Background(), "alice", CreateContainerRequest{Name: "web", Image: "nginx"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if _, ok := fr.units["podhost-web.container"]; ok {
		t.Error("rejected file should have been removed")
	}
	if list, _ := m.ListContainers(context.Background(), "alice"); len(list) != 0 {
		t.Errorf("registry should not contain the container: %+v", list)
	}
}

func TestContainerLimit(t *testing.T) {
	m, _ := setupContainers(t)
	m.cfg.MaxContainers = 2
	ctx := context.Background()
	for _, n := range []string{"c1", "c2"} {
		if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: n, Image: "alpine"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "c3", Image: "alpine"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict (limit), got %v", err)
	}
}

func TestContainerIsolationBetweenAccounts(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	m.Create(ctx, CreateRequest{Name: "bob"})
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	fr.calls = nil
	// Bob must not see or control Alice's containers.
	if list, _ := m.ListContainers(ctx, "bob"); len(list) != 0 {
		t.Errorf("bob can see another account's containers: %+v", list)
	}
	if _, err := m.GetContainer(ctx, "bob", "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	for _, act := range []string{"start", "stop", "restart"} {
		if err := m.ContainerAction(ctx, "bob", "web", act); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", act, err)
		}
	}
	if err := m.DeleteContainer(ctx, "bob", "web", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete: %v", err)
	}
	if _, _, err := m.OpenShell(ctx, "bob", "web", 80, 24); !errors.Is(err, ErrNotFound) {
		t.Errorf("shell: %v", err)
	}
	for _, c := range fr.calls {
		if strings.HasPrefix(c, "as:") {
			t.Errorf("no commands should have been run: %q", c)
		}
	}
	// An account without an agent record (for example root/admin) cannot have containers.
	if _, err := m.CreateContainer(ctx, "moon", CreateContainerRequest{Name: "x1", Image: "alpine"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unmanaged account: %v", err)
	}
}

func TestContainerActions(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx", Start: true})

	// A manual file change by the user is reverted on restart.
	fr.units["podhost-web.container"] = "[Container]\nImage=evil\n"
	if err := m.ContainerAction(ctx, "alice", "web", "restart"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fr.units["podhost-web.container"], "evil") {
		t.Error("file should have been regenerated from the registry")
	}
	if !fr.has("as:10000 systemctl --user restart --no-block podhost-web.service") {
		t.Errorf("%v", fr.calls)
	}
	if err := m.ContainerAction(ctx, "alice", "web", "stop"); err != nil {
		t.Fatal(err)
	}
	if info, _ := m.GetContainer(ctx, "alice", "web"); info.State != "inactive" {
		t.Errorf("po stop: %+v", info)
	}
	if err := m.ContainerAction(ctx, "alice", "web", "rm -rf"); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown action: %v", err)
	}
}

func TestDeleteContainer(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx", DataPath: "/data", Start: true})
	fr.calls = nil
	if err := m.DeleteContainer(ctx, "alice", "web", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := fr.units["podhost-web.container"]; ok {
		t.Error("unit file should have been removed")
	}
	if fr.has("as:10000 podman volume rm") {
		t.Error("data should be kept without purge")
	}
	if list, _ := m.ListContainers(ctx, "alice"); len(list) != 0 {
		t.Errorf("%+v", list)
	}
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx", DataPath: "/data"})
	if err := m.DeleteContainer(ctx, "alice", "web", true); err != nil {
		t.Fatal(err)
	}
	if !fr.has("as:10000 podman volume rm --force podhost-web-data") {
		t.Errorf("volume was not removed: %v", fr.calls)
	}
}

func TestDeleteAccountRemovesContainerRegistry(t *testing.T) {
	m, _ := setupContainers(t)
	ctx := context.Background()
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"})
	if err := m.Delete(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	list, err := m.containers.load("alice")
	if err != nil || len(list) != 0 {
		t.Errorf("container registry after account deletion: %+v %v", list, err)
	}
}

func TestUnitStatesUnknownWhenManagerDown(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"})
	fr.failOn = "as:10000 systemctl --user show"
	list, err := m.ListContainers(ctx, "alice")
	if err != nil || len(list) != 1 || list[0].State != "unknown" {
		t.Fatalf("list should be rendered despite the error: %+v %v", list, err)
	}
}

func TestContainerLogs(t *testing.T) {
	m, fr := setupContainers(t)
	ctx := context.Background()
	m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"})
	fr.calls = nil
	if _, err := m.ContainerLogs(ctx, "alice", "web", 50); err != nil {
		t.Fatal(err)
	}
	if !fr.has("journalctl _SYSTEMD_USER_UNIT=podhost-web.service _UID=10000 -n 50 --no-pager") {
		t.Errorf("%v", fr.calls)
	}
	if !fr.has("as:10000 podman logs --tail 50 podhost-web") {
		t.Errorf("%v", fr.calls)
	}
	// An out-of-range line count falls back to the default of 100.
	fr.calls = nil
	m.ContainerLogs(ctx, "alice", "web", 99999)
	if !fr.has("journalctl _SYSTEMD_USER_UNIT=podhost-web.service _UID=10000 -n 100") {
		t.Errorf("%v", fr.calls)
	}
}
