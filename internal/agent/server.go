package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"
)

// Server exposes the agent API. Access is limited to the configured UIDs (root
// and the panel user), verified with SO_PEERCRED; socket file permissions provide
// a second layer of protection.
type Server struct {
	mgr     *Manager
	allowed map[uint32]bool
	// authFailDelay slows failed sign-ins to make brute-force attacks and account enumeration harder.
	authFailDelay time.Duration
}

func NewServer(mgr *Manager, allowedUIDs ...uint32) *Server {
	s := &Server{mgr: mgr, allowed: map[uint32]bool{}, authFailDelay: 300 * time.Millisecond}
	for _, u := range allowedUIDs {
		s.allowed[u] = true
	}
	return s
}

// HTTPServer returns an http.Server ready to serve a Unix listener.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ConnContext:       connContext,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
	}
}

func (s *Server) Handler() http.Handler { return s.audit(s.authorize(s.routes())) }

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("POST /v1/auth", s.authenticate)
	mux.HandleFunc("GET /v1/accounts", s.listAccounts)
	mux.HandleFunc("POST /v1/accounts", s.createAccount)
	mux.HandleFunc("GET /v1/accounts/{name}", s.getAccount)
	mux.HandleFunc("POST /v1/accounts/{name}/adopt", s.adoptAccount)
	mux.HandleFunc("PUT /v1/accounts/{name}/limits", s.setLimits)
	mux.HandleFunc("PUT /v1/accounts/{name}/password", s.setPassword)
	mux.HandleFunc("GET /v1/accounts/{name}/domains", s.listDomains)
	mux.HandleFunc("POST /v1/accounts/{name}/domains", s.assignDomain)
	mux.HandleFunc("DELETE /v1/accounts/{name}/domains/{domain}", s.removeDomain)
	mux.HandleFunc("DELETE /v1/accounts/{name}", s.deleteAccount)

	mux.HandleFunc("GET /v1/accounts/{name}/containers", s.listContainers)
	mux.HandleFunc("POST /v1/accounts/{name}/containers", s.createContainer)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}", s.getContainer)
	mux.HandleFunc("PUT /v1/accounts/{name}/containers/{c}/public", s.setPublicAccess)
	mux.HandleFunc("DELETE /v1/accounts/{name}/containers/{c}/public", s.removePublicAccess)
	mux.HandleFunc("POST /v1/accounts/{name}/containers/{c}/{action}", s.containerAction)
	mux.HandleFunc("DELETE /v1/accounts/{name}/containers/{c}", s.deleteContainer)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}/logs", s.containerLogs)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}/shell", s.shell)

	mux.HandleFunc("GET /v1/accounts/{name}/shared-volumes", s.listSharedVolumes)
	mux.HandleFunc("POST /v1/accounts/{name}/shared-volumes", s.createSharedVolume)
	mux.HandleFunc("DELETE /v1/accounts/{name}/shared-volumes/{v}", s.deleteSharedVolume)

	mux.HandleFunc("GET /v1/accounts/{name}/projects", s.listProjects)
	mux.HandleFunc("POST /v1/accounts/{name}/projects", s.createProject)
	mux.HandleFunc("GET /v1/accounts/{name}/projects/{p}", s.getProject)
	mux.HandleFunc("PUT /v1/accounts/{name}/projects/{p}", s.updateProject)
	mux.HandleFunc("POST /v1/accounts/{name}/projects/{p}/{action}", s.projectAction)
	mux.HandleFunc("DELETE /v1/accounts/{name}/projects/{p}", s.deleteProject)

	mux.HandleFunc("GET /v1/accounts/{name}/app-templates", s.listAppTemplates)
	mux.HandleFunc("POST /v1/accounts/{name}/app-templates", s.saveAppTemplate)
	mux.HandleFunc("DELETE /v1/accounts/{name}/app-templates/{template}", s.deleteAppTemplate)
	return mux
}

func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := peerFromContext(r.Context())
		if !ok || !s.allowed[p.UID] {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController (and the WebSocket library) access Hijack/Flush.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// audit logs each mutating request and peer details to journald.
func (s *Server) audit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if r.Method == http.MethodGet {
			return
		}
		p, _ := peerFromContext(r.Context())
		log.Printf("audit: %s %s peer(uid=%d pid=%d) -> %d", r.Method, r.URL.Path, p.UID, p.PID, sw.status)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAuth):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication failed"})
	case errors.Is(err, ErrRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed attempts"})
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		// Details (including command stderr) go to the log, not to the client.
		log.Printf("internal error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

// decode reads JSON with a size limit and rejects unknown fields.
// When optional is true, an empty body represents the zero value.
func decode(w http.ResponseWriter, r *http.Request, v any, optional bool) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return invalidf("invalid JSON: %v", err)
	}
	return nil
}

// detached ensures mutating operations finish even if the client disconnects.
func detached(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

func (s *Server) listAccounts(w http.ResponseWriter, _ *http.Request) {
	list, err := s.mgr.List()
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []*Account{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	acc, err := s.mgr.Get(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) listDomains(w http.ResponseWriter, r *http.Request) {
	domains, err := s.mgr.ListDomains(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, domains)
}

func (s *Server) assignDomain(w http.ResponseWriter, r *http.Request) {
	var req AssignDomainRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	acc, err := s.mgr.AssignDomain(detached(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, acc)
}

func (s *Server) removeDomain(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RemoveDomain(detached(r), r.PathValue("name"), r.PathValue("domain")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	acc, err := s.mgr.Create(detached(r), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, acc)
}

func (s *Server) adoptAccount(w http.ResponseWriter, r *http.Request) {
	var req AdoptRequest
	if err := decode(w, r, &req, true); err != nil {
		s.fail(w, err)
		return
	}
	acc, err := s.mgr.Adopt(detached(r), r.PathValue("name"), req.Limits)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) setLimits(w http.ResponseWriter, r *http.Request) {
	var lim Limits
	if err := decode(w, r, &lim, false); err != nil {
		s.fail(w, err)
		return
	}
	acc, err := s.mgr.SetLimits(detached(r), r.PathValue("name"), lim)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge") == "true"
	if err := s.mgr.Delete(detached(r), r.PathValue("name"), purge); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type authRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// authenticate verifies a password at the panel's request. Passwords are never logged.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	id, err := s.mgr.Authenticate(r.Context(), req.Username, req.Password)
	if err != nil {
		if errors.Is(err, ErrAuth) {
			log.Printf("auth: failed sign-in user=%q", req.Username)
			select { // Apply a fixed delay after failure.
			case <-time.After(s.authFailDelay):
			case <-r.Context().Done():
			}
		}
		s.fail(w, err)
		return
	}
	log.Printf("auth: signed in user=%q role=%s", id.Name, id.Role)
	writeJSON(w, http.StatusOK, id)
}

func (s *Server) setPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.mgr.SetPassword(detached(r), r.PathValue("name"), req.Password); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
