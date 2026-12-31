package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

var accountNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
var containerNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)

type shellResize struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type shellFrame struct {
	typ  websocket.MessageType
	data []byte
}

func runShell(server, username, container string) error {
	base, err := url.Parse(strings.TrimSpace(server))
	if err != nil || base.Scheme != "https" || base.Host == "" || (base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.Fragment != "" || base.User != nil {
		return errors.New("--server must be an HTTPS origin, for example https://panel.example")
	}
	if !accountNameRe.MatchString(username) || !containerNameRe.MatchString(container) {
		return errors.New("invalid account or container name")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("password input requires an interactive terminal")
	}

	fmt.Fprint(os.Stderr, "Account password: ")
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	defer clear(password)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("reading account password: %w", err)
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("creating session cookie jar: %w", err)
	}
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	loginURL := *base
	loginURL.Path = "/login"
	form := url.Values{"username": {username}, "password": {string(password)}}
	loginCtx, cancelLogin := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelLogin()
	loginReq, err := http.NewRequestWithContext(loginCtx, http.MethodPost, loginURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("creating sign-in request: %w", err)
	}
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(loginReq)
	if err != nil {
		return fmt.Errorf("signing in to Podhost: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		return fmt.Errorf("Podhost sign-in failed (HTTP %d)", resp.StatusCode)
	}
	hasSession := false
	for _, cookie := range jar.Cookies(&loginURL) {
		if cookie.Name == "podhost_session" && cookie.Value != "" {
			hasSession = true
			break
		}
	}
	if !hasSession {
		return errors.New("Podhost sign-in did not create a session cookie")
	}

	wsURL := *base
	wsURL.Scheme = "wss"
	wsURL.Path = "/containers/" + container + "/shell/ws"
	wsURL.RawQuery = "cols=80&rows=24"
	if cols, rows, err := term.GetSize(int(os.Stdin.Fd())); err == nil {
		wsURL.RawQuery = fmt.Sprintf("cols=%d&rows=%d", cols, rows)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL.String(), &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		return fmt.Errorf("connecting to container terminal: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 10)

	state, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return fmt.Errorf("enabling terminal raw mode: %w", err)
	}
	defer func() { _ = term.Restore(int(os.Stdin.Fd()), state) }()

	outgoing := make(chan shellFrame, 16)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, readErr := os.Stdin.Read(buf)
			if n > 0 {
				frame := shellFrame{typ: websocket.MessageBinary, data: append([]byte(nil), buf[:n]...)}
				select {
				case outgoing <- frame:
				case <-ctx.Done():
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	stopResize := watchTerminalResize(ctx, func() {
		cols, rows, err := term.GetSize(int(os.Stdin.Fd()))
		if err != nil {
			return
		}
		data, _ := json.Marshal(shellResize{Type: "resize", Cols: cols, Rows: rows})
		select {
		case outgoing <- shellFrame{typ: websocket.MessageText, data: data}:
		case <-ctx.Done():
		}
	})
	defer func() {
		cancel()
		stopResize()
	}()

	writerDone := make(chan error, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				writerDone <- ctx.Err()
				return
			case frame := <-outgoing:
				if err := conn.Write(ctx, frame.typ, frame.data); err != nil {
					writerDone <- err
					cancel()
					return
				}
			}
		}
	}()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			cancel()
			select {
			case writeErr := <-writerDone:
				if writeErr != nil && !errors.Is(writeErr, context.Canceled) {
					return fmt.Errorf("writing to terminal: %w", writeErr)
				}
			default:
			}
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return fmt.Errorf("terminal connection closed: %w", err)
		}
		if err := writeAll(os.Stdout, data); err != nil {
			cancel()
			return fmt.Errorf("writing terminal output: %w", err)
		}
	}
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
