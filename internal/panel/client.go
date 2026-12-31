// Package panel implements the unprivileged web layer: sessions, forms, and views.
// podhost-agent performs all system operations; the panel is only its client.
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
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// Agent is the agent API used by the panel (the interface also supports testing).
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

	ListDomains(ctx context.Context, account string) ([]agent.DomainInfo, error)
	AssignDomain(ctx context.Context, account string, req agent.AssignDomainRequest) (*agent.Account, error)
	RemoveDomain(ctx context.Context, account, domain string) error

	ListSharedVolumes(ctx context.Context, account string) ([]agent.SharedVolume, error)
	CreateSharedVolume(ctx context.Context, account string, req agent.CreateSharedVolumeRequest) (*agent.SharedVolume, error)
	DeleteSharedVolume(ctx context.Context, account, name string) error

	ListAppTemplates(ctx context.Context, account string) ([]agent.AppTemplate, error)
	SaveAppTemplate(ctx context.Context, account string, req agent.SaveTemplateRequest) (*agent.AppTemplate, error)
	DeleteAppTemplate(ctx context.Context, account, name string) error

	ListContainers(ctx context.Context, account string) ([]agent.ContainerInfo, error)
	GetContainer(ctx context.Context, account, name string) (*agent.ContainerInfo, error)
	SetPublicAccess(ctx context.Context, account, name string, req agent.SetPublicAccessRequest) (*agent.ContainerInfo, error)
	RemovePublicAccess(ctx context.Context, account, name string) error
	CreateContainer(ctx context.Context, account string, req agent.CreateContainerRequest) (*agent.ContainerInfo, error)
	ContainerAction(ctx context.Context, account, name, action string) error
	DeleteContainer(ctx context.Context, account, name string, purgeData bool) error
	ContainerLogs(ctx context.Context, account, name string, lines int) (*agent.ContainerLogs, error)
	ListProjects(ctx context.Context, account string) ([]agent.ProjectInfo, error)
	GetProject(ctx context.Context, account, name string) (*agent.ProjectInfo, error)
	CreateProject(ctx context.Context, account string, req agent.CreateProjectRequest) (*agent.ProjectInfo, error)
	UpdateProject(ctx context.Context, account, name string, req agent.UpdateProjectRequest) (*agent.ProjectInfo, error)
	ProjectAction(ctx context.Context, account, name, action string) error
	DeleteProject(ctx context.Context, account, name string, purgeData bool) error
	// DialShell opens a WebSocket to a container terminal through the agent socket.
	DialShell(ctx context.Context, account, name string, cols, rows int) (*websocket.Conn, error)
}

// APIError represents an error response from the agent.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("agent: %d %s", e.Status, e.Message) }

// Client communicates with the agent over a Unix socket.
type Client struct {
	hc *http.Client // Regular requests with a timeout.
	ws *http.Client // handshake WebSocket: ten sam transport, bez limitu czasu
}

func NewClient(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{
		hc: &http.Client{Transport: tr, Timeout: 90 * time.Second},
		ws: &http.Client{Transport: tr},
	}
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

func (c *Client) ListDomains(ctx context.Context, account string) ([]agent.DomainInfo, error) {
	var out []agent.DomainInfo
	p := "/v1/accounts/" + url.PathEscape(account) + "/domains"
	return out, c.do(ctx, "GET", p, nil, &out)
}

func (c *Client) AssignDomain(ctx context.Context, account string, req agent.AssignDomainRequest) (*agent.Account, error) {
	var out agent.Account
	p := "/v1/accounts/" + url.PathEscape(account) + "/domains"
	if err := c.do(ctx, "POST", p, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RemoveDomain(ctx context.Context, account, domain string) error {
	p := "/v1/accounts/" + url.PathEscape(account) + "/domains/" + url.PathEscape(domain)
	return c.do(ctx, "DELETE", p, nil, nil)
}

func (c *Client) Delete(ctx context.Context, name string, purge bool) error {
	p := "/v1/accounts/" + url.PathEscape(name)
	if purge {
		p += "?purge=true"
	}
	return c.do(ctx, "DELETE", p, nil, nil)
}

func (c *Client) ListSharedVolumes(ctx context.Context, account string) ([]agent.SharedVolume, error) {
	var out []agent.SharedVolume
	p := "/v1/accounts/" + url.PathEscape(account) + "/shared-volumes"
	return out, c.do(ctx, "GET", p, nil, &out)
}

func (c *Client) CreateSharedVolume(ctx context.Context, account string, req agent.CreateSharedVolumeRequest) (*agent.SharedVolume, error) {
	var out agent.SharedVolume
	p := "/v1/accounts/" + url.PathEscape(account) + "/shared-volumes"
	if err := c.do(ctx, "POST", p, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteSharedVolume(ctx context.Context, account, name string) error {
	p := "/v1/accounts/" + url.PathEscape(account) + "/shared-volumes/" + url.PathEscape(name)
	return c.do(ctx, "DELETE", p, nil, nil)
}

func (c *Client) ListAppTemplates(ctx context.Context, account string) ([]agent.AppTemplate, error) {
	var out []agent.AppTemplate
	p := "/v1/accounts/" + url.PathEscape(account) + "/app-templates"
	return out, c.do(ctx, "GET", p, nil, &out)
}

func (c *Client) SaveAppTemplate(ctx context.Context, account string, req agent.SaveTemplateRequest) (*agent.AppTemplate, error) {
	var out agent.AppTemplate
	p := "/v1/accounts/" + url.PathEscape(account) + "/app-templates"
	if err := c.do(ctx, "POST", p, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteAppTemplate(ctx context.Context, account, name string) error {
	p := "/v1/accounts/" + url.PathEscape(account) + "/app-templates/" + url.PathEscape(name)
	return c.do(ctx, "DELETE", p, nil, nil)
}

func containerPath(account, name string) string {
	return "/v1/accounts/" + url.PathEscape(account) + "/containers/" + url.PathEscape(name)
}

func (c *Client) ListContainers(ctx context.Context, account string) ([]agent.ContainerInfo, error) {
	var out []agent.ContainerInfo
	return out, c.do(ctx, "GET", "/v1/accounts/"+url.PathEscape(account)+"/containers", nil, &out)
}

func (c *Client) GetContainer(ctx context.Context, account, name string) (*agent.ContainerInfo, error) {
	var out agent.ContainerInfo
	if err := c.do(ctx, "GET", containerPath(account, name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SetPublicAccess(ctx context.Context, account, name string, req agent.SetPublicAccessRequest) (*agent.ContainerInfo, error) {
	var out agent.ContainerInfo
	p := containerPath(account, name) + "/public"
	if err := c.do(ctx, "PUT", p, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RemovePublicAccess(ctx context.Context, account, name string) error {
	return c.do(ctx, "DELETE", containerPath(account, name)+"/public", nil, nil)
}

func (c *Client) CreateContainer(ctx context.Context, account string, req agent.CreateContainerRequest) (*agent.ContainerInfo, error) {
	var out agent.ContainerInfo
	if err := c.do(ctx, "POST", "/v1/accounts/"+url.PathEscape(account)+"/containers", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ContainerAction(ctx context.Context, account, name, action string) error {
	return c.do(ctx, "POST", containerPath(account, name)+"/"+url.PathEscape(action), nil, nil)
}

func (c *Client) DeleteContainer(ctx context.Context, account, name string, purgeData bool) error {
	p := containerPath(account, name)
	if purgeData {
		p += "?purge_data=true"
	}
	return c.do(ctx, "DELETE", p, nil, nil)
}

func (c *Client) ContainerLogs(ctx context.Context, account, name string, lines int) (*agent.ContainerLogs, error) {
	var out agent.ContainerLogs
	if err := c.do(ctx, "GET", containerPath(account, name)+"/logs?lines="+strconv.Itoa(lines), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DialShell connects to a container terminal. Agent handshake errors (for example, 409
// "container is not running") are returned as *APIError so the panel can display them.
func (c *Client) DialShell(ctx context.Context, account, name string, cols, rows int) (*websocket.Conn, error) {
	u := "ws://agent" + containerPath(account, name) + "/shell?cols=" + strconv.Itoa(cols) + "&rows=" + strconv.Itoa(rows)
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.ws})
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			var e struct {
				Error string `json:"error"`
			}
			if resp.Body != nil {
				_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
			}
			return nil, &APIError{Status: resp.StatusCode, Message: e.Error}
		}
		return nil, err
	}
	conn.SetReadLimit(1 << 20)
	return conn, nil
}

func projectPath(account, name string) string {
	return "/v1/accounts/" + url.PathEscape(account) + "/projects/" + url.PathEscape(name)
}

func (c *Client) ListProjects(ctx context.Context, account string) ([]agent.ProjectInfo, error) {
	var out []agent.ProjectInfo
	return out, c.do(ctx, "GET", "/v1/accounts/"+url.PathEscape(account)+"/projects", nil, &out)
}

func (c *Client) GetProject(ctx context.Context, account, name string) (*agent.ProjectInfo, error) {
	var out agent.ProjectInfo
	if err := c.do(ctx, "GET", projectPath(account, name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateProject(ctx context.Context, account string, req agent.CreateProjectRequest) (*agent.ProjectInfo, error) {
	var out agent.ProjectInfo
	if err := c.do(ctx, "POST", "/v1/accounts/"+url.PathEscape(account)+"/projects", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateProject(ctx context.Context, account, name string, req agent.UpdateProjectRequest) (*agent.ProjectInfo, error) {
	var out agent.ProjectInfo
	if err := c.do(ctx, "PUT", projectPath(account, name), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectAction(ctx context.Context, account, name, action string) error {
	return c.do(ctx, "POST", projectPath(account, name)+"/"+url.PathEscape(action), nil, nil)
}

func (c *Client) DeleteProject(ctx context.Context, account, name string, purgeData bool) error {
	p := projectPath(account, name)
	if purgeData {
		p += "?purge_data=true"
	}
	return c.do(ctx, "DELETE", p, nil, nil)
}
