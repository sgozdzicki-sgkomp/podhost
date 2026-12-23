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
	env, err := parseEnv("A=1\n  B = two \n\n# komentarz\nC=a=b\r\nD=\n")
	if err != nil || len(env) != 4 || env["A"] != "1" || env["B"] != "two" || env["C"] != "a=b" || env["D"] != "" {
		t.Fatalf("%v %v", env, err)
	}
	for _, bad := range []string{"bez-znaku-rownosci", "=wartosc", "  =x"} {
		if _, err := parseEnv(bad); err == nil {
			t.Errorf("%q: oczekiwano błędu", bad)
		}
	}
}

func TestContainersListIsPerAccount(t *testing.T) {
	e, c, _ := customerEnv(t)
	body := e.do("GET", "/containers", c, nil).Body.String()
	if !strings.Contains(body, "web") || !strings.Contains(body, "db") || !strings.Contains(body, "działa") {
		t.Errorf("lista:\n%s", body)
	}
	if strings.Contains(body, "secret") {
		t.Error("klient widzi kontener innego konta")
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
			t.Errorf("GET %s jako admin: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/containers", "/containers/web/start", "/containers/web/delete"} {
		if rec := e.do("POST", p, admin, url.Values{"csrf": {tok}, "name": {"x"}}); rec.Code != 403 {
			t.Errorf("POST %s jako admin: %d", p, rec.Code)
		}
	}
	// bez sesji: przekierowanie do logowania
	for _, p := range []string{"/containers", "/containers/web/shell", "/containers/web/shell/ws"} {
		if rec := e.do("GET", p, nil, nil); rec.Code != 303 || rec.Header().Get("Location") != "/login" {
			t.Errorf("GET %s bez sesji: %d", p, rec.Code)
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
	if !e.a.called("create-container alice api image=nginx:alpine start=true env=map[MODE:prod PORT:80] path=/srv/data") {
		t.Errorf("%v", e.a.calls)
	}
	if !strings.Contains(e.do("GET", "/containers/api", c, nil).Body.String(), "Utworzono kontener api") {
		t.Error("brak komunikatu o utworzeniu")
	}
}

func TestContainerCreateErrorsKeepFormValues(t *testing.T) {
	e, c, tok := customerEnv(t)
	cases := []struct {
		form url.Values
		want int
		msg  string
	}{
		{url.Values{"name": {"dup"}, "image": {"nginx"}, "env": {"A=1"}}, 409, "kontener już istnieje"},
		{url.Values{"name": {"ok1"}, "image": {"bad-image"}, "env": {"A=1"}}, 400, "niepoprawna nazwa obrazu"},
		{url.Values{"name": {"ok2"}, "image": {"nginx"}, "env": {"bez-rownosci"}}, 400, "oczekiwano NAZWA=wartość"},
	}
	for _, tc := range cases {
		tc.form.Set("csrf", tok)
		rec := e.do("POST", "/containers", c, tc.form)
		body := rec.Body.String()
		if rec.Code != tc.want || !strings.Contains(body, tc.msg) {
			t.Errorf("%v: %d\n%s", tc.form, rec.Code, body)
		}
		// formularz zachowuje wpisane wartości
		if !strings.Contains(body, `value="`+tc.form.Get("name")+`"`) {
			t.Errorf("formularz nie zachował nazwy %q", tc.form.Get("name"))
		}
	}
	if e.a.called("create-container alice ok2") {
		t.Error("błędne zmienne nie mogą dojść do agenta")
	}
}

func TestContainerPageAndActions(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.a.logs = agent.ContainerLogs{Container: "hello <b>from</b> container", Service: "Started podhost-web"}
	page := e.do("GET", "/containers/web", c, nil).Body.String()
	if !strings.Contains(page, "Otwórz terminal") || !strings.Contains(page, "MODE=prod") ||
		!strings.Contains(page, "Started podhost-web") {
		t.Errorf("strona kontenera:\n%s", page)
	}
	if !strings.Contains(page, "hello &lt;b&gt;from&lt;/b&gt; container") || strings.Contains(page, "<b>from</b>") {
		t.Error("logi muszą być escapowane")
	}
	if strings.Contains(e.do("GET", "/containers/db", c, nil).Body.String(), "Otwórz terminal") {
		t.Error("terminal tylko dla działającego kontenera")
	}
	// cudzy i nieistniejący kontener: komunikat z agenta, bez wycieku
	if rec := e.do("GET", "/containers/secret", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/containers" {
		t.Errorf("cudzy kontener: %d", rec.Code)
	}

	// akcje: konto zawsze z sesji, nawet gdy żądanie podaje inne
	for _, a := range []string{"start", "stop", "restart"} {
		e.do("POST", "/containers/web/"+a, c, url.Values{"csrf": {tok}, "account": {"bob"}, "name": {"secret"}})
		if !e.a.called("container-" + a + " alice web") {
			t.Errorf("%s: %v", a, e.a.calls)
		}
	}
	if e.a.called("container-start bob") {
		t.Error("konto z formularza nie może być użyte")
	}
	// bez CSRF nic się nie dzieje
	e.a.calls = nil
	if rec := e.do("POST", "/containers/web/stop", c, url.Values{}); rec.Code != 403 || e.a.called("container-stop") {
		t.Errorf("bez csrf: %d %v", rec.Code, e.a.calls)
	}
}

func TestContainerDeleteRequiresConfirmation(t *testing.T) {
	e, c, tok := customerEnv(t)
	e.do("POST", "/containers/web/delete", c, url.Values{"csrf": {tok}, "confirm_name": {"nie-to"}})
	if e.a.called("container-delete") {
		t.Fatal("usunięto bez potwierdzenia")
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
		t.Errorf("CSP terminala: %s", csp)
	}
	// inne strony zostają bez skryptów
	if other := e.do("GET", "/containers", c, nil).Header().Get("Content-Security-Policy"); strings.Contains(other, "script-src") {
		t.Errorf("CSP zwykłych stron nie powinno zezwalać na skrypty: %s", other)
	}
	// zatrzymany kontener: przekierowanie z komunikatem
	if rec := e.do("GET", "/containers/db/shell", c, nil); rec.Code != 303 || rec.Header().Get("Location") != "/containers/db" {
		t.Errorf("zatrzymany: %d", rec.Code)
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

// ---- przekaźnik WebSocket ----

// upstream udaje terminal w agencie: odsyła ramki binarne, zapamiętuje tekstowe,
// a po otrzymaniu "bye" zamyka połączenie z powodem.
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
				c.Close(websocket.StatusNormalClosure, "powłoka zakończona")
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
		t.Fatal("ramka resize nie dotarła do agenta")
	}
	// zamknięcie od strony agenta przenosi się do przeglądarki razem z powodem
	conn.Write(ctx, websocket.MessageBinary, []byte("bye"))
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure || !strings.Contains(err.Error(), "powłoka zakończona") {
		t.Fatalf("oczekiwano zamknięcia z powodem, jest %v", err)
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
		t.Errorf("konto musi pochodzić z sesji: %v", e.a.calls)
	}
}

func TestShellRelayRejections(t *testing.T) {
	e, srv, c, _ := liveEnv(t)

	// obcy Origin (cross-site WebSocket hijacking)
	if _, resp, err := dialBrowser(srv, "/containers/web/shell/ws", c, "https://evil.example"); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Errorf("obcy Origin: %v %v", err, resp)
	}
	if e.a.called("dial-shell") {
		t.Error("obcy Origin nie może dojść do agenta")
	}
	// brak sesji
	if conn, _, err := dialBrowser(srv, "/containers/web/shell/ws", nil, srv.URL); err == nil {
		conn.CloseNow()
		t.Error("bez sesji handshake nie powinien się udać")
	}
	// błąd z agenta (kontener nie działa) trafia do przeglądarki jako HTTP 409 z komunikatem
	_, resp, err := dialBrowser(srv, "/containers/web/shell/ws", c, srv.URL)
	if err == nil || resp == nil || resp.StatusCode != 409 {
		t.Fatalf("oczekiwano 409, jest %v %v", err, resp)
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
	if err == nil || !strings.Contains(err.Error(), "sesja wygasła") {
		t.Fatalf("terminal powinien się zamknąć po wylogowaniu, jest %v", err)
	}
}
