package agent

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	list, err := s.mgr.ListContainers(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getContainer(w http.ResponseWriter, r *http.Request) {
	c, err := s.mgr.GetContainer(r.Context(), r.PathValue("name"), r.PathValue("c"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) setPublicAccess(w http.ResponseWriter, r *http.Request) {
	var req SetPublicAccessRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.mgr.SetPublicAccess(detached(r), r.PathValue("name"), r.PathValue("c"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) removePublicAccess(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RemovePublicAccess(detached(r), r.PathValue("name"), r.PathValue("c")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createContainer(w http.ResponseWriter, r *http.Request) {
	var req CreateContainerRequest
	if err := decode(w, r, &req, false); err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.mgr.CreateContainer(detached(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) containerAction(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.ContainerAction(detached(r), r.PathValue("name"), r.PathValue("c"), r.PathValue("action")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteContainer(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge_data") == "true"
	if err := s.mgr.DeleteContainer(detached(r), r.PathValue("name"), r.PathValue("c"), purge); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) containerLogs(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	logs, err := s.mgr.ContainerLogs(r.Context(), r.PathValue("name"), r.PathValue("c"), lines)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

func sizeParam(r *http.Request, key string, def int) uint16 {
	n, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil || n < 1 || n > 500 {
		return uint16(def)
	}
	return uint16(n)
}

type resizeMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// shell: WebSocket terminal in the container. Binary frames carry terminal bytes in both
// directions; a text frame {"type":"resize","cols":N,"rows":N} changes the window size.
// The session ends when the connection closes, the shell exits, the session is idle
// for ShellIdle, or ShellMax is reached. Always close via conn.Close (with a reason)
// because cancelling the I/O context would drop the connection without a close frame.
func (s *Server) shell(w http.ResponseWriter, r *http.Request) {
	account, name := r.PathValue("name"), r.PathValue("c")
	p, release, err := s.mgr.OpenShell(r.Context(), account, name, sizeParam(r, "cols", 80), sizeParam(r, "rows", 24))
	if err != nil {
		s.fail(w, err)
		return
	}
	defer release()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		p.Close()
		return
	}
	conn.SetReadLimit(64 << 10)
	peer, _ := peerFromContext(r.Context())
	log.Printf("shell: start account=%q container=%q peer(uid=%d pid=%d)", account, name, peer.UID, peer.PID)
	start := time.Now()
	ctx := context.Background() // tylko I/O; koniec sesji wymusza closeWith

	var (
		once     sync.Once
		reasonMu sync.Mutex
		reason   = "connection closed"
		over     = make(chan struct{})
	)
	closeWith := func(why string) {
		once.Do(func() {
			reasonMu.Lock()
			reason = why
			reasonMu.Unlock()
			go func() { _ = conn.Close(websocket.StatusNormalClosure, why) }()
		})
	}
	defer close(over)

	maxT := time.AfterFunc(s.mgr.cfg.ShellMax, func() { closeWith("limit czasu sesji") })
	defer maxT.Stop()
	idle := time.AfterFunc(s.mgr.cfg.ShellIdle, func() { closeWith("closed due to inactivity") })
	defer idle.Stop()

	// PTY -> WebSocket
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := p.Read(buf)
			if n > 0 {
				if conn.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// Close after the process exits, allowing time for any remaining output to arrive.
	go func() {
		select {
		case <-readerDone:
		case <-p.Done():
			select {
			case <-readerDone:
			case <-time.After(500 * time.Millisecond):
			}
		case <-over:
			return
		}
		closeWith("shell exited")
	}()

	// WebSocket -> PTY
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		idle.Reset(s.mgr.cfg.ShellIdle)
		switch typ {
		case websocket.MessageBinary:
			if _, err := p.Write(data); err != nil {
				closeWith("terminal write error")
			}
		case websocket.MessageText:
			var m resizeMsg
			if json.Unmarshal(data, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Cols <= 500 && m.Rows > 0 && m.Rows <= 500 {
				_ = p.Resize(uint16(m.Cols), uint16(m.Rows))
			}
		}
	}
	p.Close()
	conn.CloseNow()
	reasonMu.Lock()
	why := reason
	reasonMu.Unlock()
	log.Printf("shell: ended account=%q container=%q reason=%q duration=%s", account, name, why, time.Since(start).Round(time.Second))
}
