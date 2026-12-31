package panel

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
	"github.com/sgozdzicki-sgkomp/podhost/internal/ratelimit"
)

//go:embed templates/*.html static/*
var assets embed.FS

const cookieName = "podhost_session"

type Config struct {
	SessionIdle   time.Duration // Session idle timeout.
	SessionMax    time.Duration // Absolute session lifetime.
	SecureCookies string        // "auto" (Secure za HTTPS/proxy), "true", "false"
	TrustProxy    bool          // Trust X-Forwarded-For/-Proto (only behind your own reverse proxy).
	Version       string
}

func DefaultConfig() Config {
	return Config{SessionIdle: 2 * time.Hour, SessionMax: 12 * time.Hour, SecureCookies: "auto"}
}

type Server struct {
	cfg        Config
	agent      Agent
	sessions   *sessions
	loginLimit *ratelimit.Limiter
	pages      map[string]*template.Template
	static     http.Handler

	shellCheckEvery time.Duration // How often to check sessions for open terminals.
}

func NewServer(cfg Config, a Agent) (*Server, error) {
	s := &Server{
		cfg:        cfg,
		agent:      a,
		sessions:   newSessions(cfg.SessionIdle, cfg.SessionMax),
		loginLimit: ratelimit.New(10, 10*time.Minute), // Per-IP limit; per-user limit is enforced by the agent.
		pages:      map[string]*template.Template{},

		shellCheckEvery: 15 * time.Second,
	}
	funcs := template.FuncMap{
		"limits":     limitsText,
		"stateLabel": stateLabel,
		"stateClass": stateClass,
		"cmdText":    commandText,
		"date":       func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	}
	for _, p := range []string{"login", "accounts", "account", "me", "error", "containers", "container", "shell", "projects", "project", "storage", "templates", "template"} {
		t, err := template.New(p).Funcs(funcs).ParseFS(assets, "templates/base.html", "templates/compose_help.html", "templates/"+p+".html")
		if err != nil {
			return nil, err
		}
		s.pages[p] = t
	}
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	s.static = http.StripPrefix("/static/", http.FileServerFS(sub))
	return s, nil
}

// StartGC periodically removes expired sessions until ctx is cancelled.
func (s *Server) StartGC(ctx context.Context) {
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.sessions.gc()
			}
		}
	}()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.Handle("GET /static/", s.static)

	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.authed("", s.logout))

	mux.HandleFunc("GET /accounts", s.authed(agent.RoleAdmin, s.accountsPage))
	mux.HandleFunc("POST /accounts", s.authed(agent.RoleAdmin, s.accountCreate))
	mux.HandleFunc("POST /accounts/adopt", s.authed(agent.RoleAdmin, s.accountAdopt))
	mux.HandleFunc("GET /accounts/{name}", s.authed(agent.RoleAdmin, s.accountPage))
	mux.HandleFunc("POST /accounts/{name}/limits", s.authed(agent.RoleAdmin, s.accountLimits))
	mux.HandleFunc("POST /accounts/{name}/password", s.authed(agent.RoleAdmin, s.accountPassword))
	mux.HandleFunc("POST /accounts/{name}/domains", s.authed(agent.RoleAdmin, s.accountDomainAssign))
	mux.HandleFunc("POST /accounts/{name}/domains/{domain}/delete", s.authed(agent.RoleAdmin, s.accountDomainRemove))
	mux.HandleFunc("POST /accounts/{name}/delete", s.authed(agent.RoleAdmin, s.accountDelete))

	mux.HandleFunc("GET /containers", s.authed(agent.RoleCustomer, s.containersPage))
	mux.HandleFunc("POST /containers", s.authed(agent.RoleCustomer, s.containerCreate))
	mux.HandleFunc("GET /containers/{name}", s.authed(agent.RoleCustomer, s.containerPage))
	mux.HandleFunc("POST /containers/{name}/start", s.authed(agent.RoleCustomer, s.containerAction("start", "Starting container…")))
	mux.HandleFunc("POST /containers/{name}/stop", s.authed(agent.RoleCustomer, s.containerAction("stop", "Container stopped.")))
	mux.HandleFunc("POST /containers/{name}/restart", s.authed(agent.RoleCustomer, s.containerAction("restart", "Restarting container…")))
	mux.HandleFunc("POST /containers/{name}/delete", s.authed(agent.RoleCustomer, s.containerDelete))
	mux.HandleFunc("POST /containers/{name}/public", s.authed(agent.RoleCustomer, s.containerPublic))
	mux.HandleFunc("POST /containers/{name}/public/delete", s.authed(agent.RoleCustomer, s.containerPublicDelete))
	mux.HandleFunc("GET /containers/{name}/shell", s.authed(agent.RoleCustomer, s.shellPage))
	mux.HandleFunc("GET /containers/{name}/shell/ws", s.authed(agent.RoleCustomer, s.shellWS))

	mux.HandleFunc("GET /storage", s.authed(agent.RoleCustomer, s.storagePage))
	mux.HandleFunc("POST /storage", s.authed(agent.RoleCustomer, s.storageCreate))
	mux.HandleFunc("POST /storage/{name}/delete", s.authed(agent.RoleCustomer, s.storageDelete))

	mux.HandleFunc("GET /templates", s.authed(agent.RoleCustomer, s.templatesPage))
	mux.HandleFunc("POST /templates", s.authed(agent.RoleCustomer, s.templateCreate))
	mux.HandleFunc("GET /templates/{name}", s.authed(agent.RoleCustomer, s.templatePage))
	mux.HandleFunc("POST /templates/{name}", s.authed(agent.RoleCustomer, s.templateAction))
	mux.HandleFunc("POST /templates/{name}/delete", s.authed(agent.RoleCustomer, s.templateDelete))

	mux.HandleFunc("GET /projects", s.authed(agent.RoleCustomer, s.projectsPage))
	mux.HandleFunc("POST /projects", s.authed(agent.RoleCustomer, s.projectCreate))
	mux.HandleFunc("GET /projects/{name}", s.authed(agent.RoleCustomer, s.projectPage))
	mux.HandleFunc("POST /projects/{name}", s.authed(agent.RoleCustomer, s.projectUpdate))
	mux.HandleFunc("POST /projects/{name}/start", s.authed(agent.RoleCustomer, s.projectAction("start", "Starting project…")))
	mux.HandleFunc("POST /projects/{name}/stop", s.authed(agent.RoleCustomer, s.projectAction("stop", "Project stopped.")))
	mux.HandleFunc("POST /projects/{name}/restart", s.authed(agent.RoleCustomer, s.projectAction("restart", "Restarting project…")))
	mux.HandleFunc("POST /projects/{name}/delete", s.authed(agent.RoleCustomer, s.projectDelete))

	mux.HandleFunc("GET /me", s.authed(agent.RoleCustomer, s.mePage))
	mux.HandleFunc("POST /me/password", s.authed(agent.RoleCustomer, s.mePassword))

	return s.secure(mux)
}

// ---------- middleware ----------

func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !sameOrigin(r) {
				http.Error(w, "forbidden (cross-origin)", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects mutating requests originating from another site.
func sameOrigin(r *http.Request) bool {
	if sf := r.Header.Get("Sec-Fetch-Site"); sf != "" && sf != "same-origin" && sf != "none" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		return err == nil && u.Host == r.Host
	}
	return true
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, sess *Session)

// authed requires a session (and a role, when specified) and a CSRF token for mutating requests.
func (s *Server) authed(role string, h handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := s.currentSession(r)
		if sess == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if role != "" && sess.Role != role {
			s.renderError(w, sess, http.StatusForbidden, "You do not have permission to view this page.")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			got := r.PostFormValue("csrf")
			if subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) != 1 {
				s.renderError(w, sess, http.StatusForbidden, "Invalid form token (CSRF). Refresh the page and try again.")
				return
			}
		}
		h(w, r, sess)
	}
}

func (s *Server) currentSession(r *http.Request) *Session {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	return s.sessions.get(c.Value)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			return strings.TrimSpace(first)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) cookieSecure(r *http.Request) bool {
	switch s.cfg.SecureCookies {
	case "true":
		return true
	case "false":
		return false
	}
	return r.TLS != nil || (s.cfg.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https")
}

// ---------- Sign-in views ----------

type pageData struct {
	Title     string
	User      string
	Role      string
	RoleLabel string
	CSRF      string
	Flash     *flash
	Version   string
	AgentOK   bool

	Accounts []*agent.Account
	Account  *agent.Account
	Username string // Username field value after a failed sign-in.

	Projects      []agent.ProjectInfo
	Project       *agent.ProjectInfo
	Containers    []agent.ContainerInfo
	Container     *agent.ContainerInfo
	SharedVolumes []agent.SharedVolume
	Domains       []agent.DomainInfo
	AppTemplates  []agent.AppTemplate
	AppTemplate   *agent.AppTemplate
	Logs          *agent.ContainerLogs
	Refresh       bool              // Refresh the page while a container is starting or stopping.
	Form          map[string]string // Form values to retain after validation errors.
}

func (s *Server) render(w http.ResponseWriter, status int, page string, sess *Session, d pageData) {
	d.Version = s.cfg.Version
	if sess != nil {
		d.User, d.Role, d.CSRF = sess.User, sess.Role, sess.CSRF
		d.RoleLabel = map[string]string{agent.RoleAdmin: "administrator", agent.RoleCustomer: "customer"}[sess.Role]
		if d.Flash == nil {
			d.Flash = sess.takeFlash()
		}
	}
	// Render to a buffer so template errors return 500 instead of a truncated page with status 200.
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "base", d); err != nil {
		log.Printf("render %s: %v", page, err)
		http.Error(w, "Page rendering error.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) renderError(w http.ResponseWriter, sess *Session, status int, msg string) {
	s.render(w, status, "error", sess, pageData{Title: "Error", Flash: &flash{Kind: "err", Text: msg}})
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	sess := s.currentSession(r)
	switch {
	case sess == nil:
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	case sess.Role == agent.RoleAdmin:
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/containers", http.StatusSeeOther)
	}
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.currentSession(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "login", nil, pageData{Title: "Sign in"})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	ip := s.clientIP(r)
	fail := func(status int, msg string) {
		s.render(w, status, "login", nil, pageData{Title: "Sign in", Username: username, Flash: &flash{Kind: "err", Text: msg}})
	}

	if s.loginLimit.Blocked(ip) {
		fail(http.StatusTooManyRequests, "Too many failed attempts. Please try again in a few minutes.")
		return
	}
	id, err := s.agent.Authenticate(r.Context(), username, password)
	var ae *APIError
	switch {
	case err == nil:
	case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized:
		s.loginLimit.Fail(ip)
		fail(http.StatusUnauthorized, "Invalid username or password.")
		return
	case errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests:
		fail(http.StatusTooManyRequests, "Too many failed attempts for this account. Please try again in a few minutes.")
		return
	default:
		log.Printf("sign-in: agent error: %v", err)
		fail(http.StatusBadGateway, "Authentication service is unavailable. Check podhost-agent.")
		return
	}

	s.loginLimit.Reset(ip)
	token, _ := s.sessions.create(id.Name, id.Role) // Issue a new token for every sign-in.
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.cookieSecure(r), MaxAge: int(s.cfg.SessionMax.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ *Session) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.sessions.delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.cookieSecure(r)})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---------- Administrator views ----------

func (s *Server) accountsPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.List(r.Context())
	d := pageData{Title: "Accounts", Accounts: list, AgentOK: err == nil}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	s.render(w, http.StatusOK, "accounts", sess, d)
}

func (s *Server) accountPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	acc, err := s.agent.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "account", sess, pageData{Title: "Account " + acc.Name, Account: acc})
}

func parseLimits(r *http.Request) (agent.Limits, error) {
	l := agent.Limits{
		MemoryMax: strings.TrimSpace(r.PostFormValue("memory_max")),
		CPUQuota:  strings.TrimSpace(r.PostFormValue("cpu_quota")),
		TasksMax:  strings.TrimSpace(r.PostFormValue("tasks_max")),
	}
	if v := strings.TrimSpace(r.PostFormValue("io_weight")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return l, errors.New("I/O weight must be a number (1–10000).")
		}
		l.IOWeight = n
	}
	return l, nil
}

func (s *Server) accountCreate(w http.ResponseWriter, r *http.Request, sess *Session) {
	lim, err := parseLimits(r)
	if err != nil {
		sess.setFlash("err", err.Error())
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		return
	}
	acc, err := s.agent.Create(r.Context(), agent.CreateRequest{
		Name:     strings.TrimSpace(r.PostFormValue("name")),
		Password: r.PostFormValue("password"),
		Limits:   lim,
	})
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", fmt.Sprintf("Created account %s (UID %d).", acc.Name, acc.UID))
	http.Redirect(w, r, "/accounts/"+url.PathEscape(acc.Name), http.StatusSeeOther)
}

func (s *Server) accountAdopt(w http.ResponseWriter, r *http.Request, sess *Session) {
	lim, err := parseLimits(r)
	if err == nil {
		var acc *agent.Account
		if acc, err = s.agent.Adopt(r.Context(), strings.TrimSpace(r.PostFormValue("name")), lim); err == nil {
			sess.setFlash("ok", fmt.Sprintf("Adopted account %s (UID %d).", acc.Name, acc.UID))
			http.Redirect(w, r, "/accounts/"+url.PathEscape(acc.Name), http.StatusSeeOther)
			return
		}
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("err", err.Error())
	}
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

func (s *Server) accountLimits(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if lim, err := parseLimits(r); err != nil {
		sess.setFlash("err", err.Error()) // Form validation error, not an agent error.
	} else if _, err := s.agent.SetLimits(r.Context(), name, lim); err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("ok", "Limits saved.")
	}
	http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) accountPassword(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	pw := r.PostFormValue("password")
	switch {
	case pw != r.PostFormValue("password2"):
		sess.setFlash("err", "Passwords do not match.")
	default:
		if err := s.agent.SetPassword(r.Context(), name, pw); err != nil {
			sess.setFlash("err", userMessage(err))
		} else {
			sess.setFlash("ok", "Password changed.")
		}
	}
	http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) accountDomainAssign(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	_, err := s.agent.AssignDomain(r.Context(), name, agent.AssignDomainRequest{
		Domain:  strings.TrimSpace(r.PostFormValue("domain")),
		TLSCert: strings.TrimSpace(r.PostFormValue("tls_cert")),
		TLSKey:  strings.TrimSpace(r.PostFormValue("tls_key")),
	})
	if err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("ok", "Domain assigned to account.")
	}
	http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) accountDomainRemove(w http.ResponseWriter, r *http.Request, sess *Session) {
	name, domain := r.PathValue("name"), r.PathValue("domain")
	if err := s.agent.RemoveDomain(r.Context(), name, domain); err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("ok", "Domain removed from account.")
	}
	http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) accountDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if r.PostFormValue("confirm_name") != name {
		sess.setFlash("err", "To delete the account, enter its name in the confirmation field.")
		http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	if err := s.agent.Delete(r.Context(), name, r.PostFormValue("purge") == "on"); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/accounts/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Deleted account "+name+".")
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

// ---------- Customer views ----------
// Customers can only see their own account: its name comes from the session, never the request.

func (s *Server) mePage(w http.ResponseWriter, r *http.Request, sess *Session) {
	acc, err := s.agent.Get(r.Context(), sess.User)
	d := pageData{Title: "My account", Account: acc}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	s.render(w, http.StatusOK, "me", sess, d)
}

func (s *Server) mePassword(w http.ResponseWriter, r *http.Request, sess *Session) {
	cur, pw := r.PostFormValue("current"), r.PostFormValue("password")
	defer http.Redirect(w, r, "/me", http.StatusSeeOther)
	if pw != r.PostFormValue("password2") {
		sess.setFlash("err", "The new passwords do not match.")
		return
	}
	// Verify the current password (this counts toward the agent's attempt limit).
	if _, err := s.agent.Authenticate(r.Context(), sess.User, cur); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			sess.setFlash("err", "The current password is incorrect.")
		} else {
			sess.setFlash("err", userMessage(err))
		}
		return
	}
	if err := s.agent.SetPassword(r.Context(), sess.User, pw); err != nil {
		sess.setFlash("err", userMessage(err))
		return
	}
	sess.setFlash("ok", "Password changed.")
}

// ---------- pomocnicze ----------

func userMessage(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict:
			return ae.Message
		case http.StatusUnauthorized, http.StatusForbidden:
			return "The agent rejected the request (insufficient permissions)."
		}
	}
	log.Printf("agent error: %v", err)
	return "Internal error or agent unavailable. See: journalctl -u podhost-panel -u podhost-agent"
}

func limitsText(l agent.Limits) string {
	var p []string
	if l.MemoryMax != "" {
		p = append(p, "RAM "+l.MemoryMax)
	}
	if l.CPUQuota != "" {
		p = append(p, "CPU "+l.CPUQuota)
	}
	if l.TasksMax != "" {
		p = append(p, "processes "+l.TasksMax)
	}
	if l.IOWeight != 0 {
		p = append(p, "I/O "+strconv.Itoa(l.IOWeight))
	}
	if len(p) == 0 {
		return "no limits"
	}
	return strings.Join(p, " · ")
}
