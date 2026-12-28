package agent

import "net/http"

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	list, err := s.mgr.ListProjects(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.mgr.GetProject(r.Context(), r.PathValue("name"), r.PathValue("p"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req CreateProjectRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.mgr.CreateProject(detached(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	var req UpdateProjectRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.mgr.UpdateProject(detached(r), r.PathValue("name"), r.PathValue("p"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) projectAction(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.ProjectAction(detached(r), r.PathValue("name"), r.PathValue("p"), r.PathValue("action")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge_data") == "true"
	if err := s.mgr.DeleteProject(detached(r), r.PathValue("name"), r.PathValue("p"), purge); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
