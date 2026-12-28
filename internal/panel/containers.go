package panel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// Wszystkie operacje na kontenerach dotyczą wyłącznie konta z sesji (sess.User).
// Nazwa konta nigdy nie pochodzi z żądania, więc klient nie sięgnie do cudzych kontenerów.

// terminalCSP: strona terminala potrzebuje skryptów własnych (xterm.js) i WebSocketu do
// tego samego originu. 'unsafe-inline' dotyczy tylko stylów: xterm wstawia elementy <style>.
const terminalCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// commandText zamienia listę argumentów na napis do wyświetlenia (z cudzysłowami tam, gdzie trzeba).
func commandText(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t'\"\\$`;&|<>()*?#~") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		q[i] = a
	}
	return strings.Join(q, " ")
}

func stateLabel(s string) string {
	switch s {
	case "active":
		return "działa"
	case "activating":
		return "uruchamianie…"
	case "deactivating":
		return "zatrzymywanie…"
	case "inactive":
		return "zatrzymany"
	case "failed":
		return "błąd"
	case "missing":
		return "brak definicji"
	}
	return "nieznany"
}

func stateClass(s string) string {
	switch s {
	case "active":
		return "st-ok"
	case "failed", "missing":
		return "st-bad"
	case "activating", "deactivating":
		return "st-wait"
	}
	return "st-off"
}

// parseEnv czyta linie NAZWA=wartość (puste i zaczynające się od # pomija).
func parseEnv(text string) (map[string]string, error) {
	env := map[string]string{}
	for i, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("Zmienne środowiskowe, linia %d: oczekiwano NAZWA=wartość.", i+1)
		}
		env[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return env, nil
}

func (s *Server) containersPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.ListContainers(r.Context(), sess.User)
	d := pageData{Title: "Kontenery", Containers: list, Form: map[string]string{"start": "on"}}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	for _, c := range list {
		if c.State == "activating" || c.State == "deactivating" {
			d.Refresh = true
		}
	}
	s.render(w, http.StatusOK, "containers", sess, d)
}

func (s *Server) containerCreate(w http.ResponseWriter, r *http.Request, sess *Session) {
	form := map[string]string{
		"name":      strings.TrimSpace(r.PostFormValue("name")),
		"image":     strings.TrimSpace(r.PostFormValue("image")),
		"env":       r.PostFormValue("env"),
		"data_path": strings.TrimSpace(r.PostFormValue("data_path")),
		"command":   r.PostFormValue("command"),
	}
	if r.PostFormValue("interactive") == "on" {
		form["interactive"] = "on"
	}
	if r.PostFormValue("start") == "on" {
		form["start"] = "on"
	}
	// przy błędzie pokazujemy formularz z wpisanymi wartościami zamiast przekierowania
	fail := func(status int, msg string) {
		list, _ := s.agent.ListContainers(r.Context(), sess.User)
		s.render(w, status, "containers", sess, pageData{
			Title: "Kontenery", Containers: list, Form: form, Flash: &flash{Kind: "err", Text: msg},
		})
	}
	env, err := parseEnv(form["env"])
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	command, err := agent.SplitCommand(form["command"])
	if err != nil {
		fail(http.StatusBadRequest, userMessage(&APIError{Status: http.StatusBadRequest, Message: err.Error()}))
		return
	}
	info, err := s.agent.CreateContainer(r.Context(), sess.User, agent.CreateContainerRequest{
		Name: form["name"], Image: form["image"], Env: env, DataPath: form["data_path"],
		Command: command, Interactive: form["interactive"] == "on",
		Start: form["start"] == "on",
	})
	if err != nil {
		status := http.StatusBadGateway
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusBadRequest || ae.Status == http.StatusConflict) {
			status = ae.Status
		}
		fail(status, userMessage(err))
		return
	}
	msg := "Utworzono kontener " + info.Name + "."
	if form["start"] == "on" {
		msg += " Uruchamianie może potrwać (pobieranie obrazu)."
	}
	sess.setFlash("ok", msg)
	http.Redirect(w, r, "/containers/"+url.PathEscape(info.Name), http.StatusSeeOther)
}

func (s *Server) containerPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	info, err := s.agent.GetContainer(r.Context(), sess.User, r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/containers", http.StatusSeeOther)
		return
	}
	logs, err := s.agent.ContainerLogs(r.Context(), sess.User, info.Name, 80)
	if err != nil || logs == nil {
		logs = &agent.ContainerLogs{}
	}
	s.render(w, http.StatusOK, "container", sess, pageData{
		Title: "Kontener " + info.Name, Container: info, Logs: logs,
		Refresh: info.State == "activating" || info.State == "deactivating",
	})
}

func (s *Server) containerAction(action, okMsg string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, sess *Session) {
		name := r.PathValue("name")
		if err := s.agent.ContainerAction(r.Context(), sess.User, name, action); err != nil {
			sess.setFlash("err", userMessage(err))
		} else {
			sess.setFlash("ok", okMsg)
		}
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
	}
}

func (s *Server) containerDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if r.PostFormValue("confirm_name") != name {
		sess.setFlash("err", "Aby usunąć kontener, wpisz jego nazwę w polu potwierdzenia.")
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	if err := s.agent.DeleteContainer(r.Context(), sess.User, name, r.PostFormValue("purge_data") == "on"); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Usunięto kontener "+name+".")
	http.Redirect(w, r, "/containers", http.StatusSeeOther)
}

// ---------- terminal ----------

func (s *Server) shellPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	info, err := s.agent.GetContainer(r.Context(), sess.User, r.PathValue("name"))
	if err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/containers", http.StatusSeeOther)
		return
	}
	if info.State != "active" {
		sess.setFlash("err", "Kontener nie działa. Uruchom go, aby otworzyć terminal.")
		http.Redirect(w, r, "/containers/"+url.PathEscape(info.Name), http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Security-Policy", terminalCSP)
	s.render(w, http.StatusOK, "shell", sess, pageData{Title: "Terminal " + info.Name, Container: info})
}

func clampInt(s string, def, min, max int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return def
	}
	return n
}

// shellWS przekazuje WebSocket przeglądarki do terminala w agencie. Panel nie interpretuje
// danych terminala; pilnuje tylko sesji, konta (z sesji) i ważności sesji w trakcie połączenia.
func (s *Server) shellWS(w http.ResponseWriter, r *http.Request, sess *Session) {
	if !sameOrigin(r) { // dodatkowo do kontroli Origin w bibliotece
		http.Error(w, "forbidden (cross-origin)", http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	q := r.URL.Query()
	up, err := s.agent.DialShell(r.Context(), sess.User, name, clampInt(q.Get("cols"), 80, 1, 500), clampInt(q.Get("rows"), 24, 1, 500))
	if err != nil {
		status, msg := http.StatusBadGateway, "Terminal jest niedostępny."
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusConflict || ae.Status == http.StatusBadRequest) {
			status, msg = ae.Status, ae.Message
		} else {
			log.Printf("terminal %s/%s: %v", sess.User, name, err)
		}
		http.Error(w, msg, status)
		return
	}
	defer up.CloseNow()
	down, err := websocket.Accept(w, r, nil) // domyślnie odrzuca obcy Origin
	if err != nil {
		return
	}
	defer down.CloseNow()
	down.SetReadLimit(64 << 10)

	token := ""
	if c, err := r.Cookie(cookieName); err == nil {
		token = c.Value
	}
	ctx := context.Background()
	errc := make(chan error, 2)
	pump := func(dst, src *websocket.Conn, userInput bool) {
		var lastTouch time.Time
		for {
			typ, data, err := src.Read(ctx)
			if err != nil {
				errc <- err
				return
			}
			if userInput && time.Since(lastTouch) > 30*time.Second {
				s.sessions.touch(token) // pisanie w terminalu podtrzymuje sesję
				lastTouch = time.Now()
			}
			if err := dst.Write(ctx, typ, data); err != nil {
				errc <- err
				return
			}
		}
	}
	go pump(down, up, false) // wyjście terminala -> przeglądarka
	go pump(up, down, true)  // klawisze i zmiana rozmiaru -> agent

	// wylogowanie lub wygaśnięcie sesji zamyka terminal
	tick := time.NewTicker(s.shellCheckEvery)
	defer tick.Stop()
	var cerr error
loop:
	for {
		select {
		case cerr = <-errc:
			break loop
		case <-tick.C:
			if !s.sessions.valid(token) {
				cerr = websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "sesja wygasła"}
				break loop
			}
		}
	}

	code, reason := websocket.StatusNormalClosure, ""
	var ce websocket.CloseError
	if errors.As(cerr, &ce) {
		code, reason = ce.Code, ce.Reason
	}
	switch code { // te kody są zarezerwowane i nie wolno ich wysyłać w ramce zamknięcia
	case websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure, websocket.StatusTLSHandshake:
		code = websocket.StatusNormalClosure
	}
	var wg sync.WaitGroup
	for _, c := range []*websocket.Conn{up, down} {
		wg.Add(1)
		go func(c *websocket.Conn) { defer wg.Done(); _ = c.Close(code, reason) }(c)
	}
	wg.Wait()
}
