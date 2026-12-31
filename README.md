# Podhost

Podhost is a self-hosted control panel for running customer containers on a Linux
server. It combines a small web panel with a privileged host agent. Customer
containers run with rootless Podman under separate system accounts; systemd
Quadlet generates and manages their services.

The project currently targets Debian 13, Ubuntu 24.04 or later, and RHEL/Rocky/
AlmaLinux 9 or later. Quadlet requires Podman 4.4 or later.

## Features

- System-password sign-in for administrators and managed local customer accounts.
- Create, adopt, limit, change the password of, and remove customer accounts.
- Per-account memory, CPU, process-count, and I/O-weight limits using systemd
  cgroups.
- Rootless Podman containers and projects from a validated subset of Docker
  Compose YAML, including named volumes and project-local bind mounts.
- Optional public HTTP(S) ingress through an administrator-selected host
  reverse proxy, with automatically assigned loopback-only backend ports.
- Container and service logs, lifecycle controls, and an in-browser terminal.
- Preconfigured application stacks, per-account custom Compose templates, and a
  local terminal client (`podhostctl`).
- Administrator-assigned application domains with customer-managed subdomains.
- A narrow allowlist for operations and Compose features, with customer
  ownership enforced by the agent.

Containers are not exposed directly to the network. When ingress is configured,
the host reverse proxy accepts traffic on ports 80/443 and forwards it to
automatically assigned backend ports bound only to `127.0.0.1`.

## Architecture

```text
Browser -- HTTP(S) / WebSocket --> podhost-panel (unprivileged, podhost user)
                                      |
                                  Unix socket
                                      | SO_PEERCRED
                                      v
                                  podhost-agent (root)
                                      |
                       setuid/setgid to customer UID
                                      v
                     systemd user manager / Quadlet
                                      |
                               rootless Podman
```

- **`podhost-panel`** serves the HTML interface and proxies validated requests.
  It runs as the unprivileged `podhost` system user and has no direct host
  administration privileges.
- **`podhost-agent`** owns the account and container registries and performs a
  limited set of privileged operations. Its Unix socket accepts only root and
  the configured panel user; Linux `SO_PEERCRED` supplies the peer identity.
- **Customer workloads** run as their own UIDs in rootless Podman. The agent
  writes customer files and invokes user-scoped commands after dropping to the
  customer's UID and GID.
- **systemd and Quadlet** turn generated `.container` and `.network` files into
  user services. `loginctl enable-linger` allows those services to run without
  an active login session.

The agent registry is authoritative. Generated definitions and environment
files in customer home directories are recreated from the registry on container
creation, start, and restart.

## Requirements

On the target host:

- Linux with systemd and a working `user@UID.service`.
- Podman 4.4 or later, `uidmap` (`newuidmap` and `newgidmap`), and `realpath`.
- `dbus-user-session` on Debian/Ubuntu.
- PAM utilities providing `unix_chkpwd` on Debian/Ubuntu (included through the
  package dependency).
- A reverse proxy is optional for private panel access. The interactive
  installer can install Caddy, Nginx, or Apache alongside Podhost and configure
  ingress; Caddy is recommended for automatic public HTTPS.

The package declares runtime dependencies; install it using the distribution's
package manager to resolve them. LDAP/sssd accounts can be adopted and limited,
but cannot currently authenticate to the panel.

## Build and test

The build uses Docker by default; Podman can be used as the container runner.
The host needs Docker or Podman and GNU Make.

```sh
make packages                 # Build deb and rpm packages for amd64 and arm64
make deb                      # Build deb packages
make rpm ARCHES=amd64         # Build x86_64 rpm packages
make VERSION=1.2.3 packages   # Set the package version explicitly
make gotest                   # Run go vet and Go unit tests in the builder
make lint                     # Lint packages and list package contents
make test                     # Install/remove packages in clean distro containers
make shell                    # Open a shell in the builder container
```

Build artifacts are written to `dist/`. `make packages` runs Go checks before
building; set `SKIP_TESTS=1` to skip them. The test and package commands use the
same container engine configured by `DOCKER`, for example `make DOCKER=podman
packages`.

To run Go checks without the build container, use:

```sh
go vet ./...
go test -count=1 ./...
```

## Install and first sign-in

Build the package for the target architecture, then install the resulting deb
or rpm with the native package manager. On a fresh installation, the package
enables and starts `podhost-agent` and `podhost-panel`. It creates the `podhost`
system user and the `podhost-admin` group.

Add an existing system account to the administrator group:

```sh
sudo usermod -aG podhost-admin YOUR_LOGIN
```

Sign out and back in to refresh group membership. The panel listens on
`127.0.0.1:8080` by default. For local access, open that address on the server.
For remote access before configuring TLS, use an SSH tunnel:

```sh
ssh -L 8080:127.0.0.1:8080 YOUR_LOGIN@SERVER
```

Then visit `http://127.0.0.1:8080` in the local browser and sign in with the
system account password. Do not expose the panel directly to an untrusted
network over plain HTTP.

## Configuration

Package configuration files are:

- `/etc/podhost/agent.env` — agent socket, managed UID range, subordinate UID/GID
  allocation, account home directory, container limits, and terminal timeouts.
- `/etc/podhost/panel.env` — panel listen address, agent socket, session
  lifetimes, secure-cookie behavior, and reverse-proxy trust.

Both files are systemd `EnvironmentFile` files. Defaults are documented inline.
After changing a setting, restart the relevant service, for example:

```sh
sudo systemctl restart podhost-agent
sudo systemctl restart podhost-panel
```

The panel should normally remain bound to loopback and sit behind a TLS reverse
proxy. Set `PODHOST_PANEL_TRUST_PROXY=true` only when the panel is behind a
trusted reverse proxy on the same host; the panel then uses forwarded client IP
and protocol headers. See [Panel setup](docs/panel.md#https-and-reverse-proxy).

## User roles

| Role | Access |
| --- | --- |
| Administrator | Member of `podhost-admin`; manages accounts, adoption, and resource limits at `/accounts`. |
| Customer | Account recorded by the agent; manages their own containers, Compose projects, templates, assigned-domain ingress, shared storage, logs, terminal, profile, and password. |

The panel obtains a customer's identity from the authenticated session, not from
request parameters. The agent rejects accounts outside its configured UID range.
An adopted LDAP/NSS account is detached from Podhost when deleted; the agent
does not delete the external account or its home directory.

## Containers and projects

Customers can create an individual container or paste a Compose file to create
a project. Supported Compose features and the container isolation model are
documented in [Containers and Compose projects](docs/containers.md). In brief:

- Services in a project share a network and can reach each other by service name.
- Named volumes and bind mounts from the project directory provide persistent
  data. Container filesystems are otherwise ephemeral.
- Host paths, privileged mode, host networking, and other options that can
  break customer isolation are rejected.
- Containers are limited by account-level systemd cgroups and the configured
  maximum number of containers and terminal sessions.

Customers can deploy built-in stacks (WordPress, Joomla, Drupal, Nextcloud +
Collabora, ownCloud, Ghost, and Gitea) or save account-private custom templates.
Administrators assign domains to accounts; customers can use those domains for
their public container hostnames. See [domains and application templates](docs/domains-and-templates.md).
The browser terminal can be opened in a separate window or full screen. A local
terminal emulator can connect with `podhostctl shell`; it prompts for the
account password and does not store credentials.

## Security model

- The panel runs unprivileged and communicates with the root agent over a
  permission-restricted Unix socket.
- The agent checks the kernel-provided socket peer credentials and validates
  operations and inputs; it does not invoke a shell for host commands.
- Customer-specific operations run as the customer UID/GID. Rootless containers
  do not acquire host root privileges.
- Compose input is parsed with size, depth, and node limits, then checked against
  an explicit allowlist. Bind mounts are restricted to the project directory.
- The UI uses CSRF tokens, same-origin checks, secure session cookies, login
  throttling, and restrictive Content Security Policy headers.
- Mutating agent operations are recorded in the system journal. Passwords are
  passed through standard input and are not logged.

Rootless Podman and path validation do not replace host hardening. In
particular, protect customer home directories and avoid world-readable secrets.
The [container security guide](docs/containers.md#host-isolation-and-compose-policy)
describes bind-mount risks and recommended host settings.

## Documentation

- [Reverse proxy and TLS guide](PROXY-README.md) — Caddy, Nginx, Apache, and
  self-signed certificates, interactive installation, and application ingress.
- [Panel guide](docs/panel.md) — roles, first sign-in, TLS proxying, and web
  security behavior.
- [Container guide](docs/containers.md) — architecture, Compose support, mounts,
  account-shared storage, terminal lifecycle, host requirements, testing, and
  troubleshooting.
- [Domains, templates, and local terminals](docs/domains-and-templates.md) —
  domain assignment, subdomains, bundled stacks, custom templates, and
  `podhostctl`.
- [Agent API reference](docs/agent-api.md) — Unix socket API, endpoint payloads,
  account operations, authentication behavior, audit logging, and limitations.
- [Third-party components](THIRD_PARTY.md) — bundled and linked dependencies.

## Package contents

The deb/rpm packages install:

- `/usr/bin/podhost-panel`
- `/usr/bin/podhostctl`
- `/usr/libexec/podhost/podhost-agent`
- `/usr/libexec/podhost/proxy-setup`
- `/usr/share/doc/podhost/install-podhost.sh`
- systemd units under `/usr/lib/systemd/system/`
- configuration under `/etc/podhost/`
- the panel working directory at `/var/lib/podhost`

The root-owned agent state is stored separately in `/var/lib/podhost-agent`.
Podhost is licensed under the GNU General Public License, version 3 or (at your
option) any later version; see [LICENSE](LICENSE). The package also installs
the license text and third-party notices. The package maintainer and homepage
metadata in `packaging/nfpm.yaml` still use example values and should be set
before publishing production packages.
