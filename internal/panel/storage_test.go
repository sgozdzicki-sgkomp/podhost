package panel

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

func TestSharedStorageManagement(t *testing.T) {
	e := newEnv(t)
	c := e.login("alice", "alice-haslo-123")
	tok := e.csrf(c)

	page := e.do("GET", "/storage", c, nil).Body.String()
	if !strings.Contains(page, "Shared storage") || !strings.Contains(page, "No shared storage yet") {
		t.Fatalf("storage page:\n%s", page)
	}
	rec := e.do("POST", "/storage", c, url.Values{"csrf": {tok}, "name": {"uploads"}})
	if rec.Code != http.StatusSeeOther || !e.a.called("create-shared-volume alice uploads") {
		t.Fatalf("create storage: %d %v", rec.Code, e.a.calls)
	}
	page = e.do("GET", "/storage", c, nil).Body.String()
	if !strings.Contains(page, "uploads") || !strings.Contains(page, "external: true") {
		t.Fatalf("shared storage was not listed with Compose usage:\n%s", page)
	}
	rec = e.do("POST", "/storage/uploads/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"wrong"}})
	if rec.Code != http.StatusSeeOther || !e.a.volumes["alice/uploads"] {
		t.Fatalf("storage deletion did not require confirmation: %d", rec.Code)
	}
	rec = e.do("POST", "/storage/uploads/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"uploads"}})
	if rec.Code != http.StatusSeeOther || e.a.volumes["alice/uploads"] || !e.a.called("delete-shared-volume alice uploads") {
		t.Fatalf("delete storage: %d %v", rec.Code, e.a.calls)
	}
}

func TestSharedStorageRequiresCustomerRoleAndCSRF(t *testing.T) {
	e := newEnv(t)
	admin := e.login("moon", "admin-haslo-123")
	if rec := e.do("GET", "/storage", admin, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("admin should not access customer storage: %d", rec.Code)
	}
	customer := e.login("alice", "alice-haslo-123")
	if rec := e.do("POST", "/storage", customer, url.Values{"name": {"uploads"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("storage create without CSRF should be forbidden: %d", rec.Code)
	}
}

func TestStandaloneContainerCanMountSharedStorage(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.a.volumes["alice/uploads"] = true
	rec := e.do("POST", "/containers", c, url.Values{
		"csrf": {tok}, "name": {"web2"}, "image": {"nginx"},
		"shared_volume": {"uploads"}, "shared_target": {"/srv/uploads"}, "shared_read_only": {"on"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create container with shared storage: %d\n%s", rec.Code, rec.Body)
	}
	if !e.a.called("create-container alice web2") || !e.a.called("mount-shared-volume alice web2 uploads /srv/uploads read-only=true") {
		t.Fatalf("shared mount was not passed to the agent: %v", e.a.calls)
	}
}

func TestStandaloneContainerSharedMountRequiresVolumeAndTarget(t *testing.T) {
	e, c, tok := customerEnv(t)
	rec := e.do("POST", "/containers", c, url.Values{
		"csrf": {tok}, "name": {"web2"}, "image": {"nginx"}, "shared_volume": {"uploads"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Select a shared volume") {
		t.Fatalf("incomplete shared mount should be rejected: %d\n%s", rec.Code, rec.Body)
	}
	if e.a.called("create-container alice web2") {
		t.Fatal("invalid shared mount reached the agent")
	}
}

func TestCustomerCanEnableAndDisablePublicAccess(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.a.containers["alice/web"] = &agent.ContainerInfo{
		Container: agent.Container{Name: "web", Image: "docker.io/library/nginx"},
	}
	rec := e.do("POST", "/containers/web/public", c, url.Values{
		"csrf": {tok}, "container_port": {"8080"},
	})
	if rec.Code != http.StatusSeeOther || !e.a.called("public-access alice web port=8080") {
		t.Fatalf("enable public access: %d %v", rec.Code, e.a.calls)
	}
	page := e.do("GET", "/containers/web", c, nil).Body.String()
	if !strings.Contains(page, "web-u10000.apps.example.test") {
		t.Fatalf("public URL was not shown:\n%s", page)
	}
	rec = e.do("POST", "/containers/web/public/delete", c, url.Values{"csrf": {tok}})
	if rec.Code != http.StatusSeeOther || !e.a.called("remove-public-access alice web") {
		t.Fatalf("disable public access: %d %v", rec.Code, e.a.calls)
	}
}
