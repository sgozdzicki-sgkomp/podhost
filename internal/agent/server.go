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

// Server wystawia API agenta. Dostęp mają tylko wskazane UID-y (root i użytkownik
// panelu), weryfikowane przez SO_PEERCRED – uprawnienia do pliku gniazda to druga warstwa.
type Server struct {
	mgr     *Manager
	allowed map[uint32]bool
	// authFailDelay spowalnia nieudane logowania (utrudnia brute force i enumerację kont).
	authFailDelay time.Duration
}

func NewServer(mgr *Manager, allowedUIDs ...uint32) *Server {
	s := &Server{mgr: mgr, allowed: map[uint32]bool{}, authFailDelay: 300 * time.Millisecond}
	for _, u := range allowedUIDs {
		s.allowed[u] = true
	}
	return s
}

// HTTPServer zwraca http.Server gotowy do Serve(unixListener).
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
	mux.HandleFunc("DELETE /v1/accounts/{name}", s.deleteAccount)

	mux.HandleFunc("GET /v1/accounts/{name}/containers", s.listContainers)
	mux.HandleFunc("POST /v1/accounts/{name}/containers", s.createContainer)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}", s.getContainer)
	mux.HandleFunc("POST /v1/accounts/{name}/containers/{c}/{action}", s.containerAction)
	mux.HandleFunc("DELETE /v1/accounts/{name}/containers/{c}", s.deleteContainer)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}/logs", s.containerLogs)
	mux.HandleFunc("GET /v1/accounts/{name}/containers/{c}/shell", s.shell)

	mux.HandleFunc("GET /v1/accounts/{name}/projects", s.listProjects)
	mux.HandleFunc("POST /v1/accounts/{name}/projects", s.createProject)
	mux.HandleFunc("GET /v1/accounts/{name}/projects/{p}", s.getProject)
	mux.HandleFunc("PUT /v1/accounts/{name}/projects/{p}", s.updateProject)
	mux.HandleFunc("POST /v1/accounts/{name}/projects/{p}/{action}", s.projectAction)
	mux.HandleFunc("DELETE /v1/accounts/{name}/projects/{p}", s.deleteProject)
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

// Unwrap pozwala http.ResponseController (i bibliotece WebSocket) dotrzeć do Hijack/Flush.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// audit loguje (do journald) każde żądanie modyfikujące wraz z danymi peera.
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
		// Szczegóły (stderr poleceń) tylko do logu, nie do klienta.
		log.Printf("błąd wewnętrzny: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

// decode czyta JSON z limitem 64 KiB i odrzuca nieznane pola.
// Gdy optional=true, pusty body oznacza wartość zerową.
func decode(w http.ResponseWriter, r *http.Request, v any, optional bool) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return invalidf("niepoprawny JSON: %v", err)
	}
	return nil
}

// detached: operacje modyfikujące muszą się dokończyć, nawet gdy klient się rozłączy.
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

// authenticate: weryfikacja hasła na żądanie panelu. Hasła nie są logowane.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	id, err := s.mgr.Authenticate(r.Context(), req.Username, req.Password)
	if err != nil {
		if errors.Is(err, ErrAuth) {
			log.Printf("auth: nieudane logowanie user=%q", req.Username)
			select { // stałe opóźnienie porażki
			case <-time.After(s.authFailDelay):
			case <-r.Context().Done():
			}
		}
		s.fail(w, err)
		return
	}
	log.Printf("auth: zalogowano user=%q role=%s", id.Name, id.Role)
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
