package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// Projekty compose. Tak jak przy kontenerach, konto zawsze pochodzi z sesji.

func (s *Server) projectsPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.ListProjects(r.Context(), sess.User)
	d := pageData{Title: "Projekty", Projects: list, Form: map[string]string{"start": "on"}}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	s.render(w, http.StatusOK, "projects", sess, d)
}

func errStatus(err error) int {
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusBadRequest || ae.Status == http.StatusConflict) {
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
			Title: "Projekty", Projects: list, Form: form, Flash: &flash{Kind: "err", Text: userMessage(err)},
		})
		return
	}
	msg := fmt.Sprintf("Utworzono projekt %s (%d usług).", p.Name, len(p.Containers))
	if form["start"] == "on" {
		msg += " Uruchamianie może potrwać (pobieranie obrazów)."
	}
	if len(p.Warnings) > 0 {
		msg += "\nOstrzeżenia:\n- " + strings.Join(p.Warnings, "\n- ")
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
	d := pageData{Title: "Projekt " + p.Name, Project: p, Form: map[string]string{"compose": p.Compose}}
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
		// pokaż edytor z wpisaną treścią i błędami, bez utraty zmian
		cur, gerr := s.agent.GetProject(r.Context(), sess.User, name)
		if gerr != nil {
			sess.setFlash("err", userMessage(err))
			http.Redirect(w, r, "/projects", http.StatusSeeOther)
			return
		}
		s.render(w, errStatus(err), "project", sess, pageData{
			Title: "Projekt " + name, Project: cur, Form: map[string]string{"compose": compose},
			Flash: &flash{Kind: "err", Text: userMessage(err)},
		})
		return
	}
	msg := "Zapisano plik compose."
	if r.PostFormValue("restart") != "on" {
		msg += " Zmiany zadziałają po restarcie projektu."
	}
	if len(p.Warnings) > 0 {
		msg += "\nOstrzeżenia:\n- " + strings.Join(p.Warnings, "\n- ")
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
		sess.setFlash("err", "Aby usunąć projekt, wpisz jego nazwę w polu potwierdzenia.")
		http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	if err := s.agent.DeleteProject(r.Context(), sess.User, name, r.PostFormValue("purge_data") == "on"); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/projects/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Usunięto projekt "+name+".")
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}
