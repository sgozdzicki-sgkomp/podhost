package panel

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

func TestProjectIsolationEscapingAndCSRF(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.a.projects["alice/blog"] = &agent.ProjectInfo{
		Project: agent.Project{Name: "blog", Compose: "</textarea><script>alert(1)</script>", Services: []string{"blog-web"}},
	}
	e.a.projects["bob/secretproj"] = &agent.ProjectInfo{Project: agent.Project{Name: "secretproj", Compose: "services: {}"}}

	// List only the customer's own projects.
	if body := e.do("GET", "/projects", c, nil).Body.String(); !strings.Contains(body, "blog") || strings.Contains(body, "secretproj") {
		t.Errorf("project list:\n%s", body)
	}
	// Another customer's project: redirect without leaking its contents.
	if rec := e.do("GET", "/projects/secretproj", c, nil); rec.Code != 303 || strings.Contains(rec.Body.String(), "services: {}") {
		t.Errorf("another account's project: %d", rec.Code)
	}
	// Actions always use the account from the session, even if the request specifies another.
	e.do("POST", "/projects/blog/restart", c, url.Values{"csrf": {tok}, "account": {"bob"}, "name": {"secretproj"}})
	if !e.a.called("project-restart alice blog") || e.a.called("project-restart bob") {
		t.Errorf("%v", e.a.calls)
	}
	// The Compose file is escaped in the editor.
	body := e.do("GET", "/projects/blog", c, nil).Body.String()
	if strings.Contains(body, "</textarea><script>") || !strings.Contains(body, "&lt;/textarea&gt;&lt;script&gt;") {
		t.Errorf("Compose file was not escaped:\n%s", body)
	}
	// Require CSRF tokens for every mutating action.
	e.a.calls = nil
	for _, p := range []string{"/projects", "/projects/blog", "/projects/blog/start", "/projects/blog/stop", "/projects/blog/restart", "/projects/blog/delete"} {
		if rec := e.do("POST", p, c, url.Values{"name": {"x"}, "compose": {"services: {}"}, "confirm_name": {"blog"}}); rec.Code != 403 {
			t.Errorf("POST %s without CSRF: %d", p, rec.Code)
		}
	}
	if len(e.a.calls) != 0 {
		t.Errorf("agent should not be called without CSRF: %v", e.a.calls)
	}
}
