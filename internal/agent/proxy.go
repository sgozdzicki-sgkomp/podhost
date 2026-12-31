package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var dnsNameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var proxyPathRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

func validPublicDomain(domain string) bool {
	if len(domain) < 3 || len(domain) > 253 || strings.ToLower(domain) != domain ||
		strings.HasSuffix(domain, ".") || net.ParseIP(domain) != nil {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !dnsNameRe.MatchString(label) {
			return false
		}
	}
	return true
}

func validProxyPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path &&
		!strings.Contains(path, "..") && proxyPathRe.MatchString(path)
}

func publicHostname(subdomain, domain string) string {
	return subdomain + "." + domain
}

func (m *Manager) proxyEnabled() error {
	if m.cfg.ProxyType == "" || m.cfg.ProxyType == "none" {
		return conflictf("public application access is not configured; run the Podhost installer to select a reverse proxy")
	}
	return nil
}

type proxyRoute struct {
	PublicAccess
	TLSCert string
	TLSKey  string
}

func (m *Manager) proxyRoutes(containers []Container, domains map[string]DomainAssignment) ([]byte, error) {
	var entries []proxyRoute
	seenHosts, seenPorts := map[string]bool{}, map[uint16]bool{}
	for _, c := range containers {
		if c.Public == nil {
			continue
		}
		if !validPublicDomain(c.Public.Hostname) || c.Public.HostPort < m.cfg.ProxyPortStart ||
			c.Public.HostPort > m.cfg.ProxyPortEnd || c.Public.ContainerPort == 0 {
			return nil, fmt.Errorf("invalid public route registered for container %q", c.Name)
		}
		if seenHosts[c.Public.Hostname] || seenPorts[c.Public.HostPort] {
			return nil, fmt.Errorf("duplicate public route registered for container %q", c.Name)
		}
		seenHosts[c.Public.Hostname], seenPorts[c.Public.HostPort] = true, true
		route := proxyRoute{PublicAccess: *c.Public}
		if domain, ok := assignedDomainForHost(c.Public.Hostname, domains); ok {
			route.TLSCert, route.TLSKey = m.domainTLS(domain), domain.TLSKey
		} else if strings.HasSuffix(c.Public.Hostname, "."+m.cfg.PublicDomain) {
			route.TLSCert, route.TLSKey = m.cfg.ProxyTLSCert, m.cfg.ProxyTLSKey
		} else {
			return nil, fmt.Errorf("public route for container %q uses an unassigned domain", c.Name)
		}
		entries = append(entries, route)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Hostname < entries[j].Hostname })
	return renderProxyRoutesWithTLS(m.cfg, entries), nil
}

func renderProxyRoutes(cfg Config, entries []PublicAccess) []byte {
	routes := make([]proxyRoute, 0, len(entries))
	for _, entry := range entries {
		routes = append(routes, proxyRoute{PublicAccess: entry, TLSCert: cfg.ProxyTLSCert, TLSKey: cfg.ProxyTLSKey})
	}
	return renderProxyRoutesWithTLS(cfg, routes)
}

func renderProxyRoutesWithTLS(cfg Config, entries []proxyRoute) []byte {
	var b strings.Builder
	panelHost := "panel." + cfg.PublicDomain
	entries = append(entries, proxyRoute{
		PublicAccess: PublicAccess{Hostname: panelHost, HostPort: 8080},
		TLSCert: cfg.ProxyTLSCert, TLSKey: cfg.ProxyTLSKey,
	})
	switch cfg.ProxyType {
	case "caddy":
		for _, route := range entries {
			fmt.Fprintf(&b, "%s {\n", route.Hostname)
			if cfg.ProxyTLSMode == "internal" {
				b.WriteString("\ttls internal\n")
			}
			fmt.Fprintf(&b, "\treverse_proxy 127.0.0.1:%d\n}\n\n", route.HostPort)
		}
	case "nginx":
		for _, route := range entries {
			if route.TLSCert != "" {
				fmt.Fprintf(&b, "server {\n\tlisten 80;\n\tserver_name %s;\n\treturn 301 https://$host$request_uri;\n}\n\n", route.Hostname)
				fmt.Fprintf(&b, "server {\n\tlisten 443 ssl;\n\tserver_name %s;\n\tssl_certificate %s;\n\tssl_certificate_key %s;\n", route.Hostname, route.TLSCert, route.TLSKey)
			} else {
				fmt.Fprintf(&b, "server {\n\tlisten 80;\n\tserver_name %s;\n", route.Hostname)
			}
			fmt.Fprintf(&b, "\tlocation / {\n\t\tproxy_pass http://127.0.0.1:%d;\n", route.HostPort)
			b.WriteString("\t\tproxy_http_version 1.1;\n\t\tproxy_set_header Host $host;\n\t\tproxy_set_header X-Forwarded-For $remote_addr;\n\t\tproxy_set_header X-Forwarded-Proto $scheme;\n\t\tproxy_set_header Upgrade $http_upgrade;\n\t\tproxy_set_header Connection $podhost_connection_upgrade;\n\t}\n}\n\n")
		}
	case "apache":
		for _, route := range entries {
			if route.TLSCert != "" {
				fmt.Fprintf(&b, "<VirtualHost *:80>\n\tServerName %s\n\tRedirect permanent / https://%s/\n</VirtualHost>\n\n", route.Hostname, route.Hostname)
				fmt.Fprintf(&b, "<VirtualHost *:443>\n\tServerName %s\n\tSSLEngine on\n\tSSLCertificateFile %s\n\tSSLCertificateKeyFile %s\n\tRequestHeader unset X-Forwarded-For\n\tRequestHeader set X-Forwarded-Proto \"https\"\n", route.Hostname, route.TLSCert, route.TLSKey)
			} else {
				fmt.Fprintf(&b, "<VirtualHost *:80>\n\tServerName %s\n\tRequestHeader unset X-Forwarded-For\n\tRequestHeader set X-Forwarded-Proto \"http\"\n", route.Hostname)
			}
			fmt.Fprintf(&b, "\tProxyPreserveHost On\n\tProxyAddHeaders On\n\tProxyPass / http://127.0.0.1:%d/ upgrade=websocket\n\tProxyPassReverse / http://127.0.0.1:%d/\n</VirtualHost>\n\n", route.HostPort, route.HostPort)
		}
	}
	return []byte(b.String())
}

func (m *Manager) proxyValidationCommand() (string, []string, error) {
	switch m.cfg.ProxyType {
	case "caddy":
		return "caddy", []string{"validate", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"}, nil
	case "nginx":
		return "nginx", []string{"-t"}, nil
	case "apache":
		if m.cfg.ProxyService == "apache2" {
			return "apache2ctl", []string{"configtest"}, nil
		}
		return "httpd", []string{"-t"}, nil
	default:
		return "", nil, conflictf("unsupported reverse proxy %q", m.cfg.ProxyType)
	}
}

func (m *Manager) proxyService() (string, error) {
	if m.cfg.ProxyService != "" {
		return m.cfg.ProxyService, nil
	}
	switch m.cfg.ProxyType {
	case "caddy", "nginx":
		return m.cfg.ProxyType, nil
	case "apache":
		return "httpd", nil
	default:
		return "", conflictf("unsupported reverse proxy %q", m.cfg.ProxyType)
	}
}

func (m *Manager) syncProxyRoutes(ctx context.Context) error {
	return m.syncProxyRoutesFor(ctx, "", nil)
}

func (m *Manager) syncProxyRoutesFor(ctx context.Context, replacedAccount string, replacement []Container) error {
	if err := m.proxyEnabled(); err != nil {
		return err
	}
	accounts, err := m.store.list()
	if err != nil {
		return fmt.Errorf("listing accounts for proxy configuration: %w", err)
	}
	var containers []Container
	domains := map[string]DomainAssignment{}
	for _, account := range accounts {
		for _, domain := range account.Domains {
			domains[domain.Domain] = domain
		}
		if account.Name == replacedAccount {
			containers = append(containers, replacement...)
			continue
		}
		list, err := m.containers.load(account.Name)
		if err != nil {
			return fmt.Errorf("loading containers for proxy configuration: %w", err)
		}
		containers = append(containers, list...)
	}
	data, err := m.proxyRoutes(containers, domains)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.cfg.ProxyRoutesFile), 0o755); err != nil {
		return fmt.Errorf("creating reverse proxy route directory: %w", err)
	}
	old, mode, err := readFileIfExists(m.cfg.ProxyRoutesFile)
	if err != nil {
		return err
	}
	if bytes.Equal(old, data) {
		return nil
	}
	if err := writeFileAtomic(m.cfg.ProxyRoutesFile, data, mode); err != nil {
		return fmt.Errorf("writing reverse proxy routes: %w", err)
	}
	restore := func() error {
		if old == nil {
			if err := os.Remove(m.cfg.ProxyRoutesFile); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		return writeFileAtomic(m.cfg.ProxyRoutesFile, old, mode)
	}
	binary, args, err := m.proxyValidationCommand()
	if err != nil {
		_ = restore()
		return err
	}
	if _, err := m.cmd(ctx, binary, args...); err != nil {
		restoreErr := restore()
		return fmt.Errorf("validating reverse proxy configuration: %w (restore error: %v)", err, restoreErr)
	}
	service, err := m.proxyService()
	if err != nil {
		_ = restore()
		return err
	}
	if _, err := m.cmd(ctx, "systemctl", "reload", service); err != nil {
		restoreErr := restore()
		if restoreErr == nil {
			_, _ = m.cmd(ctx, binary, args...)
			_, _ = m.cmd(ctx, "systemctl", "reload", service)
		}
		return fmt.Errorf("reloading reverse proxy: %w (restore error: %v)", err, restoreErr)
	}
	return nil
}

func (m *Manager) ReconcileProxyRoutes(ctx context.Context) error {
	return m.syncProxyRoutes(ctx)
}

func (m *Manager) allocateProxyPort(account string) (uint16, error) {
	accounts, err := m.store.list()
	if err != nil {
		return 0, err
	}
	used := map[uint16]bool{}
	accountCount := 0
	for _, candidate := range accounts {
		list, err := m.containers.load(candidate.Name)
		if err != nil {
			return 0, err
		}
		for _, c := range list {
			if c.Public == nil {
				continue
			}
			used[c.Public.HostPort] = true
			if candidate.Name == account {
				accountCount++
			}
		}
	}
	if accountCount >= m.cfg.ProxyMaxPerAccount {
		return 0, conflictf("this account has reached its public endpoint limit (%d); ask the administrator to increase it", m.cfg.ProxyMaxPerAccount)
	}
	for port := uint32(m.cfg.ProxyPortStart); port <= uint32(m.cfg.ProxyPortEnd); port++ {
		if used[uint16(port)] {
			continue
		}
		listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		_ = listener.Close()
		return uint16(port), nil
	}
	return 0, conflictf("the reverse proxy port pool is exhausted; ask the administrator to expand it")
}

func (m *Manager) SetPublicAccess(ctx context.Context, account, name string, req SetPublicAccessRequest) (*ContainerInfo, error) {
	if err := m.proxyEnabled(); err != nil {
		return nil, err
	}
	if req.ContainerPort == 0 {
		return nil, invalidf("container port must be between 1 and 65535")
	}
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	defer m.lockAccount(account)()
	acc, container, err := m.findOwned(account, name)
	if err != nil {
		return nil, err
	}
	domainName := strings.TrimSpace(req.Domain)
	subdomain := strings.TrimSpace(req.Subdomain)
	if domainName == "" && container.Public != nil {
		for _, domain := range acc.Domains {
			if strings.HasSuffix(container.Public.Hostname, "."+domain.Domain) {
				domainName = domain.Domain
				if subdomain == "" {
					subdomain = strings.TrimSuffix(container.Public.Hostname, "."+domain.Domain)
				}
				break
			}
		}
		if domainName == "" && strings.HasSuffix(container.Public.Hostname, "."+m.cfg.PublicDomain) {
			domainName = m.cfg.PublicDomain
			if subdomain == "" {
				subdomain = strings.TrimSuffix(container.Public.Hostname, "."+domainName)
			}
		}
	}
	if domainName == "" {
		if len(acc.Domains) > 0 {
			domainName = acc.Domains[0].Domain
		} else {
			domainName = m.cfg.PublicDomain
		}
	}
	domain := DomainAssignment{Domain: domainName}
	assigned := domainName == m.cfg.PublicDomain && validPublicDomain(m.cfg.PublicDomain)
	for _, candidate := range acc.Domains {
		if candidate.Domain == domainName {
			domain, assigned = candidate, true
			break
		}
	}
	if !assigned {
		return nil, invalidf("domain %q is not assigned to this account", domainName)
	}
	if subdomain == "" {
		subdomain = container.Name
		if domainName == m.cfg.PublicDomain {
			subdomain += "-u" + strconv.Itoa(acc.UID)
		}
	}
	if !dnsNameRe.MatchString(subdomain) {
		return nil, invalidf("subdomain must be a lowercase DNS label (letters, digits, and hyphens)")
	}
	hostname := publicHostname(subdomain, domainName)
	if !validPublicDomain(hostname) {
		return nil, invalidf("generated hostname is too long or invalid")
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return nil, err
	}
	old := container
	if container.Public != nil {
		existing := *container.Public
		container.Public = &existing
	}
	if container.Public == nil {
		port, err := m.allocateProxyPort(account)
		if err != nil {
			return nil, err
		}
		container.Public = &PublicAccess{
			Hostname: hostname,
			HostPort: port,
		}
	} else {
		container.Public.Hostname = hostname
	}
	container.Public.ContainerPort = req.ContainerPort
	container.Public.Scheme = m.domainScheme(domain)
	wasActive := m.unitStates(ctx, acc, []Container{old})[unitService(name)].state == "active"
	if err := m.installUnit(ctx, acc, container); err != nil {
		return nil, err
	}
	list, err := m.containers.load(account)
	if err != nil {
		_ = m.installUnit(ctx, acc, old)
		return nil, err
	}
	i := findContainer(list, name)
	if i < 0 {
		_ = m.installUnit(ctx, acc, old)
		return nil, fmt.Errorf("%w: container %q", ErrNotFound, name)
	}
	list[i] = container
	if err := m.containers.save(account, list); err != nil {
		_ = m.installUnit(ctx, acc, old)
		return nil, err
	}
	rollback := func(cause error) (*ContainerInfo, error) {
		list[i] = old
		saveErr := m.containers.save(account, list)
		unitErr := m.installUnit(ctx, acc, old)
		if wasActive {
			_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "restart", "--no-block", unitService(name))
		}
		proxyErr := m.syncProxyRoutes(ctx)
		return nil, fmt.Errorf("%w (rollback errors: registry=%v unit=%v proxy=%v)", cause, saveErr, unitErr, proxyErr)
	}
	if wasActive {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "restart", "--no-block", unitService(name)); err != nil {
			return rollback(fmt.Errorf("restarting container with public access: %w", err))
		}
	}
	if err := m.syncProxyRoutes(ctx); err != nil {
		return rollback(err)
	}
	return m.containerInfo(ctx, acc, container), nil
}

func (m *Manager) domainScheme(domain DomainAssignment) string {
	if m.cfg.ProxyType == "caddy" || m.domainTLS(domain) != "" {
		return "https"
	}
	return "http"
}

func (m *Manager) RemovePublicAccess(ctx context.Context, account, name string) error {
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	defer m.lockAccount(account)()
	acc, container, err := m.findOwned(account, name)
	if err != nil {
		return err
	}
	if container.Public == nil {
		return nil
	}
	if err := m.ensureUserManager(ctx, acc.UID); err != nil {
		return err
	}
	old := container
	container.Public = nil
	wasActive := m.unitStates(ctx, acc, []Container{old})[unitService(name)].state == "active"
	if err := m.installUnit(ctx, acc, container); err != nil {
		return err
	}
	list, err := m.containers.load(account)
	if err != nil {
		_ = m.installUnit(ctx, acc, old)
		return err
	}
	i := findContainer(list, name)
	if i < 0 {
		_ = m.installUnit(ctx, acc, old)
		return fmt.Errorf("%w: container %q", ErrNotFound, name)
	}
	list[i] = container
	if err := m.containers.save(account, list); err != nil {
		_ = m.installUnit(ctx, acc, old)
		return err
	}
	rollback := func(cause error) error {
		list[i] = old
		saveErr := m.containers.save(account, list)
		unitErr := m.installUnit(ctx, acc, old)
		if wasActive {
			_, _ = m.userCmd(ctx, acc, "", "systemctl", "--user", "restart", "--no-block", unitService(name))
		}
		proxyErr := m.syncProxyRoutes(ctx)
		return fmt.Errorf("%w (rollback errors: registry=%v unit=%v proxy=%v)", cause, saveErr, unitErr, proxyErr)
	}
	if wasActive {
		if _, err := m.userCmd(ctx, acc, "", "systemctl", "--user", "restart", "--no-block", unitService(name)); err != nil {
			return rollback(fmt.Errorf("restarting container after removing public access: %w", err))
		}
	}
	if err := m.syncProxyRoutes(ctx); err != nil {
		return rollback(err)
	}
	return nil
}
