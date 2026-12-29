package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// Compose projects. As with containers, the account always comes from the session.

func (s *Server) projectsPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.ListProjects(r.Context(), sess.User)
	d := pageData{Title: "Projects", Projects: list, Form: map[string]string{"start": "on"}}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	s.render(w, http.StatusOK, "projects", sess, d)
}

func errStatus(err error) int {
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusBadRequest || ae.Status == http.StatusNotFound || ae.Status == http.StatusConflict) {
		return ae.Status
	}
	return http.StatusBadGateway
}

func (s *Server) projectCreate(w http.ResponseWriter, r *http.Request, sess *Session) {
	form := map[string]string{
		"name":    strings.TrimSpace(r.PostFormValue("name")),
		"compose": r.PostFormValue("compose"),
	}
	if r.PostFormValue("start") == "on" {
		form["start"] = "on"
	}
	p, err := s.agent.CreateProject(r.Context(), sess.User, agent.CreateProjectRequest{
		Name: form["name"], Compose: form["compose"], Start: form["start"] == "on",
	})
	if err != nil {
		list, _ := s.agent.ListProjects(r.Context(), sess.User)
		s.render(w, errStatus(err), "projects", sess, pageData{
			Title: "Projects", Projects: list, Form: form, Flash: &flash{Kind: "err", Text: userMessage(err)},
		})
		return
	}
	msg := fmt.Sprintf("Created project %s (%d services).", p.Name, len(p.Containers))
	if form["start"] == "on" {
		msg += " Startup may take a while while images download."
	}
	if len(p.Warnings) > 0 {
		msg += "\nWarnings:\n- " + strings.Join(p.Warnings, "\n- ")
	}
	sess.setFlash("ok", msg)
	http.Redirect(w, r, "/projects/"+url.PathEscape(p.Name), http.StatusSeeOther)
}

func (s *Server) projectPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	p, err := s.agent.GetProject(r.Context(), sess.User, r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/projects", http.StatusSeeOther)
		return
	}
	d := pageData{Title: "Project " + p.Name, Project: p, Form: map[string]string{"compose": p.Compose}}
	for _, c := range p.Containers {
		if c.State == "activating" || c.State == "deactivating" {
			d.Refresh = true
		}
	}
	s.render(w, http.StatusOK, "project", sess, d)
}

func (s *Server) projectUpdate(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	compose := r.PostFormValue("compose")
	p, err := s.agent.UpdateProject(r.Context(), sess.User, name, agent.UpdateProjectRequest{
		Compose: compose, Restart: r.PostFormValue("restart") == "on",
	})
	if err != nil {
		// Re-render the editor with the submitted content and errors so changes are not lost.
		cur, gerr := s.agent.GetProject(r.Context(), sess.User, name)
		if gerr != nil {
			sess.setFlash("err", userMessage(err))
			http.Redirect(w, r, "/projects", http.StatusSeeOther)
			return
		}
		s.render(w, errStatus(err), "project", sess, pageData{
			Title: "Project " + name, Project: cur, Form: map[string]string{"compose": compose},
			Flash: &flash{Kind: "err", Text: userMessage(err)},
		})
		return
	}
	msg := "Saved the Compose file."
	if r.PostFormValue("restart") != "on" {
		msg += " Changes will take effect after the project is restarted."
	}
	if len(p.Warnings) > 0 {
		msg += "\nWarnings:\n- " + strings.Join(p.Warnings, "\n- ")
	}
	sess.setFlash("ok", msg)
	http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) projectAction(action, okMsg string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, sess *Session) {
		name := r.PathValue("name")
		if err := s.agent.ProjectAction(r.Context(), sess.User, name, action); err != nil {
			sess.setFlash("err", userMessage(err))
		} else {
			sess.setFlash("ok", okMsg)
		}
		http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
	}
}

func (s *Server) projectDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if r.PostFormValue("confirm_name") != name {
		sess.setFlash("err", "To delete the project, enter its name in the confirmation field.")
		http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	if err := s.agent.DeleteProject(r.Context(), sess.User, name, r.PostFormValue("purge_data") == "on"); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Deleted project "+name+".")
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}
