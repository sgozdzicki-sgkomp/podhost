package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const simpleCompose = `
services:
  db:
    image: mariadb:11
    environment: {MARIADB_ROOT_PASSWORD: 'sekret!#$$x'}
    volumes: ['dbdata:/var/lib/mysql']
  web:
    image: nginx:alpine
    depends_on: [db]
    volumes: ['./site:/usr/share/nginx/html:ro']
volumes:
  dbdata:
`

func setupProjects(t *testing.T) (*Manager, *fakeRunner) {
	t.Helper()
	m, fr := newTestManager(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	fr.calls, fr.stdins = nil, nil
	return m, fr
}

func TestCreateProject(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	p, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	if err != nil {
		t.Fatal(err)
	}

	if len(p.Containers) != 2 || p.Containers[0].State != "active" || p.Name != "site" {
		t.Fatalf("%+v", p)
	}
	// Files written as the customer: Compose file, network, units, and environment file.
	for _, f := range []string{"docker-compose.yaml", "podhost-site.network", "podhost-site-db.container", "podhost-site-web.container", "podhost-site-db.env"} {
		if _, ok := fr.units[f]; !ok {
			t.Errorf("missing file %s (found: %v)", f, keys(fr.units))
		}
	}
	if fr.units["docker-compose.yaml"] != simpleCompose {
		t.Error("the Compose file copy differs from the submitted content")
	}
	if fr.units["podhost-site-db.env"] != "MARIADB_ROOT_PASSWORD=sekret!#$x\n" {
		t.Errorf("env: %q", fr.units["podhost-site-db.env"])
	}
	web := fr.units["podhost-site-web.container"]
	for _, want := range []string{
		"After=podhost-site-db.service", "Requires=podhost-site-db.service",
		"Network=podhost-site.network", "PodmanArgs=--network-alias=web",
		"/podhost/site/site:/usr/share/nginx/html:ro",
	} {
		if !strings.Contains(web, want) {
			t.Errorf("missing %q in web unit:\n%s", want, web)
		}
	}
	// One reload for the whole project; start all services with one command.
	if n := fr.anyCall("as:10000 systemctl --user daemon-reload"); n != 1 {
		t.Errorf("daemon-reload called %d times", n)
	}
	if !fr.has("as:10000 systemctl --user start --no-block podhost-site-db.service podhost-site-web.service") {
		t.Errorf("%v", fr.calls)
	}
	// Registry: containers are listed with their project fields.
	list, _ := m.ListContainers(ctx, "alice")
	if len(list) != 2 || list[0].Project != "site" || list[1].Service != "web" {
		t.Errorf("%+v", list)
	}
	projects, _ := m.ListProjects(ctx, "alice")
	if len(projects) != 1 || len(projects[0].Containers) != 2 || projects[0].Compose != simpleCompose {
		t.Errorf("%+v", projects)
	}
	// Duplicate.
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate: %v", err)
	}
}

func keys(m map[string]string) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	return k
}

func TestProjectNeverMountsHostPaths(t *testing.T) {
	m, fr := setupProjects(t)
	if _, err := m.CreateProject(context.Background(), "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose}); err != nil {
		t.Fatal(err)
	}
	home := m.mustAccount(t, "alice").Home
	for name, unit := range fr.units {
		for _, ln := range strings.Split(unit, "\n") {
			if !strings.HasPrefix(ln, "Volume=") {
				continue
			}
			src := strings.SplitN(strings.TrimPrefix(ln, "Volume="), ":", 2)[0]
			if strings.HasPrefix(src, "/") && !strings.HasPrefix(src, home+"/podhost/site") {
				t.Errorf("%s: bind mount outside the project directory: %s", name, ln)
			}
		}
	}
}

func (m *Manager) mustAccount(t *testing.T, name string) *Account {
	t.Helper()
	a, err := m.store.get(name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCreateProjectRejectsBadCompose(t *testing.T) {
	m, fr := setupProjects(t)
	_, err := m.CreateProject(context.Background(), "alice", CreateProjectRequest{Name: "evil", Compose: "services:\n  a:\n    image: x\n    volumes: ['/etc:/e']\n"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if len(fr.calls) != 0 {
		t.Errorf("rejected Compose input must not run any commands: %v", fr.calls)
	}
}

func TestCreateProjectRollbackOnQuadletRejection(t *testing.T) {
	m, fr := setupProjects(t)
	fr.quadletRejects = true
	_, err := m.CreateProject(context.Background(), "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	for f := range fr.units {
		if strings.HasPrefix(f, "podhost-site") {
			t.Errorf("file remains after rollback: %s", f)
		}
	}
	if list, _ := m.ListContainers(context.Background(), "alice"); len(list) != 0 {
		t.Errorf("container registry: %+v", list)
	}
	if ps, _ := m.ListProjects(context.Background(), "alice"); len(ps) != 0 {
		t.Errorf("project registry: %+v", ps)
	}
	if fr.has("as:10000 systemctl --user start") {
		t.Error("should not start")
	}
}

func TestCreateProjectBindEscapeViaSymlink(t *testing.T) {
	m, fr := setupProjects(t)
	fr.escapeBind = true // Simulate ./site being a symlink outside the project.
	_, err := m.CreateProject(context.Background(), "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "outside the project directory") {
		t.Fatalf("%v", err)
	}
	if fr.has("as:10000 systemctl --user start") {
		t.Error("must not start after detecting a path escape")
	}
	if ps, _ := m.ListProjects(context.Background(), "alice"); len(ps) != 0 {
		t.Error("project should not have been saved")
	}
}

func TestProjectLimitsAndCollisions(t *testing.T) {
	m, _ := setupProjects(t)
	ctx := context.Background()
	m.cfg.MaxContainers = 3
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "site-web", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose}); !errors.Is(err, ErrConflict) {
		t.Errorf("name collision with an existing container: %v", err)
	}
	m.cfg.MaxContainers = 2 // One existing container plus two in the project exceeds the limit.
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "other", Compose: simpleCompose}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "limit") {
		t.Errorf("limit: %v", err)
	}
}

func TestProjectAccountIsolation(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.Create(ctx, CreateRequest{Name: "bob"})
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	fr.calls = nil
	if ps, _ := m.ListProjects(ctx, "bob"); len(ps) != 0 {
		t.Errorf("bob can see another account's projects: %+v", ps)
	}
	if _, err := m.GetProject(ctx, "bob", "site"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	for _, act := range []string{"start", "stop", "restart"} {
		if err := m.ProjectAction(ctx, "bob", "site", act); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", act, err)
		}
	}
	if _, err := m.UpdateProject(ctx, "bob", "site", UpdateProjectRequest{Compose: simpleCompose}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update: %v", err)
	}
	if err := m.DeleteProject(ctx, "bob", "site", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete: %v", err)
	}
	if fr.anyCall("as:") != 0 {
		t.Errorf("no commands should have been run: %v", fr.calls)
	}
}

func TestProjectActions(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	fr.calls = nil
	if err := m.ProjectAction(ctx, "alice", "site", "start"); err != nil {
		t.Fatal(err)
	}
	if !fr.has("as:10000 systemctl --user start --no-block podhost-site-db.service podhost-site-web.service") {
		t.Errorf("%v", fr.calls)
	}
	if fr.anyCall("daemon-reload") != 1 {
		t.Errorf("expected one reload: %v", fr.calls)
	}
	fr.calls = nil
	m.ProjectAction(ctx, "alice", "site", "stop")
	if !fr.has("as:10000 systemctl --user stop podhost-site-db.service podhost-site-web.service") || fr.anyCall("daemon-reload") != 0 {
		t.Errorf("stop: %v", fr.calls)
	}
	if err := m.ProjectAction(ctx, "alice", "site", "rm -rf"); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown action: %v", err)
	}
	// A single service can be stopped or started, but not deleted outside the project.
	if err := m.ContainerAction(ctx, "alice", "site-web", "restart"); err != nil {
		t.Errorf("restart service: %v", err)
	}
	if err := m.DeleteContainer(ctx, "alice", "site-web", false); !errors.Is(err, ErrConflict) {
		t.Errorf("delete project service: %v", err)
	}
}

func TestUpdateProject(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	fr.calls = nil

	// Remove the db service and change the web image.
	updated := "services:\n  web:\n    image: nginx:1.27\n    volumes: ['./site:/usr/share/nginx/html']\n"
	p, err := m.UpdateProject(ctx, "alice", "site", UpdateProjectRequest{Compose: updated, Restart: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Containers) != 1 || p.Containers[0].Image != "docker.io/library/nginx:1.27" {
		t.Fatalf("%+v", p)
	}
	if _, ok := fr.units["podhost-site-db.container"]; ok {
		t.Error("definition for the removed service should be deleted")
	}
	if _, ok := fr.units["podhost-site-db.env"]; ok {
		t.Error("environment file for the removed service should be deleted")
	}
	if !strings.Contains(fr.units["podhost-site-web.container"], "nginx:1.27") || fr.units["docker-compose.yaml"] != updated {
		t.Error("new definition was not saved")
	}
	if !fr.has("as:10000 systemctl --user stop podhost-site-db.service") || !fr.has("as:10000 systemctl --user restart --no-block podhost-site-web.service") {
		t.Errorf("%v", fr.calls)
	}
	if list, _ := m.ListContainers(ctx, "alice"); len(list) != 1 || list[0].Name != "site-web" {
		t.Errorf("rejestr: %+v", list)
	}
}

func TestUpdateProjectFailureRestoresPreviousDefinition(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	before := fr.units["podhost-site-web.container"]
	fr.quadletRejects = true
	_, err := m.UpdateProject(ctx, "alice", "site", UpdateProjectRequest{Compose: "services:\n  web:\n    image: nginx:broken\n  extra:\n    image: x\n"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	fr.quadletRejects = false
	if fr.units["podhost-site-web.container"] != before {
		t.Errorf("previous definition was not restored:\n%s", fr.units["podhost-site-web.container"])
	}
	if _, ok := fr.units["podhost-site-extra.container"]; ok {
		t.Error("new service should have been removed")
	}
	if p, _ := m.GetProject(ctx, "alice", "site"); p.Compose != simpleCompose || len(p.Containers) != 2 {
		t.Errorf("project registry changed: %+v", p)
	}
	if fr.units["docker-compose.yaml"] != simpleCompose {
		t.Error("Compose file copy changed despite the error")
	}
}

func TestDeleteProject(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	fr.calls = nil
	if err := m.DeleteProject(ctx, "alice", "site", false); err != nil {
		t.Fatal(err)
	}
	for f := range fr.units {
		if strings.HasPrefix(f, "podhost-site") {
			t.Errorf("file remains: %s", f)
		}
	}
	if !fr.has("as:10000 systemctl --user stop podhost-site-db.service podhost-site-web.service") || !fr.has("as:10000 podman network rm --force podhost-site") {
		t.Errorf("%v", fr.calls)
	}
	if fr.has("as:10000 podman volume rm") || fr.anyCall("rm -rf") != 0 {
		t.Error("data should be kept without purge")
	}
	if ps, _ := m.ListProjects(ctx, "alice"); len(ps) != 0 {
		t.Error("project registry")
	}
	if cs, _ := m.ListContainers(ctx, "alice"); len(cs) != 0 {
		t.Error("container registry")
	}

	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	fr.calls = nil
	if err := m.DeleteProject(ctx, "alice", "site", true); err != nil {
		t.Fatal(err)
	}
	if !fr.has("as:10000 podman volume rm --force podhost-site-dbdata") || fr.anyCall(rmTreeScript) != 1 || !fr.has("as:10000 sh -c "+rmTreeScript+" sh podhost/site") {
		t.Errorf("purge: %v", fr.calls)
	}
}

func TestDeleteAccountRemovesProjectRegistry(t *testing.T) {
	m, _ := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	if err := m.Delete(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	if ps, err := m.projects.load("alice"); err != nil || len(ps) != 0 {
		t.Errorf("%+v %v", ps, err)
	}
}

func TestShellWorksForProjectService(t *testing.T) {
	if _, err := lookupBinary("podman"); err != nil {
		t.Skip("Podman is required")
	}
	m, _ := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose, Start: true})
	if _, err := m.GetContainer(ctx, "alice", "site-web"); err != nil {
		t.Fatal(err)
	}
	// With state "active", OpenShell attempts to start (spawn returns an error in this test).
	if _, _, err := m.OpenShell(ctx, "alice", "site-web", 80, 24); err == nil || !strings.Contains(err.Error(), "starting terminal") {
		t.Errorf("%v", err)
	}
}

func TestPurgeRemovesVolumesDroppedFromComposeByUpdate(t *testing.T) {
	m, fr := setupProjects(t)
	ctx := context.Background()
	m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: simpleCompose})
	// Updating removes the db service along with its dbdata volume declaration.
	if _, err := m.UpdateProject(ctx, "alice", "site", UpdateProjectRequest{Compose: "services:\n  web:\n    image: nginx\n"}); err != nil {
		t.Fatal(err)
	}
	p, _ := m.GetProject(ctx, "alice", "site")
	if len(p.Volumes) != 1 || p.Volumes[0] != "podhost-site-dbdata" {
		t.Fatalf("project should retain the removed service's volume: %v", p.Volumes)
	}
	fr.calls = nil
	if err := m.DeleteProject(ctx, "alice", "site", true); err != nil {
		t.Fatal(err)
	}
	if !fr.has("as:10000 podman volume rm --force podhost-site-dbdata") {
		t.Errorf("orphaned volume was not removed: %v", fr.calls)
	}
}
