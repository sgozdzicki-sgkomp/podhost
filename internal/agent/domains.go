package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"time"
)

const maxAccountDomains = 20

type DomainAssignment struct {
	Domain  string `json:"domain"`
	TLSCert string `json:"tls_cert,omitempty"`
	TLSKey  string `json:"tls_key,omitempty"`
}

type DomainInfo struct {
	Domain  string `json:"domain"`
	HTTPS   bool   `json:"https"`
	Default bool   `json:"default,omitempty"`
}

type AssignDomainRequest struct {
	Domain  string `json:"domain"`
	TLSCert string `json:"tls_cert,omitempty"`
	TLSKey  string `json:"tls_key,omitempty"`
}

func validateDomainAssignment(cfg Config, req AssignDomainRequest) (DomainAssignment, error) {
	req.Domain = strings.TrimSuffix(strings.TrimSpace(req.Domain), ".")
	req.TLSCert = strings.TrimSpace(req.TLSCert)
	req.TLSKey = strings.TrimSpace(req.TLSKey)
	if !validPublicDomain(req.Domain) {
		return DomainAssignment{}, invalidf("domain must be a lowercase DNS name with at least two labels")
	}
	if (req.TLSCert == "") != (req.TLSKey == "") {
		return DomainAssignment{}, invalidf("provide both a TLS certificate and private key, or leave both empty")
	}
	if cfg.ProxyType == "caddy" && req.TLSCert != "" {
		return DomainAssignment{}, invalidf("Caddy manages certificates automatically; do not assign certificate paths")
	}
	d := DomainAssignment{Domain: req.Domain, TLSCert: req.TLSCert, TLSKey: req.TLSKey}
	if d.TLSCert != "" {
		if !validProxyPath(d.TLSCert) || !validProxyPath(d.TLSKey) {
			return DomainAssignment{}, invalidf("certificate and key paths must be safe absolute paths")
		}
		certPEM, err := os.ReadFile(d.TLSCert)
		if err != nil {
			return DomainAssignment{}, fmt.Errorf("reading domain certificate: %w", err)
		}
		keyPEM, err := os.ReadFile(d.TLSKey)
		if err != nil {
			return DomainAssignment{}, fmt.Errorf("reading domain private key: %w", err)
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return DomainAssignment{}, invalidf("domain certificate and private key do not match: %v", err)
		}
		cert, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return DomainAssignment{}, invalidf("invalid domain certificate: %v", err)
		}
		now := time.Now()
		if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
			return DomainAssignment{}, invalidf("domain certificate is not currently valid")
		}
		if err := cert.VerifyHostname("podhost-check." + d.Domain); err != nil {
			return DomainAssignment{}, invalidf("domain certificate must cover *.%s: %v", d.Domain, err)
		}
	}
	return d, nil
}

func (m *Manager) ListDomains(account string) ([]DomainInfo, error) {
	acc, err := m.store.get(account)
	if err != nil {
		return nil, err
	}
	out := make([]DomainInfo, 0, len(acc.Domains)+1)
	if m.cfg.ProxyType != "" && m.cfg.ProxyType != "none" && validPublicDomain(m.cfg.PublicDomain) {
		defaultDomain := DomainAssignment{Domain: m.cfg.PublicDomain}
		out = append(out, DomainInfo{
			Domain: m.cfg.PublicDomain, HTTPS: m.cfg.ProxyType == "caddy" || m.domainTLS(defaultDomain) != "", Default: true,
		})
	}
	for _, d := range acc.Domains {
		if len(out) > 0 && d.Domain == out[0].Domain {
			out[0].HTTPS = m.cfg.ProxyType == "caddy" || m.domainTLS(d) != ""
			continue
		}
		out = append(out, DomainInfo{Domain: d.Domain, HTTPS: m.domainTLS(d) != "" || m.cfg.ProxyType == "caddy"})
	}
	return out, nil
}

func assignedDomainForHost(host string, domains map[string]DomainAssignment) (DomainAssignment, bool) {
	var match DomainAssignment
	for domain, assignment := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			if len(domain) > len(match.Domain) {
				match = assignment
			}
		}
	}
	return match, match.Domain != ""
}

func (m *Manager) AssignDomain(_ context.Context, account string, req AssignDomainRequest) (*Account, error) {
	if err := m.proxyEnabled(); err != nil {
		return nil, err
	}
	d, err := validateDomainAssignment(m.cfg, req)
	if err != nil {
		return nil, err
	}
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.lockAccount(account)()
	if d.Domain == m.cfg.PublicDomain {
		return nil, conflictf("domain %q is already shared as the default application domain", d.Domain)
	}
	acc, err := m.store.get(account)
	if err != nil {
		return nil, err
	}
	if len(acc.Domains) >= maxAccountDomains {
		return nil, conflictf("an account can have at most %d assigned domains", maxAccountDomains)
	}
	accounts, err := m.store.list()
	if err != nil {
		return nil, err
	}
	for _, other := range accounts {
		for _, assigned := range other.Domains {
			if assigned.Domain == d.Domain {
				if other.Name == account {
					return nil, conflictf("domain %q is already assigned to this account", d.Domain)
				}
				return nil, conflictf("domain %q is already assigned to account %q", d.Domain, other.Name)
			}
		}
	}
	acc.Domains = append(acc.Domains, d)
	if err := m.store.save(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

func (m *Manager) RemoveDomain(ctx context.Context, account, domain string) error {
	m.exposureMu.Lock()
	defer m.exposureMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.lockAccount(account)()
	acc, err := m.store.get(account)
	if err != nil {
		return err
	}
	index := -1
	for i := range acc.Domains {
		if acc.Domains[i].Domain == domain {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("%w: domain %q", ErrNotFound, domain)
	}
	containers, err := m.containers.load(account)
	if err != nil {
		return err
	}
	suffix := "." + domain
	for _, c := range containers {
		if c.Public != nil && strings.HasSuffix(c.Public.Hostname, suffix) {
			return conflictf("domain %q is used by public container %q; remove or change its public hostname first", domain, c.Name)
		}
	}
	acc.Domains = append(acc.Domains[:index], acc.Domains[index+1:]...)
	return m.store.save(acc)
}

func (m *Manager) domainTLS(d DomainAssignment) string {
	if d.TLSCert != "" {
		return d.TLSCert
	}
	if d.Domain == m.cfg.PublicDomain && m.cfg.ProxyTLSMode == "manual" {
		return m.cfg.ProxyTLSCert
	}
	return ""
}
