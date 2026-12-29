package agent

import "net/http"

func (s *Server) listSharedVolumes(w http.ResponseWriter, r *http.Request) {
	volumes, err := s.mgr.ListSharedVolumes(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if volumes == nil {
		volumes = []SharedVolume{}
	}
	writeJSON(w, http.StatusOK, volumes)
}

func (s *Server) createSharedVolume(w http.ResponseWriter, r *http.Request) {
	var req CreateSharedVolumeRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	volume, err := s.mgr.CreateSharedVolume(detached(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, volume)
}

func (s *Server) deleteSharedVolume(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DeleteSharedVolume(detached(r), r.PathValue("name"), r.PathValue("v")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
