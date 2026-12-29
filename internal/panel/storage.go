package panel

import (
	"net/http"
	"strings"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

func (s *Server) storagePage(w http.ResponseWriter, r *http.Request, sess *Session) {
	volumes, err := s.agent.ListSharedVolumes(r.Context(), sess.User)
	d := pageData{Title: "Shared storage", SharedVolumes: volumes, Form: map[string]string{}}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	s.render(w, http.StatusOK, "storage", sess, d)
}

func (s *Server) storageCreate(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	renderError := func(status int, message string) {
		volumes, err := s.agent.ListSharedVolumes(r.Context(), sess.User)
		if err != nil {
			status, message = http.StatusBadGateway, userMessage(err)
		}
		s.render(w, status, "storage", sess, pageData{
			Title: "Shared storage", SharedVolumes: volumes, Form: map[string]string{"name": name},
			Flash: &flash{Kind: "err", Text: message},
		})
	}
	if _, err := s.agent.CreateSharedVolume(r.Context(), sess.User, agent.CreateSharedVolumeRequest{Name: name}); err != nil {
		renderError(errStatus(err), userMessage(err))
		return
	}
	sess.setFlash("ok", "Created shared storage "+name+".")
	http.Redirect(w, r, "/storage", http.StatusSeeOther)
}

func (s *Server) storageDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if r.PostFormValue("confirm_name") != name {
		sess.setFlash("err", "To delete shared storage, enter its name in the confirmation field.")
		http.Redirect(w, r, "/storage", http.StatusSeeOther)
		return
	}
	if err := s.agent.DeleteSharedVolume(r.Context(), sess.User, name); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/storage", http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Deleted shared storage "+name+".")
	http.Redirect(w, r, "/storage", http.StatusSeeOther)
}
