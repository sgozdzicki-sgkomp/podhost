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

	// lista tylko własnych projektów
	if body := e.do("GET", "/projects", c, nil).Body.String(); !strings.Contains(body, "blog") || strings.Contains(body, "secretproj") {
		t.Errorf("lista projektów:\n%s", body)
	}
	// cudzy projekt: przekierowanie, bez wycieku treści
	if rec := e.do("GET", "/projects/secretproj", c, nil); rec.Code != 303 || strings.Contains(rec.Body.String(), "services: {}") {
		t.Errorf("cudzy projekt: %d", rec.Code)
	}
	// akcje zawsze na koncie z sesji, nawet gdy żądanie podaje inne
	e.do("POST", "/projects/blog/restart", c, url.Values{"csrf": {tok}, "account": {"bob"}, "name": {"secretproj"}})
	if !e.a.called("project-restart alice blog") || e.a.called("project-restart bob") {
		t.Errorf("%v", e.a.calls)
	}
	// plik compose jest escapowany w edytorze
	body := e.do("GET", "/projects/blog", c, nil).Body.String()
	if strings.Contains(body, "</textarea><script>") || !strings.Contains(body, "&lt;/textarea&gt;&lt;script&gt;") {
		t.Errorf("brak escapowania pliku compose:\n%s", body)
	}
	// CSRF na wszystkich akcjach modyfikujących
	e.a.calls = nil
	for _, p := range []string{"/projects", "/projects/blog", "/projects/blog/start", "/projects/blog/stop", "/projects/blog/restart", "/projects/blog/delete"} {
		if rec := e.do("POST", p, c, url.Values{"name": {"x"}, "compose": {"services: {}"}, "confirm_name": {"blog"}}); rec.Code != 403 {
			t.Errorf("POST %s bez csrf: %d", p, rec.Code)
		}
	}
	if len(e.a.calls) != 0 {
		t.Errorf("agent nie powinien być wołany bez csrf: %v", e.a.calls)
	}
}
