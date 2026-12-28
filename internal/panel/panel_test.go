package panel

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// fakeAgent to atrapa agenta w pamięci.
type fakeAgent struct {
	mu       sync.Mutex
	accounts map[string]*agent.Account
	users    map[string][2]string // login -> {hasło, rola}
	calls    []string
	down     bool

	projects   map[string]*agent.ProjectInfo   // "konto/nazwa"
	containers map[string]*agent.ContainerInfo // "konto/nazwa"
	logs       agent.ContainerLogs
	dial       func(account, name string, cols, rows int) (*websocket.Conn, error)
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{
		accounts:   map[string]*agent.Account{},
		containers: map[string]*agent.ContainerInfo{},
		projects:   map[string]*agent.ProjectInfo{},
		users: map[string][2]string{
			"moon":  {"admin-haslo-123", agent.RoleAdmin},
			"alice": {"alice-haslo-123", agent.RoleCustomer},
		},
	}
}

func (f *fakeAgent) rec(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }
func (f *fakeAgent) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeAgent) Healthy(context.Context) error { return nil }

func (f *fakeAgent) Authenticate(_ context.Context, u, p string) (*agent.Identity, error) {
	if f.down {
		return nil, &APIError{Status: 500, Message: "internal error"}
	}
	if v, ok := f.users[u]; ok && v[0] == p {
		return &agent.Identity{Name: u, UID: 1000, Role: v[1]}, nil
	}
	return nil, &APIError{Status: 401, Message: "authentication failed"}
}

func (f *fakeAgent) List(context.Context) ([]*agent.Account, error) {
	var out []*agent.Account
	for _, a := range f.accounts {
		out = append(out, a)
	}
	return out, nil
}

func (f *fakeAgent) Get(_ context.Context, n string) (*agent.Account, error) {
	if a, ok := f.accounts[n]; ok {
		return a, nil
	}
	return nil, &APIError{Status: 404, Message: "not found"}
}

func (f *fakeAgent) Create(_ context.Context, r agent.CreateRequest) (*agent.Account, error) {
	f.rec("create " + r.Name + " pw=" + r.Password + " mem=" + r.Limits.MemoryMax)
	if _, ok := f.accounts[r.Name]; ok {
		return nil, &APIError{Status: 409, Message: "conflict: konto istnieje"}
	}
	a := &agent.Account{Name: r.Name, UID: 10000 + len(f.accounts), Source: agent.SourceLocal, Home: "/home/" + r.Name, Limits: r.Limits, CreatedAt: time.Now()}
	f.accounts[r.Name] = a
	return a, nil
}

func (f *fakeAgent) Adopt(_ context.Context, n string, l agent.Limits) (*agent.Account, error) {
	f.rec("adopt " + n)
	a := &agent.Account{Name: n, UID: 10500, Source: agent.SourceExternal, Home: "/home/" + n, Limits: l}
	f.accounts[n] = a
	return a, nil
}

func (f *fakeAgent) SetLimits(_ context.Context, n string, l agent.Limits) (*agent.Account, error) {
	f.rec("limits " + n + " " + limitsText(l))
	a, ok := f.accounts[n]
	if !ok {
		return nil, &APIError{Status: 404, Message: "not found"}
	}
	a.Limits = l
	return a, nil
}

func (f *fakeAgent) SetPassword(_ context.Context, n, p string) error {
	f.rec("password " + n + " " + p)
	return nil
}

func (f *fakeAgent) Delete(_ context.Context, n string, purge bool) error {
	f.rec("delete " + n + " purge=" + map[bool]string{true: "yes", false: "no"}[purge])
	delete(f.accounts, n)
	return nil
}

// ---- pomocniki ----

type env struct {
	t *testing.T
	s *Server
	a *fakeAgent
	h http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	a := newFakeAgent()
	s, err := NewServer(DefaultConfig(), a)
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, s: s, a: a, h: s.Handler()}
}

func (e *env) do(method, path string, cookie *http.Cookie, form url.Values, hdr ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.RemoteAddr = "192.0.2.10:4444"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) login(user, pw string) *http.Cookie {
	e.t.Helper()
	rec := e.do("POST", "/login", nil, url.Values{"username": {user}, "password": {pw}})
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("login %s: %d %s", user, rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	e.t.Fatal("brak ciasteczka sesji")
	return nil
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (e *env) csrf(c *http.Cookie) string {
	e.t.Helper()
	body := e.do("GET", "/", c, nil).Body.String()
	if m := csrfRe.FindStringSubmatch(e.do("GET", "/accounts", c, nil).Body.String()); m != nil {
		return m[1]
	}
	if m := csrfRe.FindStringSubmatch(e.do("GET", "/me", c, nil).Body.String()); m != nil {
		return m[1]
	}
	e.t.Fatalf("brak tokenu csrf (%s)", body)
	return ""
}

// ---- testy ----

func TestUnauthenticatedRedirectsToLogin(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/accounts", "/accounts/alice", "/me"} {
		rec := e.do("GET", p, nil, nil)
		if rec.Code != 303 || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/accounts", "/accounts/alice/delete", "/me/password", "/logout"} {
		rec := e.do("POST", p, nil, url.Values{"x": {"y"}})
		if rec.Code != 303 || rec.Header().Get("Location") != "/login" {
			t.Errorf("POST %s: %d", p, rec.Code)
		}
	}
	if a := e.a; a.called("create") || a.called("delete") {
		t.Error("niezalogowany nie może niczego wywołać w agencie")
	}
}

func TestLoginPageAndHeaders(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/login", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Logowanie") {
		t.Fatal(rec.Code)
	}
	h := rec.Header()
	if !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") ||
		h.Get("X-Frame-Options") != "DENY" || h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("brak nagłówków bezpieczeństwa: %v", h)
	}
	css := e.do("GET", "/static/style.css", nil, nil)
	if css.Code != 200 || !strings.Contains(css.Body.String(), "--accent") {
		t.Errorf("static: %d", css.Code)
	}
}

func TestLoginFailureAndSuccess(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", "/login", nil, url.Values{"username": {"moon"}, "password": {"zle"}})
	if rec.Code != 401 || len(rec.Result().Cookies()) != 0 || !strings.Contains(rec.Body.String(), "Nieprawidłowa nazwa użytkownika lub hasło") {
		t.Fatalf("%d %v", rec.Code, rec.Result().Cookies())
	}
	c := e.login("moon", "admin-haslo-123")
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || len(c.Value) < 40 {
		t.Errorf("ciasteczko: %+v", c)
	}
	if rec := e.do("GET", "/", c, nil); rec.Header().Get("Location") != "/accounts" {
		t.Errorf("admin => /accounts, jest %s", rec.Header().Get("Location"))
	}
	body := e.do("GET", "/accounts", c, nil).Body.String()
	if !strings.Contains(body, "moon") || !strings.Contains(body, "administrator") || !strings.Contains(body, "Brak kont") {
		t.Errorf("lista kont admina:\n%s", body)
	}
	// agent niedostępny => 502, nie 401
	e.a.down = true
	if rec := e.do("POST", "/login", nil, url.Values{"username": {"moon"}, "password": {"x"}}); rec.Code != 502 {
		t.Errorf("agent down: %d", rec.Code)
	}
}

func TestSessionTokensDifferPerLogin(t *testing.T) {
	e := newEnv(t)
	if e.login("moon", "admin-haslo-123").Value == e.login("moon", "admin-haslo-123").Value {
		t.Fatal("token sesji musi być nowy przy każdym logowaniu")
	}
}

func TestLoginRateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		e.do("POST", "/login", nil, url.Values{"username": {"moon"}, "password": {"zle"}})
	}
	rec := e.do("POST", "/login", nil, url.Values{"username": {"moon"}, "password": {"admin-haslo-123"}})
	if rec.Code != 429 {
		t.Fatalf("oczekiwano 429, jest %d", rec.Code)
	}
}

func TestCustomerAccessIsolated(t *testing.T) {
	e := newEnv(t)
	e.a.accounts["alice"] = &agent.Account{Name: "alice", UID: 10000, Source: agent.SourceLocal, Home: "/home/alice", Limits: agent.Limits{MemoryMax: "512M"}}
	e.a.accounts["bob"] = &agent.Account{Name: "bob", UID: 10001, Source: agent.SourceLocal, Home: "/home/bob"}
	c := e.login("alice", "alice-haslo-123")

	if rec := e.do("GET", "/", c, nil); rec.Header().Get("Location") != "/containers" {
		t.Errorf("klient => /containers, jest %s", rec.Header().Get("Location"))
	}
	me := e.do("GET", "/me", c, nil).Body.String()
	if !strings.Contains(me, "RAM 512M") || strings.Contains(me, "bob") {
		t.Errorf("/me:\n%s", me)
	}
	for _, p := range []string{"/accounts", "/accounts/bob"} {
		if rec := e.do("GET", p, c, nil); rec.Code != 403 {
			t.Errorf("GET %s jako klient: %d", p, rec.Code)
		}
	}
	tok := e.csrf(c)
	for _, p := range []string{"/accounts", "/accounts/bob/delete", "/accounts/bob/limits", "/accounts/bob/password", "/accounts/adopt"} {
		rec := e.do("POST", p, c, url.Values{"csrf": {tok}, "name": {"x"}, "confirm_name": {"bob"}, "password": {"x"}})
		if rec.Code != 403 {
			t.Errorf("POST %s jako klient: %d", p, rec.Code)
		}
	}
	if e.a.called("create") || e.a.called("delete") || e.a.called("limits") || e.a.called("adopt") {
		t.Errorf("klient wywołał operacje admina: %v", e.a.calls)
	}
	// /me używa nazwy z sesji; parametry żądania są ignorowane
	if body := e.do("GET", "/me?name=bob", c, nil).Body.String(); strings.Contains(body, "/home/bob") {
		t.Error("klient zobaczył cudze konto")
	}
}

func TestAdminCannotUseCustomerPages(t *testing.T) {
	e := newEnv(t)
	c := e.login("moon", "admin-haslo-123")
	if rec := e.do("GET", "/me", c, nil); rec.Code != 403 {
		t.Errorf("/me jako admin: %d", rec.Code)
	}
}

func TestCSRFRequired(t *testing.T) {
	e := newEnv(t)
	c := e.login("moon", "admin-haslo-123")
	form := url.Values{"name": {"alice"}}
	if rec := e.do("POST", "/accounts", c, form); rec.Code != 403 {
		t.Errorf("bez csrf: %d", rec.Code)
	}
	form.Set("csrf", "zly-token")
	if rec := e.do("POST", "/accounts", c, form); rec.Code != 403 {
		t.Errorf("zły csrf: %d", rec.Code)
	}
	if e.a.called("create") {
		t.Error("agent nie powinien być wywołany")
	}
	// token z innej sesji nie pasuje
	other := e.csrf(e.login("moon", "admin-haslo-123"))
	form.Set("csrf", other)
	if rec := e.do("POST", "/accounts", c, form); rec.Code != 403 {
		t.Errorf("csrf z innej sesji: %d", rec.Code)
	}
}

func TestCrossOriginRejected(t *testing.T) {
	e := newEnv(t)
	form := url.Values{"username": {"moon"}, "password": {"admin-haslo-123"}}
	if rec := e.do("POST", "/login", nil, form, "Origin", "https://evil.example"); rec.Code != 403 {
		t.Errorf("Origin obcy: %d", rec.Code)
	}
	if rec := e.do("POST", "/login", nil, form, "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
		t.Errorf("Sec-Fetch-Site: %d", rec.Code)
	}
	if rec := e.do("POST", "/login", nil, form, "Origin", "http://example.com", "Host", "example.com"); rec.Code != 303 {
		t.Errorf("ten sam origin: %d", rec.Code)
	}
}

func TestAdminCreateFlow(t *testing.T) {
	e := newEnv(t)
	c := e.login("moon", "admin-haslo-123")
	tok := e.csrf(c)

	rec := e.do("POST", "/accounts", c, url.Values{
		"csrf": {tok}, "name": {" alice2 "}, "password": {"Dlugie-Haslo-1"}, "memory_max": {"512M"},
	})
	if rec.Code != 303 || rec.Header().Get("Location") != "/accounts/alice2" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
	if !e.a.called("create alice2 pw=Dlugie-Haslo-1 mem=512M") {
		t.Errorf("%v", e.a.calls)
	}
	page := e.do("GET", "/accounts/alice2", c, nil).Body.String()
	if !strings.Contains(page, "Utworzono konto alice2") || !strings.Contains(page, `value="512M"`) {
		t.Errorf("strona konta:\n%s", page)
	}
	// komunikat jest jednorazowy
	if strings.Contains(e.do("GET", "/accounts/alice2", c, nil).Body.String(), "Utworzono konto") {
		t.Error("flash powinien zniknąć po wyświetleniu")
	}
	// konflikt pokazuje komunikat z agenta
	e.do("POST", "/accounts", c, url.Values{"csrf": {tok}, "name": {"alice2"}})
	if !strings.Contains(e.do("GET", "/accounts", c, nil).Body.String(), "konto istnieje") {
		t.Error("brak komunikatu o konflikcie")
	}
}

func TestLimitsPasswordDeleteForms(t *testing.T) {
	e := newEnv(t)
	e.a.accounts["alice"] = &agent.Account{Name: "alice", UID: 10000, Source: agent.SourceLocal, Home: "/home/alice"}
	c := e.login("moon", "admin-haslo-123")
	tok := e.csrf(c)

	// zła waga IO – panel odrzuca przed wywołaniem agenta
	e.do("POST", "/accounts/alice/limits", c, url.Values{"csrf": {tok}, "io_weight": {"abc"}})
	if e.a.called("limits") {
		t.Error("agent wywołany mimo błędnej wagi IO")
	}
	if !strings.Contains(e.do("GET", "/accounts/alice", c, nil).Body.String(), "Waga IO musi być liczbą") {
		t.Error("brak komunikatu")
	}
	e.do("POST", "/accounts/alice/limits", c, url.Values{"csrf": {tok}, "memory_max": {"1G"}, "cpu_quota": {"50%"}, "io_weight": {"200"}})
	if !e.a.called("limits alice RAM 1G · CPU 50% · IO 200") {
		t.Errorf("%v", e.a.calls)
	}

	// hasła się różnią => agent nie jest wołany
	e.do("POST", "/accounts/alice/password", c, url.Values{"csrf": {tok}, "password": {"Aaaaaaaaaa1"}, "password2": {"Bbbbbbbbbb2"}})
	if e.a.called("password") {
		t.Error("niezgodne hasła nie mogą dojść do agenta")
	}
	e.do("POST", "/accounts/alice/password", c, url.Values{"csrf": {tok}, "password": {"Aaaaaaaaaa1"}, "password2": {"Aaaaaaaaaa1"}})
	if !e.a.called("password alice Aaaaaaaaaa1") {
		t.Errorf("%v", e.a.calls)
	}

	// usuwanie wymaga wpisania nazwy
	e.do("POST", "/accounts/alice/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"alicja"}})
	if e.a.called("delete") {
		t.Error("usunięto bez poprawnego potwierdzenia")
	}
	rec := e.do("POST", "/accounts/alice/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"alice"}, "purge": {"on"}})
	if rec.Code != 303 || rec.Header().Get("Location") != "/accounts" || !e.a.called("delete alice purge=yes") {
		t.Errorf("%d %v", rec.Code, e.a.calls)
	}
}

func TestCustomerChangesOwnPassword(t *testing.T) {
	e := newEnv(t)
	e.a.accounts["alice"] = &agent.Account{Name: "alice", UID: 10000, Source: agent.SourceLocal, Home: "/home/alice"}
	c := e.login("alice", "alice-haslo-123")
	tok := e.csrf(c)

	e.do("POST", "/me/password", c, url.Values{"csrf": {tok}, "current": {"zle"}, "password": {"Nowe-Haslo-123"}, "password2": {"Nowe-Haslo-123"}})
	if e.a.called("password") {
		t.Error("zmiana bez poprawnego aktualnego hasła")
	}
	if !strings.Contains(e.do("GET", "/me", c, nil).Body.String(), "Aktualne hasło jest niepoprawne") {
		t.Error("brak komunikatu")
	}
	e.do("POST", "/me/password", c, url.Values{"csrf": {tok}, "current": {"alice-haslo-123"}, "password": {"Nowe-Haslo-123"}, "password2": {"Nowe-Haslo-123"}, "name": {"bob"}})
	if !e.a.called("password alice Nowe-Haslo-123") || e.a.called("password bob") {
		t.Errorf("%v", e.a.calls)
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	e := newEnv(t)
	c := e.login("moon", "admin-haslo-123")
	tok := e.csrf(c)
	if rec := e.do("POST", "/logout", c, url.Values{"csrf": {tok}}); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	if rec := e.do("GET", "/accounts", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/login" {
		t.Errorf("stara sesja nadal działa: %d", rec.Code)
	}
}

func TestSessionExpiry(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	e.s.sessions.now = func() time.Time { return now }
	c := e.login("moon", "admin-haslo-123")
	now = now.Add(time.Hour)
	if e.do("GET", "/accounts", c, nil).Code != 200 {
		t.Fatal("sesja po godzinie powinna działać")
	}
	now = now.Add(3 * time.Hour) // bezczynność > 2h
	if e.do("GET", "/accounts", c, nil).Code != 303 {
		t.Error("sesja po bezczynności powinna wygasnąć")
	}
	c = e.login("moon", "admin-haslo-123")
	for i := 0; i < 8; i++ { // aktywność co 100 minut, ale bezwzględny limit 12h
		now = now.Add(100 * time.Minute)
		e.do("GET", "/accounts", c, nil)
	}
	if e.do("GET", "/accounts", c, nil).Code != 303 {
		t.Error("sesja powinna wygasnąć po SessionMax")
	}
}

func TestOutputEscaping(t *testing.T) {
	e := newEnv(t)
	e.a.accounts["x"] = &agent.Account{Name: `<script>alert(1)</script>`, UID: 1, Source: agent.SourceLocal, Home: `"><img src=x>`}
	c := e.login("moon", "admin-haslo-123")
	body := e.do("GET", "/accounts", c, nil).Body.String()
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("brak escapowania:\n%s", body)
	}
}

// ---- kontenery w atrapie ----

func (f *fakeAgent) ListContainers(_ context.Context, account string) ([]agent.ContainerInfo, error) {
	f.rec("list-containers " + account)
	var out []agent.ContainerInfo
	for k, c := range f.containers {
		if strings.HasPrefix(k, account+"/") {
			out = append(out, *c)
		}
	}
	return out, nil
}

func (f *fakeAgent) GetContainer(_ context.Context, account, name string) (*agent.ContainerInfo, error) {
	if c, ok := f.containers[account+"/"+name]; ok {
		return c, nil
	}
	return nil, &APIError{Status: 404, Message: "not found: kontener \"" + name + "\""}
}

func (f *fakeAgent) CreateContainer(_ context.Context, account string, r agent.CreateContainerRequest) (*agent.ContainerInfo, error) {
	f.rec(fmt.Sprintf("create-container %s %s image=%s start=%v env=%v path=%s cmd=%q interactive=%v", account, r.Name, r.Image, r.Start, r.Env, r.DataPath, r.Command, r.Interactive))
	if r.Name == "dup" {
		return nil, &APIError{Status: 409, Message: "conflict: kontener już istnieje"}
	}
	if strings.Contains(r.Image, "bad") {
		return nil, &APIError{Status: 400, Message: "invalid request: niepoprawna nazwa obrazu"}
	}
	c := &agent.ContainerInfo{Container: agent.Container{Name: r.Name, Image: "docker.io/library/" + r.Image, Env: r.Env, DataPath: r.DataPath, CreatedAt: time.Now()}, State: "inactive"}
	f.containers[account+"/"+r.Name] = c
	return c, nil
}

func (f *fakeAgent) ContainerAction(_ context.Context, account, name, action string) error {
	f.rec("container-" + action + " " + account + " " + name)
	return nil
}

func (f *fakeAgent) DeleteContainer(_ context.Context, account, name string, purge bool) error {
	f.rec(fmt.Sprintf("container-delete %s %s purge=%v", account, name, purge))
	delete(f.containers, account+"/"+name)
	return nil
}

func (f *fakeAgent) ContainerLogs(context.Context, string, string, int) (*agent.ContainerLogs, error) {
	return &f.logs, nil
}

func (f *fakeAgent) DialShell(_ context.Context, account, name string, cols, rows int) (*websocket.Conn, error) {
	f.rec(fmt.Sprintf("dial-shell %s %s %dx%d", account, name, cols, rows))
	if f.dial == nil {
		return nil, &APIError{Status: 409, Message: "conflict: kontener nie działa (stan: inactive)"}
	}
	return f.dial(account, name, cols, rows)
}

// ---- projekty w atrapie (z PRAWDZIWYM parserem compose) ----

func (f *fakeAgent) ListProjects(_ context.Context, account string) ([]agent.ProjectInfo, error) {
	var out []agent.ProjectInfo
	for k, p := range f.projects {
		if strings.HasPrefix(k, account+"/") {
			out = append(out, *p)
		}
	}
	return out, nil
}

func (f *fakeAgent) GetProject(_ context.Context, account, name string) (*agent.ProjectInfo, error) {
	if p, ok := f.projects[account+"/"+name]; ok {
		return p, nil
	}
	return nil, &APIError{Status: 404, Message: "not found: projekt \"" + name + "\""}
}

func (f *fakeAgent) buildProject(name, compose string) (*agent.ProjectInfo, error) {
	res, err := agent.ParseCompose(name, []byte(compose))
	if err != nil {
		return nil, &APIError{Status: 400, Message: err.Error()}
	}
	p := &agent.ProjectInfo{Project: agent.Project{Name: name, Compose: compose, Warnings: res.Warnings}}
	for _, c := range res.Containers {
		p.Services = append(p.Services, c.Name)
		p.Containers = append(p.Containers, agent.ContainerInfo{Container: c, State: "inactive"})
	}
	return p, nil
}

func (f *fakeAgent) CreateProject(_ context.Context, account string, r agent.CreateProjectRequest) (*agent.ProjectInfo, error) {
	f.rec(fmt.Sprintf("create-project %s %s start=%v", account, r.Name, r.Start))
	if _, ok := f.projects[account+"/"+r.Name]; ok {
		return nil, &APIError{Status: 409, Message: "conflict: projekt już istnieje"}
	}
	p, err := f.buildProject(r.Name, r.Compose)
	if err != nil {
		return nil, err
	}
	f.projects[account+"/"+r.Name] = p
	return p, nil
}

func (f *fakeAgent) UpdateProject(_ context.Context, account, name string, r agent.UpdateProjectRequest) (*agent.ProjectInfo, error) {
	f.rec(fmt.Sprintf("update-project %s %s restart=%v", account, name, r.Restart))
	if _, ok := f.projects[account+"/"+name]; !ok {
		return nil, &APIError{Status: 404, Message: "not found"}
	}
	p, err := f.buildProject(name, r.Compose)
	if err != nil {
		return nil, err
	}
	f.projects[account+"/"+name] = p
	return p, nil
}

func (f *fakeAgent) ProjectAction(_ context.Context, account, name, action string) error {
	f.rec("project-" + action + " " + account + " " + name)
	return nil
}

func (f *fakeAgent) DeleteProject(_ context.Context, account, name string, purge bool) error {
	f.rec(fmt.Sprintf("project-delete %s %s purge=%v", account, name, purge))
	delete(f.projects, account+"/"+name)
	return nil
}
