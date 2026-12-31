package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

var appTemplateSecretRe = regexp.MustCompile(`__PODHOST_SECRET_[A-Z0-9_]+__`)

func (s *Server) templatesPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.ListAppTemplates(r.Context(), sess.User)
	d := pageData{Title: "Application templates", AppTemplates: list}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
		s.render(w, errStatus(err), "templates", sess, d)
		return
	}
	s.render(w, http.StatusOK, "templates", sess, d)
}

func (s *Server) findAppTemplate(ctx context.Context, account, name string) (*agent.AppTemplate, error) {
	list, err := s.agent.ListAppTemplates(ctx, account)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, &APIError{Status: http.StatusNotFound, Message: "template not found"}
}

func (s *Server) templatePage(w http.ResponseWriter, r *http.Request, sess *Session) {
	item, err := s.findAppTemplate(r.Context(), sess.User, r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/templates", http.StatusSeeOther)
		return
	}
	form := templateForm(item)
	s.render(w, http.StatusOK, "template", sess, pageData{
		Title: "Template: " + item.Title, AppTemplate: item, Form: form,
	})
}

func templateForm(item *agent.AppTemplate) map[string]string {
	form := map[string]string{
		"template_name": item.Name, "title": item.Title, "description": item.Description,
		"compose": item.Compose, "start": "on",
	}
	if item.BuiltIn {
		form["template_name"] = item.Name + "-custom"
	}
	return form
}

func (s *Server) renderTemplateError(w http.ResponseWriter, r *http.Request, sess *Session, item *agent.AppTemplate, form map[string]string, err error) {
	s.render(w, errStatus(err), "template", sess, pageData{
		Title: "Template: " + item.Title, AppTemplate: item, Form: form,
		Flash: &flash{Kind: "err", Text: userMessage(err)},
	})
}

func (s *Server) templateCreate(w http.ResponseWriter, r *http.Request, sess *Session) {
	req := agent.SaveTemplateRequest{
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		Title:       strings.TrimSpace(r.PostFormValue("title")),
		Description: strings.TrimSpace(r.PostFormValue("description")),
		Compose:     r.PostFormValue("compose"),
	}
	item, err := s.agent.SaveAppTemplate(r.Context(), sess.User, req)
	if err != nil {
		list, listErr := s.agent.ListAppTemplates(r.Context(), sess.User)
		if listErr != nil {
			s.renderError(w, sess, http.StatusBadGateway, userMessage(listErr))
			return
		}
		s.render(w, errStatus(err), "templates", sess, pageData{
			Title: "Application templates", AppTemplates: list,
			Form:  map[string]string{"name": req.Name, "title": req.Title, "description": req.Description, "compose": req.Compose},
			Flash: &flash{Kind: "err", Text: userMessage(err)},
		})
		return
	}
	sess.setFlash("ok", "Saved custom template "+item.Title+".")
	http.Redirect(w, r, "/templates/"+url.PathEscape(item.Name), http.StatusSeeOther)
}

func (s *Server) templateAction(w http.ResponseWriter, r *http.Request, sess *Session) {
	item, err := s.findAppTemplate(r.Context(), sess.User, r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/templates", http.StatusSeeOther)
		return
	}
	form := map[string]string{
		"project_name":  strings.TrimSpace(r.PostFormValue("project_name")),
		"template_name": strings.TrimSpace(r.PostFormValue("template_name")),
		"title":         strings.TrimSpace(r.PostFormValue("title")),
		"description":   strings.TrimSpace(r.PostFormValue("description")),
		"compose":       r.PostFormValue("compose"),
	}
	if r.PostFormValue("start") == "on" {
		form["start"] = "on"
	}
	switch r.PostFormValue("action") {
	case "save":
		if !item.BuiltIn && form["template_name"] != item.Name {
			s.renderTemplateError(w, r, sess, item, form, &APIError{Status: http.StatusBadRequest, Message: "A custom template name cannot be changed."})
			return
		}
		if item.BuiltIn && form["template_name"] == "" {
			s.renderTemplateError(w, r, sess, item, form, &APIError{Status: http.StatusBadRequest, Message: "Enter a name for the custom copy."})
			return
		}
		saved, err := s.agent.SaveAppTemplate(r.Context(), sess.User, agent.SaveTemplateRequest{
			Name: form["template_name"], Title: form["title"], Description: form["description"], Compose: form["compose"],
		})
		if err != nil {
			s.renderTemplateError(w, r, sess, item, form, err)
			return
		}
		sess.setFlash("ok", "Saved custom template "+saved.Title+".")
		http.Redirect(w, r, "/templates/"+url.PathEscape(saved.Name), http.StatusSeeOther)
	case "deploy":
		compose, err := expandAppTemplateSecrets(form["compose"])
		if err != nil {
			s.renderTemplateError(w, r, sess, item, form, err)
			return
		}
		project, err := s.agent.CreateProject(r.Context(), sess.User, agent.CreateProjectRequest{
			Name: form["project_name"], Compose: compose, Start: form["start"] == "on",
		})
		if err != nil {
			s.renderTemplateError(w, r, sess, item, form, err)
			return
		}
		sess.setFlash("ok", fmt.Sprintf("Created project %s with %d services.", project.Name, len(project.Containers)))
		http.Redirect(w, r, "/projects/"+url.PathEscape(project.Name), http.StatusSeeOther)
	default:
		s.renderTemplateError(w, r, sess, item, form, &APIError{Status: http.StatusBadRequest, Message: "Unknown template action."})
	}
}

func expandAppTemplateSecrets(compose string) (string, error) {
	secrets := map[string]string{}
	var generationErr error
	expanded := appTemplateSecretRe.ReplaceAllStringFunc(compose, func(marker string) string {
		if value, ok := secrets[marker]; ok {
			return value
		}
		data := make([]byte, 32)
		if _, err := rand.Read(data); err != nil {
			generationErr = fmt.Errorf("generating application secrets: %w", err)
			return marker
		}
		value := hex.EncodeToString(data)
		secrets[marker] = value
		return value
	})
	if generationErr != nil {
		return "", generationErr
	}
	return expanded, nil
}

func (s *Server) templateDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if err := s.agent.DeleteAppTemplate(r.Context(), sess.User, name); err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("ok", "Deleted custom template.")
	}
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}
