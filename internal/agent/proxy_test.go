package agent

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicDomainValidation(t *testing.T) {
	for _, domain := range []string{"apps.example.test", "a-b.example.test"} {
		if !validPublicDomain(domain) {
			t.Errorf("valid domain rejected: %q", domain)
		}
	}
	for _, domain := range []string{"", "EXAMPLE.test", "*.example.test", "127.0.0.1", "bad..example.test", "-bad.example.test"} {
		if validPublicDomain(domain) {
			t.Errorf("invalid domain accepted: %q", domain)
		}
	}
}

func TestRenderProxyRoutes(t *testing.T) {
	entries := []PublicAccess{{Hostname: "web-u10000.apps.example.test", HostPort: 22000}}
	caddy := renderProxyRoutes(Config{ProxyType: "caddy", PublicDomain: "apps.example.test"}, entries)
	if !strings.Contains(string(caddy), "web-u10000.apps.example.test") ||
		!strings.Contains(string(caddy), "reverse_proxy 127.0.0.1:22000") ||
		!strings.Contains(string(caddy), "panel.apps.example.test") {
		t.Fatalf("Caddy routes missing application or panel route:\n%s", caddy)
	}
	nginx := renderProxyRoutes(Config{
		ProxyType: "nginx", PublicDomain: "apps.example.test",
		ProxyTLSCert: "/etc/podhost/proxy/fullchain.pem", ProxyTLSKey: "/etc/podhost/proxy/key.pem",
	}, entries)
	if !strings.Contains(string(nginx), "listen 443 ssl") ||
		!strings.Contains(string(nginx), "ssl_certificate /etc/podhost/proxy/fullchain.pem") ||
		!strings.Contains(string(nginx), "proxy_pass http://127.0.0.1:22000") {
		t.Fatalf("Nginx TLS routes were not rendered:\n%s", nginx)
	}
	apache := renderProxyRoutes(Config{
		ProxyType: "apache", PublicDomain: "apps.example.test",
		ProxyTLSCert: "/etc/podhost/proxy/fullchain.pem", ProxyTLSKey: "/etc/podhost/proxy/key.pem",
	}, entries)
	if !strings.Contains(string(apache), "SSLEngine on") ||
		!strings.Contains(string(apache), "ProxyPass / http://127.0.0.1:22000/") {
		t.Fatalf("Apache routes were not rendered:\n%s", apache)
	}
}

func TestPublicAccessUsesAutomaticLoopbackPort(t *testing.T) {
	m, fr := setupProjects(t)
	m.cfg.ProxyType = "caddy"
	m.cfg.PublicDomain = "apps.example.test"
	m.cfg.ProxyPortStart = 24000
	m.cfg.ProxyPortEnd = 24001
	m.cfg.ProxyMaxPerAccount = 1
	m.cfg.ProxyService = "caddy"
	m.cfg.ProxyRoutesFile = filepath.Join(m.cfg.StateDir, "routes.generated")
	ctx := context.Background()

	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	info, err := m.SetPublicAccess(ctx, "alice", "web", SetPublicAccessRequest{ContainerPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	if info.Public == nil || info.Public.Hostname != "web-u10000.apps.example.test" ||
		info.Public.HostPort != 24000 || info.Public.ContainerPort != 8080 || info.Public.Scheme != "https" {
		t.Fatalf("unexpected public access configuration: %+v", info.Public)
	}
	if unit := fr.units[unitFile("web")]; !strings.Contains(unit, "PublishPort=127.0.0.1:24000:8080/tcp") {
		t.Fatalf("backend was not bound to loopback:\n%s", unit)
	}
	routes, err := os.ReadFile(m.cfg.ProxyRoutesFile)
	if err != nil || !strings.Contains(string(routes), "web-u10000.apps.example.test") {
		t.Fatalf("reverse proxy route missing: %s (%v)", routes, err)
	}
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "api", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPublicAccess(ctx, "alice", "api", SetPublicAccessRequest{ContainerPort: 80}); !errors.Is(err, ErrConflict) {
		t.Fatalf("per-account endpoint limit was not enforced: %v", err)
	}
	if err := m.RemovePublicAccess(ctx, "alice", "web"); err != nil {
		t.Fatal(err)
	}
	routes, err = os.ReadFile(m.cfg.ProxyRoutesFile)
	if err != nil || strings.Contains(string(routes), "web-u10000.apps.example.test") {
		t.Fatalf("removed public route remains configured: %s (%v)", routes, err)
	}
}

func TestAssignedDomainRoutingAndRemovalGuard(t *testing.T) {
	m, _ := setupProjects(t)
	m.cfg.ProxyType = "caddy"
	m.cfg.PublicDomain = "apps.example.test"
	m.cfg.ProxyPortStart = 24000
	m.cfg.ProxyPortEnd = 24001
	m.cfg.ProxyService = "caddy"
	m.cfg.ProxyRoutesFile = filepath.Join(m.cfg.StateDir, "routes.generated")
	ctx := context.Background()

	if _, err := m.AssignDomain(ctx, "alice", AssignDomainRequest{Domain: "apps.example.test"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("default domain was assigned again: %v", err)
	}
	if _, err := m.AssignDomain(ctx, "alice", AssignDomainRequest{Domain: "customer.example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	info, err := m.SetPublicAccess(ctx, "alice", "web", SetPublicAccessRequest{
		ContainerPort: 8080, Domain: "customer.example.test", Subdomain: "portal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Public.Hostname != "portal.customer.example.test" || info.Public.Scheme != "https" {
		t.Fatalf("unexpected assigned-domain route: %+v", info.Public)
	}
	routes, err := os.ReadFile(m.cfg.ProxyRoutesFile)
	if err != nil || !strings.Contains(string(routes), "portal.customer.example.test") {
		t.Fatalf("assigned-domain route missing: %s (%v)", routes, err)
	}
	if err := m.RemoveDomain(ctx, "alice", "customer.example.test"); !errors.Is(err, ErrConflict) {
		t.Fatalf("domain in active use was removed: %v", err)
	}
	if err := m.RemovePublicAccess(ctx, "alice", "web"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveDomain(ctx, "alice", "customer.example.test"); err != nil {
		t.Fatal(err)
	}
}

func TestPublicAccessAgentRoutes(t *testing.T) {
	m, _ := setupProjects(t)
	m.cfg.ProxyType = "caddy"
	m.cfg.PublicDomain = "apps.example.test"
	m.cfg.ProxyPortStart = 24000
	m.cfg.ProxyPortEnd = 24001
	m.cfg.ProxyService = "caddy"
	m.cfg.ProxyRoutesFile = filepath.Join(m.cfg.StateDir, "routes.generated")
	if _, err := m.CreateContainer(context.Background(), "alice", CreateContainerRequest{Name: "web", Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	h := NewServer(m).routes()
	rec := do(t, h, http.MethodPut, "/v1/accounts/alice/containers/web/public", `{"container_port":8080}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hostname":"web-u10000.apps.example.test"`) {
		t.Fatalf("enable public access: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodDelete, "/v1/accounts/alice/containers/web/public", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("disable public access: %d %s", rec.Code, rec.Body)
	}
}

func TestDeletingProjectRemovesPublicRoutes(t *testing.T) {
	m, _ := setupProjects(t)
	m.cfg.ProxyType = "caddy"
	m.cfg.PublicDomain = "apps.example.test"
	m.cfg.ProxyPortStart = 24000
	m.cfg.ProxyPortEnd = 24001
	m.cfg.ProxyService = "caddy"
	m.cfg.ProxyRoutesFile = filepath.Join(m.cfg.StateDir, "routes.generated")
	ctx := context.Background()
	compose := "services:\n  web:\n    image: nginx\n"
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: compose}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPublicAccess(ctx, "alice", "site-web", SetPublicAccessRequest{ContainerPort: 80}); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteProject(ctx, "alice", "site", false); err != nil {
		t.Fatal(err)
	}
	routes, err := os.ReadFile(m.cfg.ProxyRoutesFile)
	if err != nil || strings.Contains(string(routes), "site-web-u10000.apps.example.test") {
		t.Fatalf("deleted project's route remains configured: %s (%v)", routes, err)
	}
}

func TestComposeUpdateRemovesDeletedServiceRoute(t *testing.T) {
	m, _ := setupProjects(t)
	m.cfg.ProxyType = "caddy"
	m.cfg.PublicDomain = "apps.example.test"
	m.cfg.ProxyPortStart = 24000
	m.cfg.ProxyPortEnd = 24001
	m.cfg.ProxyService = "caddy"
	m.cfg.ProxyRoutesFile = filepath.Join(m.cfg.StateDir, "routes.generated")
	ctx := context.Background()
	initial := "services:\n  web:\n    image: nginx\n  api:\n    image: nginx\n"
	if _, err := m.CreateProject(ctx, "alice", CreateProjectRequest{Name: "site", Compose: initial}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPublicAccess(ctx, "alice", "site-web", SetPublicAccessRequest{ContainerPort: 80}); err != nil {
		t.Fatal(err)
	}
	updated := "services:\n  api:\n    image: nginx\n"
	if _, err := m.UpdateProject(ctx, "alice", "site", UpdateProjectRequest{Compose: updated}); err != nil {
		t.Fatal(err)
	}
	routes, err := os.ReadFile(m.cfg.ProxyRoutesFile)
	if err != nil || strings.Contains(string(routes), "site-web-u10000.apps.example.test") {
		t.Fatalf("removed service route remains configured: %s (%v)", routes, err)
	}
}
