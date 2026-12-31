package agent

import "net/http"

func (s *Server) listAppTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.mgr.ListTemplates(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) saveAppTemplate(w http.ResponseWriter, r *http.Request) {
	var req SaveTemplateRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.mgr.SaveTemplate(detached(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) deleteAppTemplate(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DeleteTemplate(detached(r), r.PathValue("name"), r.PathValue("template")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
