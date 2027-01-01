package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestBuiltInAppTemplatesAreValidCompose(t *testing.T) {
	for _, item := range builtinAppTemplates {
		t.Run(item.Name, func(t *testing.T) {
			template, err := builtinTemplate(item.Name)
			if err != nil {
				t.Fatal(err)
			}
			if !template.BuiltIn || template.Compose == "" {
				t.Fatalf("incomplete built-in template: %+v", template)
			}
			if _, err := ParseCompose("test", []byte(template.Compose)); err != nil {
				t.Fatalf("invalid Compose template: %v", err)
			}
			if !strings.Contains(template.Compose, "# Example shared volume:") ||
				!strings.Contains(template.Compose, "#       external: true") {
				t.Fatal("missing account-shared storage example")
			}
		})
	}
}

func TestJoomlaTemplateIncludesRequiredSetupVariables(t *testing.T) {
	template, err := builtinTemplate("joomla")
	if err != nil {
		t.Fatal(err)
	}
	compose, err := ParseCompose("test", []byte(template.Compose))
	if err != nil {
		t.Fatal(err)
	}
	for _, container := range compose.Containers {
		if container.Service != "joomla" {
			continue
		}
		for key, want := range map[string]string{
			"JOOMLA_SITE_NAME":  "My Joomla Site",
			"JOOMLA_ADMIN_USER": "Joomla Administrator",
		} {
			if got := container.Env[key]; got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		return
	}
	t.Fatal("Joomla service is missing")
}

func TestCustomAppTemplatesAreAccountScoped(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice"}); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Create(context.Background(), CreateRequest{Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	req := SaveTemplateRequest{
		Name: "my-stack", Title: "My stack",
		Compose: "services:\n  web:\n    image: nginx:alpine\n",
	}
	if _, err := m.SaveTemplate(context.Background(), "alice", req); err != nil {
		t.Fatal(err)
	}
	alice, err := m.ListTemplates(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := m.ListTemplates(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(alice) != len(builtinAppTemplates)+1 {
		t.Fatalf("alice template count = %d", len(alice))
	}
	if len(bob) != len(builtinAppTemplates) {
		t.Fatalf("bob saw another account's custom template: count = %d", len(bob))
	}
	if err := m.DeleteTemplate(context.Background(), "bob", "my-stack"); err == nil {
		t.Fatal("another account deleted the custom template")
	}
	if err := m.DeleteTemplate(context.Background(), "alice", "my-stack"); err != nil {
		t.Fatal(err)
	}
}

func TestAppTemplateAgentEndpoints(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.Create(context.Background(), CreateRequest{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	h := NewServer(m).routes()
	rec := do(t, h, http.MethodGet, "/v1/accounts/alice/app-templates", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"built_in":true`) {
		t.Fatalf("list templates: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodPost, "/v1/accounts/alice/app-templates",
		`{"name":"my-stack","title":"My stack","compose":"services:\n  web:\n    image: nginx:alpine\n"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"my-stack"`) {
		t.Fatalf("save template: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodDelete, "/v1/accounts/alice/app-templates/my-stack", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete template: %d %s", rec.Code, rec.Body)
	}
}
