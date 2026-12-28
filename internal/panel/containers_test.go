package panel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

func customerEnv(t *testing.T) (*env, *http.Cookie, string) {
	t.Helper()
	e := newEnv(t)
	e.a.accounts["alice"] = &agent.Account{Name: "alice", UID: 10000, Source: agent.SourceLocal, Home: "/home/alice"}
	e.a.containers["alice/web"] = &agent.ContainerInfo{
		Container: agent.Container{Name: "web", Image: "docker.io/library/nginx", Env: map[string]string{"MODE": "prod"}, DataPath: "/data", CreatedAt: time.Now()},
		State:     "active", Detail: "running"}
	e.a.containers["alice/db"] = &agent.ContainerInfo{Container: agent.Container{Name: "db", Image: "docker.io/library/redis"}, State: "inactive"}
	e.a.containers["bob/secret"] = &agent.ContainerInfo{Container: agent.Container{Name: "secret", Image: "docker.io/library/private"}, State: "active"}
	c := e.login("alice", "alice-haslo-123")
	return e, c, e.csrf(c)
}

func TestParseEnv(t *testing.T) {
	env, err := parseEnv("A=1\n  B = two \n\n# comment\nC=a=b\r\nD=\n")
	if err != nil || len(env) != 4 || env["A"] != "1" || env["B"] != "two" || env["C"] != "a=b" || env["D"] != "" {
		t.Fatalf("%v %v", env, err)
	}
	for _, bad := range []string{"missing-equals", "=value", "  =x"} {
		if _, err := parseEnv(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestContainersListIsPerAccount(t *testing.T) {
	e, c, _ := customerEnv(t)
	body := e.do("GET", "/containers", c, nil).Body.String()
	if !strings.Contains(body, "web") || !strings.Contains(body, "db") || !strings.Contains(body, "running") {
		t.Errorf("container list:\n%s", body)
	}
	if strings.Contains(body, "secret") {
		t.Error("customer can see another account's container")
	}
	if !e.a.called("list-containers alice") || e.a.called("list-containers bob") {
		t.Errorf("%v", e.a.calls)
	}
}

func TestContainerPagesRequireCustomerRole(t *testing.T) {
	e := newEnv(t)
	admin := e.login("moon", "admin-haslo-123")
	tok := e.csrf(admin)
	for _, p := range []string{"/containers", "/containers/web", "/containers/web/shell", "/containers/web/shell/ws"} {
		if rec := e.do("GET", p, admin, nil); rec.Code != 403 {
			t.Errorf("GET %s as admin: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/containers", "/containers/web/start", "/containers/web/delete"} {
		if rec := e.do("POST", p, admin, url.Values{"csrf": {tok}, "name": {"x"}}); rec.Code != 403 {
			t.Errorf("POST %s as admin: %d", p, rec.Code)
		}
	}
	// Without a session, redirect to sign-in.
	for _, p := range []string{"/containers", "/containers/web/shell", "/containers/web/shell/ws"} {
		if rec := e.do("GET", p, nil, nil); rec.Code != 303 || rec.Header().Get("Location") != "/login" {
			t.Errorf("GET %s without a session: %d", p, rec.Code)
		}
	}
}

func TestContainerCreateFlow(t *testing.T) {
	e, c, tok := customerEnv(t)
	rec := e.do("POST", "/containers", c, url.Values{
		"csrf": {tok}, "name": {" api "}, "image": {"nginx:alpine"}, "env": {"MODE=prod\n# x\nPORT=80"},
		"data_path": {"/srv/data"}, "start": {"on"},
	})
	if rec.Code != 303 || rec.Header().Get("Location") != "/containers/api" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
	if !e.a.called(`create-container alice api image=nginx:alpine start=true env=map[MODE:prod PORT:80] path=/srv/data cmd=[] interactive=false`) {
		t.Errorf("%v", e.a.calls)
	}
	if !strings.Contains(e.do("GET", "/containers/api", c, nil).Body.String(), "Created container api") {
		t.Error("missing creation message")
	}
}

func TestContainerCreateErrorsKeepFormValues(t *testing.T) {
	e, c, tok := customerEnv(t)
	cases := []struct {
		form url.Values
		want int
		msg  string
	}{
		{url.Values{"name": {"dup"}, "image": {"nginx"}, "env": {"A=1"}}, 409, "already exists"},
		{url.Values{"name": {"ok1"}, "image": {"bad-image"}, "env": {"A=1"}}, 400, "invalid request: image name invalid"},
		{url.Values{"name": {"ok2"}, "image": {"nginx"}, "env": {"missing-equals"}}, 400, "expected NAME=value"},
	}
	for _, tc := range cases {
		tc.form.Set("csrf", tok)
		rec := e.do("POST", "/containers", c, tc.form)
		body := rec.Body.String()
		if rec.Code != tc.want || !strings.Contains(body, tc.msg) {
			t.Errorf("%v: %d\n%s", tc.form, rec.Code, body)
		}
		// The form preserves submitted values.
		if !strings.Contains(body, `value="`+tc.form.Get("name")+`"`) {
			t.Errorf("form did not preserve name %q", tc.form.Get("name"))
		}
	}
	if e.a.called("create-container alice ok2") {
		t.Error("invalid environment variables must not reach the agent")
	}
}

func TestContainerPageAndActions(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.a.logs = agent.ContainerLogs{Container: "hello <b>from</b> container", Service: "Started podhost-web"}
	page := e.do("GET", "/containers/web", c, nil).Body.String()
	if !strings.Contains(page, "Open terminal") || !strings.Contains(page, "<code>MODE</code>") ||
		!strings.Contains(page, "Started podhost-web") {
		t.Errorf("container page:\n%s", page)
	}
	if strings.Contains(page, "MODE=prod") || strings.Contains(page, ">prod<") {
		t.Error("environment variable values must not be displayed")
	}
	if !strings.Contains(page, "hello &lt;b&gt;from&lt;/b&gt; container") || strings.Contains(page, "<b>from</b>") {
		t.Error("logs must be escaped")
	}
	if strings.Contains(e.do("GET", "/containers/db", c, nil).Body.String(), "Open terminal") {
		t.Error("terminal should only be available for a running container")
	}
	// Another customer's or nonexistent container: agent message without leaking data.
	if rec := e.do("GET", "/containers/secret", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/containers" {
		t.Errorf("another customer's container: %d", rec.Code)
	}

	// Actions always use the account from the session, even if the request specifies another.
	for _, a := range []string{"start", "stop", "restart"} {
		e.do("POST", "/containers/web/"+a, c, url.Values{"csrf": {tok}, "account": {"bob"}, "name": {"secret"}})
		if !e.a.called("container-" + a + " alice web") {
			t.Errorf("%s: %v", a, e.a.calls)
		}
	}
	if e.a.called("container-start bob") {
		t.Error("account from the form must not be used")
	}
	// A request without CSRF must do nothing.
	e.a.calls = nil
	if rec := e.do("POST", "/containers/web/stop", c, url.Values{}); rec.Code != 403 || e.a.called("container-stop") {
		t.Errorf("without CSRF: %d %v", rec.Code, e.a.calls)
	}
}

func TestContainerDeleteRequiresConfirmation(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.do("POST", "/containers/web/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"not-this"}})
	if e.a.called("container-delete") {
		t.Fatal("container was deleted without confirmation")
	}
	rec := e.do("POST", "/containers/web/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"web"}, "purge_data": {"on"}})
	if rec.Code != 303 || !e.a.called("container-delete alice web purge=true") {
		t.Errorf("%d %v", rec.Code, e.a.calls)
	}
}

func TestShellPage(t *testing.T) {
	e, c, _ := customerEnv(t)
	rec := e.do("GET", "/containers/web/shell", c, nil)
	body := rec.Body.String()
	csp := rec.Header().Get("Content-Security-Policy")
	if rec.Code != 200 || !strings.Contains(body, `data-ws="/containers/web/shell/ws"`) || !strings.Contains(body, "/static/vendor/xterm.js") {
		t.Fatalf("%d\n%s", rec.Code, body)
	}
	if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "connect-src 'self'") || strings.Contains(csp, "script-src 'unsafe") {
		t.Errorf("terminal CSP: %s", csp)
	}
	// Other pages must not load scripts.
	if other := e.do("GET", "/containers", c, nil).Header().Get("Content-Security-Policy"); strings.Contains(other, "script-src") {
		t.Errorf("CSP for regular pages must not allow scripts: %s", other)
	}
	// A stopped container redirects with a message.
	if rec := e.do("GET", "/containers/db/shell", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/containers/db" {
		t.Errorf("stopped container: %d", rec.Code)
	}
	for _, f := range []string{"/static/terminal.js", "/static/vendor/xterm.js", "/static/vendor/addon-fit.js", "/static/vendor/xterm.css"} {
		r := e.do("GET", f, nil, nil)
		if r.Code != 200 || r.Body.Len() < 200 {
			t.Errorf("%s: %d (%d B)", f, r.Code, r.Body.Len())
		}
	}
	if ct := e.do("GET", "/static/vendor/xterm.js", nil, nil).Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("Content-Type xterm.js: %q", ct)
	}
}

// ---- WebSocket relay ----

// upstream mocks the agent terminal: it echoes binary frames, records text frames,
// and closes with a reason after receiving "bye".
func upstream(t *testing.T) (dial func() (*websocket.Conn, error), texts chan string) {
	t.Helper()
	texts = make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			switch {
			case typ == websocket.MessageText:
				texts <- string(data)
			case string(data) == "bye":
				c.Close(websocket.StatusNormalClosure, "shell exited")
				return
			default:
				c.Write(r.Context(), websocket.MessageBinary, append([]byte("echo:"), data...))
			}
		}
	}))
	t.Cleanup(srv.Close)
	return func() (*websocket.Conn, error) {
		c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		return c, err
	}, texts
}

func liveEnv(t *testing.T) (*env, *httptest.Server, *http.Cookie, string) {
	t.Helper()
	e, c, tok := customerEnv(t)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	return e, srv, c, tok
}

func dialBrowser(srv *httptest.Server, path string, c *http.Cookie, origin string) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	if c != nil {
		h.Set("Cookie", c.Name+"="+c.Value)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = cancel
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+path, &websocket.DialOptions{HTTPHeader: h})
}

func TestShellRelay(t *testing.T) {
	e, srv, c, _ := liveEnv(t)
	dial, texts := upstream(t)
	e.a.dial = func(string, string, int, int) (*websocket.Conn, error) { return dial() }

	conn, _, err := dialBrowser(srv, "/containers/web/shell/ws?cols=120&rows=40", c, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if !e.a.called("dial-shell alice web 120x40") {
		t.Errorf("%v", e.a.calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn.Write(ctx, websocket.MessageBinary, []byte("ls\n"))
	typ, data, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "echo:ls\n" {
		t.Fatalf("%v %q %v", typ, data, err)
	}
	conn.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":90,"rows":20}`))
	select {
	case got := <-texts:
		if got != `{"type":"resize","cols":90,"rows":20}` {
			t.Errorf("resize: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("resize frame did not reach the agent")
	}
	// The agent's close frame and reason are forwarded to the browser.
	conn.Write(ctx, websocket.MessageBinary, []byte("bye"))
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure || !strings.Contains(err.Error(), "shell exited") {
		t.Fatalf("expected a close with a reason, got %v", err)
	}
}

func TestShellRelayUsesSessionAccountOnly(t *testing.T) {
	e, srv, c, _ := liveEnv(t)
	dial, _ := upstream(t)
	e.a.dial = func(string, string, int, int) (*websocket.Conn, error) { return dial() }
	conn, _, err := dialBrowser(srv, "/containers/web/shell/ws?account=bob&name=secret", c, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	conn.CloseNow()
	if !e.a.called("dial-shell alice web ") || e.a.called("dial-shell bob") {
		t.Errorf("account must come from the session: %v", e.a.calls)
	}
}

func TestShellRelayRejections(t *testing.T) {
	e, srv, c, _ := liveEnv(t)

	// Foreign Origin (cross-site WebSocket hijacking).
	if _, resp, err := dialBrowser(srv, "/containers/web/shell/ws", c, "https://evil.example"); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Errorf("foreign Origin: %v %v", err, resp)
	}
	if e.a.called("dial-shell") {
		t.Error("foreign Origin must not reach the agent")
	}
	// Missing session.
	if conn, _, err := dialBrowser(srv, "/containers/web/shell/ws", nil, srv.URL); err == nil {
		conn.CloseNow()
		t.Error("handshake should fail without a session")
	}
	// An agent error (container not running) is returned to the browser as HTTP 409 with a message.
	_, resp, err := dialBrowser(srv, "/containers/web/shell/ws", c, srv.URL)
	if err == nil || resp == nil || resp.StatusCode != 409 {
		t.Fatalf("expected 409, got %v %v", err, resp)
	}
}

func TestShellClosedOnLogout(t *testing.T) {
	e, srv, c, tok := liveEnv(t)
	e.s.shellCheckEvery = 50 * time.Millisecond
	dial, _ := upstream(t)
	e.a.dial = func(string, string, int, int) (*websocket.Conn, error) { return dial() }
	conn, _, err := dialBrowser(srv, "/containers/web/shell/ws", c, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	req, _ := http.NewRequest("POST", srv.URL+"/logout", strings.NewReader(url.Values{"csrf": {tok}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c)
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := cl.Do(req); err != nil || resp.StatusCode != 303 {
		t.Fatalf("logout: %v %v", resp, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	if err == nil || !strings.Contains(err.Error(), "session expired") {
		t.Fatalf("terminal should close after sign-out, got %v", err)
	}
}

func TestContainerCreateWithCommandAndInteractive(t *testing.T) {
	e, c, tok := customerEnv(t)
	rec := e.do("POST", "/containers", c, url.Values{
		"csrf": {tok}, "name": {"deb"}, "image": {"debian:trixie"},
		"command": {`sh -c 'while true; do sleep 1; done'`}, "interactive": {"on"}, "start": {"on"},
	})
	if rec.Code != 303 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := `create-container alice deb image=debian:trixie start=true env=map[] path= cmd=["sh" "-c" "while true; do sleep 1; done"] interactive=true`
	if !e.a.called(want) {
		t.Errorf("%v", e.a.calls)
	}
	// Unmatched quote: validation error, agent is not called, and form values are preserved.
	e.a.calls = nil
	rec = e.do("POST", "/containers", c, url.Values{
		"csrf": {tok}, "name": {"deb2"}, "image": {"debian"}, "command": {`sh -c "unmatched`}, "interactive": {"on"},
	})
	body := rec.Body.String()
	if rec.Code != 400 || !strings.Contains(body, "unmatched double quote") || e.a.called("create-container") {
		t.Fatalf("%d %v\n%s", rec.Code, e.a.calls, body)
	}
	if !strings.Contains(body, `value="sh -c &#34;unmatched"`) || !strings.Contains(body, "name=\"interactive\" checked") {
		t.Errorf("form did not preserve values:\n%s", body)
	}
	// The page includes guidance for operating system images.
	if !strings.Contains(e.do("GET", "/containers", c, nil).Body.String(), "sleep infinity") {
		t.Error("missing command guidance for operating system images")
	}
}

func TestContainerPageShowsCommandAndProjectMembership(t *testing.T) {
	e, c, _ := customerEnv(t)
	e.a.containers["alice/deb"] = &agent.ContainerInfo{Container: agent.Container{
		Name: "deb", Image: "docker.io/library/debian", Command: []string{"sh", "-c", "echo a b"}, Interactive: true}, State: "active"}
	e.a.containers["alice/blog-db"] = &agent.ContainerInfo{Container: agent.Container{
		Name: "blog-db", Image: "docker.io/library/mariadb", Project: "blog", Service: "db",
		Mounts: []agent.Mount{{Kind: "volume", Source: "podhost-blog-data", Target: "/var/lib/mysql"}}}, State: "inactive"}

	page := e.do("GET", "/containers/deb", c, nil).Body.String()
	if !strings.Contains(page, "<code>sh -c &#39;echo a b&#39;</code>") || !strings.Contains(page, "interactive mode") || !strings.Contains(page, "Delete container") {
		t.Errorf("regular container:\n%s", page)
	}
	page = e.do("GET", "/containers/blog-db", c, nil).Body.String()
	if !strings.Contains(page, `href="/projects/blog"`) || !strings.Contains(page, "podhost-blog-data") {
		t.Errorf("project container:\n%s", page)
	}
	if strings.Contains(page, `action="/containers/blog-db/delete"`) {
		t.Error("project container must not have a delete form")
	}
	if !strings.Contains(e.do("GET", "/containers", c, nil).Body.String(), `href="/projects/blog"`) {
		t.Error("container list should link to the project")
	}
}

// ---- Compose projects ----

const blogCompose = "services:\n  db:\n    image: mariadb:11\n    environment:\n      MARIADB_ROOT_PASSWORD: tajne\n    volumes: ['data:/var/lib/mysql']\n  deb:\n    image: debian:trixie\n    command: sleep infinity\nvolumes:\n  data:\n"

func TestProjectsRequireCustomerRole(t *testing.T) {
	e := newEnv(t)
	admin := e.login("moon", "admin-haslo-123")
	tok := e.csrf(admin)
	for _, p := range []string{"/projects", "/projects/x"} {
		if rec := e.do("GET", p, admin, nil); rec.Code != 403 {
			t.Errorf("GET %s as admin: %d", p, rec.Code)
		}
		if rec := e.do("GET", p, nil, nil); rec.Code != 303 || rec.Header().Get("Location") != "/login" {
			t.Errorf("GET %s without a session: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/projects", "/projects/x", "/projects/x/start", "/projects/x/delete"} {
		if rec := e.do("POST", p, admin, url.Values{"csrf": {tok}, "name": {"x"}}); rec.Code != 403 {
			t.Errorf("POST %s as admin: %d", p, rec.Code)
		}
	}
	if e.a.called("create-project") || e.a.called("project-") {
		t.Errorf("%v", e.a.calls)
	}
}

func TestProjectCreateFlow(t *testing.T) {
	e, c, tok := customerEnv(t)
	page := e.do("GET", "/projects", c, nil).Body.String()
	if !strings.Contains(page, "docker-compose.yaml") || !strings.Contains(page, "Blocked for security reasons") {
		t.Errorf("projects page:\n%s", page)
	}
	rec := e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {" blog "}, "compose": {blogCompose}, "start": {"on"}})
	if rec.Code != 303 || rec.Header().Get("Location") != "/projects/blog" || !e.a.called("create-project alice blog start=true") {
		t.Fatalf("%d %s %v", rec.Code, rec.Header().Get("Location"), e.a.calls)
	}
	page = e.do("GET", "/projects/blog", c, nil).Body.String()
	for _, want := range []string{"Created project blog (2 services)", "blog-db", "blog-deb", `href="/containers/blog-db"`, "MARIADB_ROOT_PASSWORD"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q:\n%s", want, page)
		}
	}
	if !strings.Contains(e.do("GET", "/projects", c, nil).Body.String(), `href="/projects/blog"`) {
		t.Error("project list")
	}
	// Another account's project is not visible.
	e.a.projects["bob/secret"] = &agent.ProjectInfo{Project: agent.Project{Name: "secret", Compose: "services: {}"}}
	if strings.Contains(e.do("GET", "/projects", c, nil).Body.String(), "secret") {
		t.Error("customer can see another account's project")
	}
	if rec := e.do("GET", "/projects/secret", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/projects" {
		t.Errorf("another account's project: %d", rec.Code)
	}
}

func TestProjectCreateErrorsKeepInput(t *testing.T) {
	e, c, tok := customerEnv(t)
	bad := "services:\n  a:\n    image: x\n    privileged: true\n    volumes: ['/etc:/host']\n    ports: ['80:80']\n"
	rec := e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {"bad"}, "compose": {bad}})
	body := rec.Body.String()
	if rec.Code != 400 {
		t.Fatalf("%d", rec.Code)
	}
	for _, want := range []string{"found 3 problem", "privileged", "host path", "port publishing", `value="bad"`, "/etc:/host"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in response", want)
		}
	}
	// Duplicate.
	e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {"blog"}, "compose": {blogCompose}})
	rec = e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {"blog"}, "compose": {blogCompose}})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "project") || !strings.Contains(rec.Body.String(), "already exists") {
		t.Errorf("duplicate project: %d", rec.Code)
	}
	// HTML injection through the file content is escaped.
	evil := "services:\n  a:\n    image: x\n    command: '</textarea><script>alert(1)</script>'\n    wat: 1\n"
	body = e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {"xss"}, "compose": {evil}}).Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") || !strings.Contains(body, "&lt;/textarea&gt;&lt;script&gt;") {
		t.Errorf("Compose content was not escaped:\n%s", body)
	}
	// Requests without CSRF must not reach the agent.
	e.a.calls = nil
	if rec := e.do("POST", "/projects", c, url.Values{"name": {"x1"}, "compose": {blogCompose}}); rec.Code != 403 || e.a.called("create-project") {
		t.Errorf("without CSRF: %d", rec.Code)
	}
}

func TestProjectEditActionsDelete(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.do("POST", "/projects", c, url.Values{"csrf": {tok}, "name": {"blog"}, "compose": {blogCompose}})

	// Invalid edit preserves submitted text and displays an error with status 400.
	bad := blogCompose + "    privileged: true\n"
	rec := e.do("POST", "/projects/blog", c, url.Values{"csrf": {tok}, "compose": {bad}, "restart": {"on"}})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "privileged") || !strings.Contains(rec.Body.String(), "MARIADB_ROOT_PASSWORD") {
		t.Fatalf("%d\n%s", rec.Code, rec.Body)
	}
	// edycja poprawna
	good := strings.Replace(blogCompose, "mariadb:11", "mariadb:10", 1)
	rec = e.do("POST", "/projects/blog", c, url.Values{"csrf": {tok}, "compose": {good}, "restart": {"on"}})
	if rec.Code != 303 || !e.a.called("update-project alice blog restart=true") {
		t.Fatalf("%d %v", rec.Code, e.a.calls)
	}
	if !strings.Contains(e.do("GET", "/projects/blog", c, nil).Body.String(), "mariadb:10") {
		t.Error("updated content is not displayed")
	}
	// Actions use the account from the session.
	for _, a := range []string{"start", "stop", "restart"} {
		e.do("POST", "/projects/blog/"+a, c, url.Values{"csrf": {tok}, "account": {"bob"}})
		if !e.a.called("project-" + a + " alice blog") {
			t.Errorf("%s: %v", a, e.a.calls)
		}
	}
	if e.a.called("project-start bob") {
		t.Error("account from the form was used")
	}
	// Deletion requires confirmation by name.
	e.do("POST", "/projects/blog/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"inny"}})
	if e.a.called("project-delete") {
		t.Fatal("project was deleted without confirmation")
	}
	rec = e.do("POST", "/projects/blog/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"blog"}, "purge_data": {"on"}})
	if rec.Code != 303 || !e.a.called("project-delete alice blog purge=true") {
		t.Errorf("%d %v", rec.Code, e.a.calls)
	}
}
