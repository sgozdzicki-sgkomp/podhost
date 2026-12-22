// Package panel to nieuprzywilejowana warstwa WWW: sesje, formularze, widoki.
// Wszystkie operacje na systemie wykonuje podhost-agent; panel jest tylko jego klientem.
package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/example/podhost/internal/agent"
)

// Agent to API agenta używane przez panel (interfejs ułatwia testy).
type Agent interface {
	Healthy(ctx context.Context) error
	Authenticate(ctx context.Context, username, password string) (*agent.Identity, error)
	List(ctx context.Context) ([]*agent.Account, error)
	Get(ctx context.Context, name string) (*agent.Account, error)
	Create(ctx context.Context, req agent.CreateRequest) (*agent.Account, error)
	Adopt(ctx context.Context, name string, lim agent.Limits) (*agent.Account, error)
	SetLimits(ctx context.Context, name string, lim agent.Limits) (*agent.Account, error)
	SetPassword(ctx context.Context, name, password string) error
	Delete(ctx context.Context, name string, purge bool) error
}

// APIError to odpowiedź błędu z agenta.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("agent: %d %s", e.Status, e.Message) }

// Client rozmawia z agentem po gnieździe unixowym.
type Client struct{ hc *http.Client }

func NewClient(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{hc: &http.Client{Transport: tr, Timeout: 90 * time.Second}}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *Client) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.do(ctx, "GET", "/healthz", nil, nil)
}

func (c *Client) Authenticate(ctx context.Context, username, password string) (*agent.Identity, error) {
	var id agent.Identity
	err := c.do(ctx, "POST", "/v1/auth", map[string]string{"username": username, "password": password}, &id)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func (c *Client) List(ctx context.Context) ([]*agent.Account, error) {
	var out []*agent.Account
	return out, c.do(ctx, "GET", "/v1/accounts", nil, &out)
}

func (c *Client) Get(ctx context.Context, name string) (*agent.Account, error) {
	var a agent.Account
	if err := c.do(ctx, "GET", "/v1/accounts/"+url.PathEscape(name), nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *Client) Create(ctx context.Context, req agent.CreateRequest) (*agent.Account, error) {
	var a agent.Account
	if err := c.do(ctx, "POST", "/v1/accounts", req, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *Client) Adopt(ctx context.Context, name string, lim agent.Limits) (*agent.Account, error) {
	var a agent.Account
	err := c.do(ctx, "POST", "/v1/accounts/"+url.PathEscape(name)+"/adopt", agent.AdoptRequest{Limits: lim}, &a)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *Client) SetLimits(ctx context.Context, name string, lim agent.Limits) (*agent.Account, error) {
	var a agent.Account
	if err := c.do(ctx, "PUT", "/v1/accounts/"+url.PathEscape(name)+"/limits", lim, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (c *Client) SetPassword(ctx context.Context, name, password string) error {
	return c.do(ctx, "PUT", "/v1/accounts/"+url.PathEscape(name)+"/password", map[string]string{"password": password}, nil)
}

func (c *Client) Delete(ctx context.Context, name string, purge bool) error {
	p := "/v1/accounts/" + url.PathEscape(name)
	if purge {
		p += "?purge=true"
	}
	return c.do(ctx, "DELETE", p, nil, nil)
}
