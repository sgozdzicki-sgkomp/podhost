package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestServerRoutes(t *testing.T) {
	m, _ := newTestManager(t)
	h := NewServer(m).routes()

	rec := do(t, h, "POST", "/v1/accounts", `{"name":"alice","limits":{"memory_max":"512M"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}

	var acc Account
	json.Unmarshal(rec.Body.Bytes(), &acc)
	if acc.Name != "alice" || acc.Limits.MemoryMax != "512M" {
		t.Fatalf("%+v", acc)
	}

	cases := []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/accounts", `{"name":"alice"}`, 409},
		{"POST", "/v1/accounts", `{"name":"BAD NAME"}`, 400},
		{"POST", "/v1/accounts", `{"name":"zed","unknown":1}`, 400},
		{"POST", "/v1/accounts", `not json`, 400},
		{"POST", "/v1/accounts", `{"name":"zed","limits":{"cpu_quota":"lots"}}`, 400},
		{"GET", "/v1/accounts/alice", "", 200},
		{"GET", "/v1/accounts/nobody1", "", 404},
		{"GET", "/v1/accounts", "", 200},
		{"PUT", "/v1/accounts/alice/limits", `{"tasks_max":"100"}`, 200},
		{"PUT", "/v1/accounts/nobody1/limits", `{}`, 404},
		{"POST", "/v1/accounts/ghost/adopt", ``, 404},
		{"DELETE", "/v1/accounts/alice?purge=true", "", 204},
		{"DELETE", "/v1/accounts/alice", "", 404},
		{"GET", "/healthz", "", 200},
	}
	for _, c := range cases {
		if rec := do(t, h, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s: got %d (%s), want %d", c.method, c.path, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
		}
	}
}

func TestServerInternalErrorHidesDetails(t *testing.T) {
	m, fr := newTestManager(t)
	fr.failOn = "useradd"
	rec := do(t, NewServer(m).routes(), "POST", "/v1/accounts", `{"name":"alice"}`)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAuthorizeDeniesWithoutPeer(t *testing.T) {
	m, _ := newTestManager(t)
	h := NewServer(m, 0).Handler() // httptest has no SO_PEERCRED, so access is denied.
	if rec := do(t, h, "GET", "/v1/accounts", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestAuthorizePeer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("peer credentials are only supported on Linux")
	}
	m, _ := newTestManager(t)
	s := NewServer(m, 0, 995)
	allowed := func(uid uint32) int {
		req := httptest.NewRequest("GET", "/healthz", nil)
		req = req.WithContext(context.WithValue(req.Context(), peerKey{}, PeerCred{UID: uid, PID: 1}))
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if allowed(0) != 200 || allowed(995) != 200 {
		t.Error("root and panel should have access")
	}
	if allowed(1000) != 403 {
		t.Error("foreign UID should receive 403")
	}
}

func TestServerAuthAndPassword(t *testing.T) {
	m, fr := setupAuth(t)
	s := NewServer(m)
	s.authFailDelay = 0
	h := s.routes()

	rec := do(t, h, "POST", "/v1/auth", `{"username":"moon","password":"`+goodPW+`"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"role":"admin"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "POST", "/v1/auth", `{"username":"moon","password":"zle"}`)
	if rec.Code != 401 || strings.Contains(rec.Body.String(), "moon") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if do(t, h, "POST", "/v1/auth", `{"username":"moon"}`).Code != 401 {
		t.Error("missing password should return 401")
	}
	if do(t, h, "POST", "/v1/auth", `{"username":"moon","password":"x","extra":1}`).Code != 400 {
		t.Error("unknown field should return 400")
	}

	do(t, h, "POST", "/v1/accounts", `{"name":"alice"}`)
	if rec := do(t, h, "PUT", "/v1/accounts/alice/password", `{"password":"Nowe-Haslo-456!"}`); rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if fr.passwords["alice"] != "Nowe-Haslo-456!" {
		t.Error("password was not set")
	}
	if do(t, h, "PUT", "/v1/accounts/alice/password", `{"password":"x"}`).Code != 400 {
		t.Error("short password should return 400")
	}
	if do(t, h, "PUT", "/v1/accounts/nikt1/password", `{"password":"Nowe-Haslo-456!"}`).Code != 404 {
		t.Error("missing account should return 404")
	}

	// Six failed attempts should return 429.
	for i := 0; i < 6; i++ {
		rec = do(t, h, "POST", "/v1/auth", `{"username":"moon","password":"zle"}`)
	}
	if rec.Code != 429 {
		t.Errorf("expected 429, got %d", rec.Code)
	}
}
