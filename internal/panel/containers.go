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

// All container operations are scoped to the account in the session (sess.User).
// The account name never comes from the request, so customers cannot access other users' containers.

// The terminal page needs local scripts (xterm.js) and a same-origin WebSocket.
// 'unsafe-inline' applies only to styles because xterm inserts <style> elements.
const terminalCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// commandText formats arguments for display, adding quotes where needed.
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
		return "running"
	case "activating":
		return "starting…"
	case "deactivating":
		return "stopping…"
	case "inactive":
		return "stopped"
	case "failed":
		return "failed"
	case "missing":
		return "no definition"
	}
	return "unknown"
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

// parseEnv reads NAME=value lines, ignoring empty lines and lines starting with #.
func parseEnv(text string) (map[string]string, error) {
	env := map[string]string{}
	for i, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("Environment variables, line %d: expected NAME=value.", i+1)
		}
		env[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return env, nil
}

func (s *Server) containersPage(w http.ResponseWriter, r *http.Request, sess *Session) {
	list, err := s.agent.ListContainers(r.Context(), sess.User)
	volumes, volumeErr := s.agent.ListSharedVolumes(r.Context(), sess.User)
	d := pageData{Title: "Containers", Containers: list, SharedVolumes: volumes, Form: map[string]string{"start": "on"}}
	if err != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(err)}
	}
	if volumeErr != nil {
		d.Flash = &flash{Kind: "err", Text: userMessage(volumeErr)}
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
		"name":          strings.TrimSpace(r.PostFormValue("name")),
		"image":         strings.TrimSpace(r.PostFormValue("image")),
		"env":           r.PostFormValue("env"),
		"data_path":     strings.TrimSpace(r.PostFormValue("data_path")),
		"shared_volume": strings.TrimSpace(r.PostFormValue("shared_volume")),
		"shared_target": strings.TrimSpace(r.PostFormValue("shared_target")),
		"command":       r.PostFormValue("command"),
	}
	if r.PostFormValue("interactive") == "on" {
		form["interactive"] = "on"
	}
	if r.PostFormValue("start") == "on" {
		form["start"] = "on"
	}
	if r.PostFormValue("shared_read_only") == "on" {
		form["shared_read_only"] = "on"
	}
	// On error, re-render the form with the submitted values instead of redirecting.
	fail := func(status int, msg string) {
		list, _ := s.agent.ListContainers(r.Context(), sess.User)
		volumes, err := s.agent.ListSharedVolumes(r.Context(), sess.User)
		if err != nil {
			status, msg = http.StatusBadGateway, userMessage(err)
		}
		s.render(w, status, "containers", sess, pageData{
			Title: "Containers", Containers: list, SharedVolumes: volumes, Form: form, Flash: &flash{Kind: "err", Text: msg},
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
	var sharedVolumes []agent.SharedVolumeMount
	if form["shared_volume"] != "" || form["shared_target"] != "" {
		if form["shared_volume"] == "" || form["shared_target"] == "" {
			fail(http.StatusBadRequest, "Select a shared volume and enter its container path.")
			return
		}
		sharedVolumes = append(sharedVolumes, agent.SharedVolumeMount{
			Name: form["shared_volume"], Target: form["shared_target"], ReadOnly: form["shared_read_only"] == "on",
		})
	}
	info, err := s.agent.CreateContainer(r.Context(), sess.User, agent.CreateContainerRequest{
		Name: form["name"], Image: form["image"], Env: env, DataPath: form["data_path"],
		SharedVolumes: sharedVolumes, Command: command, Interactive: form["interactive"] == "on",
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
	msg := "Created container " + info.Name + "."
	if form["start"] == "on" {
		msg += " Startup may take a while while the image downloads."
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
	domains, err := s.agent.ListDomains(r.Context(), sess.User)
	if err != nil {
		sess.setFlash("err", userMessage(err))
	}
	form := map[string]string{}
	form["container_port"] = "80"
	if len(domains) > 0 {
		form["domain"] = domains[0].Domain
	}
	if info.Public != nil {
		form["container_port"] = strconv.Itoa(int(info.Public.ContainerPort))
		for _, domain := range domains {
			suffix := "." + domain.Domain
			if strings.HasSuffix(info.Public.Hostname, suffix) {
				form["domain"] = domain.Domain
				form["subdomain"] = strings.TrimSuffix(info.Public.Hostname, suffix)
				break
			}
		}
	}
	s.render(w, http.StatusOK, "container", sess, pageData{
		Title: "Container " + info.Name, Container: info, Logs: logs,
		Domains: domains, Form: form,
		Refresh: info.State == "activating" || info.State == "deactivating",
	})
}

func (s *Server) containerPublic(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	port, err := strconv.ParseUint(strings.TrimSpace(r.PostFormValue("container_port")), 10, 16)
	if err != nil || port == 0 {
		sess.setFlash("err", "Enter a valid container port between 1 and 65535.")
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	info, err := s.agent.SetPublicAccess(r.Context(), sess.User, name, agent.SetPublicAccessRequest{
		ContainerPort: uint16(port),
		Domain:        strings.TrimSpace(r.PostFormValue("domain")),
		Subdomain:     strings.TrimSpace(r.PostFormValue("subdomain")),
	})
	if err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		if info.Public == nil {
			sess.setFlash("err", "Public access could not be configured.")
		} else {
			sess.setFlash("ok", "Public access enabled at "+info.Public.Scheme+"://"+info.Public.Hostname)
		}
	}
	http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *Server) containerPublicDelete(w http.ResponseWriter, r *http.Request, sess *Session) {
	name := r.PathValue("name")
	if err := s.agent.RemovePublicAccess(r.Context(), sess.User, name); err != nil {
		sess.setFlash("err", userMessage(err))
	} else {
		sess.setFlash("ok", "Public access removed.")
	}
	http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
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
		sess.setFlash("err", "To delete the container, enter its name in the confirmation field.")
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	if err := s.agent.DeleteContainer(r.Context(), sess.User, name, r.PostFormValue("purge_data") == "on"); err != nil {
		sess.setFlash("err", userMessage(err))
		http.Redirect(w, r, "/containers/"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	sess.setFlash("ok", "Deleted container "+name+".")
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
		sess.setFlash("err", "The container is not running. Start it to open a terminal.")
		http.Redirect(w, r, "/containers/"+url.PathEscape(info.Name), http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Security-Policy", terminalCSP)
	s.render(w, http.StatusOK, "shell", sess, pageData{Title: "Terminal: " + info.Name, Container: info})
}

func clampInt(s string, def, min, max int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return def
	}
	return n
}

// shellWS forwards the browser WebSocket to the agent's terminal. The panel does not interpret
// terminal data; it only enforces the session account and checks session validity while connected.
func (s *Server) shellWS(w http.ResponseWriter, r *http.Request, sess *Session) {
	if !sameOrigin(r) { // dodatkowo do kontroli Origin w bibliotece
		http.Error(w, "forbidden (cross-origin)", http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	q := r.URL.Query()
	up, err := s.agent.DialShell(r.Context(), sess.User, name, clampInt(q.Get("cols"), 80, 1, 500), clampInt(q.Get("rows"), 24, 1, 500))
	if err != nil {
		status, msg := http.StatusBadGateway, "Terminal is unavailable."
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
	down, err := websocket.Accept(w, r, nil) // Rejects foreign Origin values by default.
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
				s.sessions.touch(token) // Typing in the terminal keeps the session active.
				lastTouch = time.Now()
			}
			if err := dst.Write(ctx, typ, data); err != nil {
				errc <- err
				return
			}
		}
	}
	go pump(down, up, false) // Terminal output -> browser.
	go pump(up, down, true)  // klawisze i zmiana rozmiaru -> agent

	// Logging out or session expiration closes the terminal.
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
				cerr = websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "session expired"}
				break loop
			}
		}
	}

	code, reason := websocket.StatusNormalClosure, ""
	var ce websocket.CloseError
	if errors.As(cerr, &ce) {
		code, reason = ce.Code, ce.Reason
	}
	switch code { // These codes are reserved and must not be sent in a close frame.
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
