# Podhost web panel

The panel provides system-password sign-in, account administration, resource
limits, password changes, container and project management, account-shared
storage, application templates, assigned domains, logs, and a browser
terminal. It runs as the unprivileged `podhost`
system user and delegates host operations to `podhost-agent` over its Unix socket (see the
[agent API reference](agent-api.md)).

The panel uses server-rendered `html/template` pages. Outside the terminal,
pages do not load JavaScript or third-party resources; the Content Security
Policy defaults to `default-src 'none'`.

## First sign-in

Add an existing system account to the administrator group created by the
package:

```sh
sudo usermod -aG podhost-admin YOUR_LOGIN
```

The panel listens on `127.0.0.1:8080` by default. On the server, open
`http://127.0.0.1:8080`. For remote access, create an SSH tunnel:

```sh
ssh -L 8080:127.0.0.1:8080 YOUR_LOGIN@SERVER
```

Then open `http://127.0.0.1:8080` locally and sign in with the system account
name and password. Group membership is checked at each sign-in; sign out and
back in after changing group membership.

Check panel health on the server with:

```sh
curl http://127.0.0.1:8080/healthz
```

The endpoint returns `ok` when the panel is available.

## Roles and access

| Role | Access |
| --- | --- |
| Administrator | A member of `podhost-admin`; can list, create, and adopt accounts, set limits and passwords, and remove managed accounts at `/accounts`. |
| Customer | An account registered with the agent; can manage their own containers and Compose projects, view logs and use the terminal, and view their profile and change their password at `/me`. |

The customer account name is taken from the session and is never accepted from
the customer's request when accessing their resources. Administrators manage
accounts, not customer containers.

Administrators assign customer application domains on an account's detail page.
Customers choose a subdomain when enabling public access. See the
[domains and templates guide](domains-and-templates.md) for DNS and TLS details.

## HTTPS and reverse proxy

The panel has no built-in TLS listener. Keep it bound to loopback and place a
trusted TLS reverse proxy in front of it. For example, with Caddy:

```caddyfile
panel.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Set this in `/etc/podhost/panel.env` when using a trusted reverse proxy on the
same machine:

```ini
PODHOST_PANEL_TRUST_PROXY=true
```

Restart the panel after changing the configuration:

```sh
sudo systemctl restart podhost-panel
```

When proxy trust is enabled, the panel uses `X-Forwarded-For` for client IP
rate limiting and marks the session cookie `Secure` based on the forwarded
protocol. Do not enable this setting if clients can connect directly to the
panel or forge forwarded headers. The proxy should preserve the `Host` header
for origin checks and support WebSockets for the terminal; Caddy does both by
default.

Never bind the panel to `0.0.0.0` on an untrusted network without TLS and a
trusted proxy.

## Session and request protections

- Sessions use random 256-bit tokens in `HttpOnly` and `SameSite=Lax` cookies;
  cookies are marked `Secure` when accessed over HTTPS or when trusted proxy
  headers indicate HTTPS.
- A new session token is issued at sign-in. Sessions expire after two hours of
  inactivity or twelve hours total by default.
- Mutating forms include a per-session CSRF token. Requests with a foreign
  `Origin` or `Sec-Fetch-Site` value are rejected.
- Failed sign-in attempts are rate-limited by IP at the panel (10 attempts per
  10 minutes) and by account at the agent (5 attempts per 10 minutes).
- Deleting an account requires typing its name. A local account's home
  directory is deleted only when the explicit purge option is selected.
- HTML templates are auto-escaped by `html/template`.
- The terminal has a separate CSP allowing only local scripts and a same-origin
  WebSocket. Other pages do not execute scripts.

## Configuration and operations

Panel settings are read from `/etc/podhost/panel.env` by systemd. Important
options include:

| Variable | Default | Purpose |
| --- | --- | --- |
| `PODHOST_PANEL_LISTEN` | `127.0.0.1:8080` | HTTP listen address. |
| `PODHOST_AGENT_SOCKET` | `/run/podhost/agent.sock` | Agent Unix socket path. |
| `PODHOST_PANEL_SESSION_IDLE` | `2h` | Session idle timeout. |
| `PODHOST_PANEL_SESSION_MAX` | `12h` | Absolute session lifetime. |
| `PODHOST_PANEL_SECURE_COOKIES` | `auto` | Session cookie Secure policy (`auto`, `true`, or `false`). |
| `PODHOST_PANEL_TRUST_PROXY` | `false` | Trust forwarded IP/protocol headers from a trusted local proxy. |

The complete sample file is `packaging/config/panel.env`. View service logs
with:

```sh
sudo journalctl -u podhost-panel
```

Sessions are held in memory, so restarting the panel signs out all users.

## Current limitations

- LDAP/sssd accounts can be adopted and limited, but cannot sign in to the panel
  because the current password checker uses `unix_chkpwd` and does not
  authenticate against sssd. See [agent limitations](agent-api.md#known-limitations).
- The panel itself does not listen on public application ports. When an
  administrator configures a supported reverse proxy, it manages HTTP routes
  to customer workloads through loopback-only backend ports.
