# Containers, Compose projects, and the panel terminal

After signing in, a customer can create individual containers at `/containers`
or projects from a pasted `docker-compose.yaml` at `/projects`. They can start
and stop workloads, view logs, and open a shell in a running container from the
browser.

## How it works

```text
Browser -- HTTPS/WebSocket --> panel (unprivileged podhost user)
                                  |
                            Unix socket, SO_PEERCRED
                                  |
                                  v
                               agent (root) -- setuid to customer UID -->
                                  |                                  customer process:
                                  |                                  - writes files under
                                  |                                    ~/.config/containers/systemd,
                                  |                                    ~/.config/podhost, ~/podhost
                                  |                                  - runs systemctl --user,
                                  |                                    podman logs, podman exec -it
                                  v
                   customer user@UID.service --> Quadlet --> rootless Podman
```

- **Quadlet:** Each container is described by a `.container` file. Quadlet
  generates a `podhost-<name>.service` in the customer's systemd user manager.
  With linger enabled, services can start at boot without an interactive login.
- **The agent registry is authoritative:**
  `/var/lib/podhost-agent/{containers,projects}/<account>.json`. Files in the
  customer's home directory are regenerated from the registry on creation,
  start, and restart; manual edits to generated files are overwritten.
- **Customer-owned file operations:** The agent does not write to customer home
  directories as root. It drops to the customer's UID/GID before writing files
  or running commands, using the customer's session environment
  (`XDG_RUNTIME_DIR` and the user D-Bus session). A symlink attack therefore
  cannot grant more access than the customer already has.
- **Resource limits:** Account limits (`MemoryMax`, `CPUQuota`, `TasksMax`, and
  `IOWeight`) apply to the `user-UID.slice`. This includes containers and
  processes started from the terminal; `podman exec` joins the container's
  cgroup.

## Public application access

When an administrator configures ingress, a customer can enable public access
from a container's detail page. The customer selects the HTTP port that the
application listens on inside the container; Podhost assigns the host-side
backend port automatically. Host ports are allocated from the administrator's
configured pool, are limited per account, and are bound only to `127.0.0.1`.
Customers cannot select host ports, and the container is not directly reachable
from the network.

The assigned hostname is
`<container>-u<account-UID>.<application-domain>`. The administrator must
configure a wildcard DNS record for `*.<application-domain>` to resolve to the
server. The reverse proxy accepts public traffic on ports 80/443 and routes it
to the private backend. Caddy can obtain certificates automatically when DNS
and firewall requirements are met. Nginx and Apache can use a manually supplied
or self-signed wildcard certificate; HTTP-only mode is available for private
or test environments and is not encrypted.

Only HTTP applications are supported; arbitrary TCP/UDP forwarding is not.
The default pool is ports 20000–29999 with up to 10 public endpoints per
account. Administrators can expand the pool and per-account limit in
`/etc/podhost/agent.env`, then restart `podhost-agent`. Port allocation is
global to prevent collisions, with per-account limits preventing one account
from monopolizing the pool.

## Account-shared storage

The **Storage** page manages Podman volumes scoped to the signed-in account.
Create a volume there, then attach it to any standalone container or Compose
service in that account. Because each account uses rootless Podman, its shared
volumes are isolated from volumes owned by other system accounts. Shared
volumes have no separate storage quota; the account's available disk space
applies.

For a standalone container, select the shared volume and set its container
target path. The read-only option prevents that container from writing to the
mount. A volume can be mounted by multiple containers, allowing them to share
files.

For Compose, declare the volume as external and use the Storage page's name as
the Compose key:

```yaml
services:
  app:
    image: example/app
    volumes:
      - uploads:/srv/uploads

volumes:
  uploads:
    external: true
```

Create the `uploads` shared volume in the account's Storage page first. Only
`external: true` is allowed for these declarations; Compose cannot configure a
volume driver or host path. External volumes are account-owned, not
project-owned: updating or deleting a project does not remove them. Podhost
refuses to delete a shared volume while a registered container uses it. Stop
and remove or update each attached container/project before deleting the
volume.

## Files created for a customer

| Path | Contents | Mode |
| --- | --- | --- |
| `~/.config/containers/systemd/podhost-<name>.container` | Quadlet container definition | `0600` |
| `~/.config/containers/systemd/podhost-<project>.network` | Project network definition | `0600` |
| `~/.config/podhost/env/podhost-<name>.env` | Environment variables (`NAME=value`) | `0600` |
| `~/podhost/<project>/docker-compose.yaml` | Copy of the submitted Compose file | `0600` |
| `~/podhost/<project>/<directory>` | Bind-mount directories for `./directory` | `0700` |

Environment variables are kept in a separate `EnvironmentFile=`, not in the
container definition. This permits values containing characters such as
`! # $ % "` without passing them through systemd quoting, and keeps secrets
out of the unit file.

## Operating system images and commands

Images such as `debian:trixie`, `ubuntu`, and `alpine` default to running a
shell. Without a terminal, that shell exits immediately with status 0, so the
container starts and then stops. Keep it running in either of these ways:

- **Set a command** in the optional Command field, for example `sleep infinity`
  or `tail -f /dev/null`. This replaces the image's default `CMD`. The panel
  splits the command into arguments using shell-style quotes; it does not run a
  host shell. The agent encodes each argument for systemd, escaping `$` and `%`
  so they are not expanded. If the image has an `ENTRYPOINT` (for example,
  nginx or WordPress), the command is passed to it as arguments.
- **Enable interactive mode** (`--tty --interactive`). The image shell waits
  for input, and you can connect using the panel terminal. In Compose, use
  `tty: true` and/or `stdin_open: true`.

## Docker Compose support

The pasted file is translated into Quadlet containers on one shared
`podhost-<project>` network. Services can reach each other by service name
(the network alias is the service name). `depends_on` controls startup order,
and `restart` maps to a systemd restart policy.

**Supported:** `image`, `command`, `environment`, `volumes` (named volumes
declared in the top-level `volumes:` section, including account-shared external
volumes declared with only `external: true`, and project-relative bind mounts
such as `./directory:/target[:ro|:z|:Z]`), `depends_on` (list or
`condition: service_started`), `restart`, `working_dir`, `user`, `tty`, and
`stdin_open`.

**Ignored with a warning:** `container_name`, `expose`, `labels`, `platform`,
`pull_policy`, `version`, `name`, and `x-*` extension keys.

**Not supported:** Compose `ports` mappings (enable public HTTP access from the
service's container page instead), `build`, `env_file`, `entrypoint`, `healthcheck`,
`networks`, `deploy`, `links`, `tmpfs`, `secrets`, `configs`, variable
interpolation (`${X}`; write `$$` for a literal `$`), YAML anchors, and YAML
aliases. Validation collects and reports multiple errors at once. The parser
also limits input size, nesting depth, and node count.

Project names must be 2–12 characters and match `[a-z][a-z0-9-]`; service names
must be 1–18 characters. Container names are `<project>-<service>`. The
`PODHOST_MAX_CONTAINERS` limit counts all containers belonging to an account,
including containers created as part of projects.

An individual service in a Compose project cannot be deleted from its
container page; edit the Compose file or delete the project. When updating a
project, an invalid file leaves the previous project definition intact.
Services removed from the file are stopped and removed; their volumes remain.

## Host isolation and Compose policy

Rootless Podman runs a container using the customer's UID in a user namespace.
Container root is an unprivileged host user: it cannot read `/etc/shadow`, write
to `/etc` or `/usr`, or arbitrarily change host file ownership. A bind mount of
`/etc:/x` therefore does not grant host root privileges.

However, rootless containers can still access resources available to the
customer UID and can break **isolation between customers**. Podhost uses an
allowlist and blocks options including:

| Compose option | Risk in rootless mode | Why Podhost blocks it |
| --- | --- | --- |
| Host bind mount (`/etc`, `/`, `/srv`, `/var/www`) | Reads files accessible to the customer's UID | May expose other customers' files or service configuration. |
| `network_mode: host` | Shares the host network | Can reach host loopback services, including the panel and other customers' services. |
| `pid: host` | Sees host processes | May reveal command lines containing other customers' secrets. |
| `privileged`, `cap_add`, `devices`, `security_opt`, `sysctls` | Weakens container isolation or exposes devices | Expands the attack surface against the kernel. |
| Volume `driver_opts` (for example, `type: none, o: bind, device: /etc`) | Creates a host bind mount indirectly | Could bypass the host-path restriction. |
| Bind-mounted sockets (for example, system D-Bus) | Allows communication with host services as a regular user | May expose information about other users. |

By default, Compose options are denied unless explicitly supported. Bind mounts
must resolve within `~/podhost/<project>/`; named volumes are managed by Podman
in the customer's home directory. Account-shared external volumes are managed
separately through the panel's Storage page and cannot specify driver options.

**Important limitation:** Path checks are not the security boundary. A customer
could create a symlink inside a project directory that points to `/etc` (for
example, from a container) and use it as a bind-mount source. Before each
start, the agent resolves source paths as the customer and rejects paths
outside the project. The customer could still replace a symlink between that
check and startup. **The actual boundary is the customer's UID permissions.**
Harden the host so a successful bind mount cannot expose sensitive files:

- Set customer home directories to mode `0700`. The agent does this for
  accounts it creates. For LDAP accounts, configure `HOME_MODE 0700` in
  `/etc/login.defs` or on the file server. Otherwise, one customer may read
  another's files.
- Consider mounting `/proc` with `hidepid=2`, for example with
  `proc /proc proc defaults,hidepid=2 0 0` in `/etc/fstab`. Add a `gid=` option
  for a group that needs full process visibility, such as `systemd-journal`.
- Do not store secrets in files readable by all users. Review permissions under
  `/srv`, `/var/www`, and `/opt`.
- On RHEL/Rocky/AlmaLinux, keep SELinux enforcing. The `container_t` domain
  further restricts access to files without the `container_file_t` label.
- Optionally use `InaccessiblePaths=` in a drop-in for `user@.service` to hide
  paths that user processes and containers must not access.

## Browser terminal

`GET /containers/{name}/shell` serves xterm.js and opens a WebSocket to the
panel at `/containers/{name}/shell/ws`. The panel connects to the agent's
`.../shell` endpoint; the agent runs `podman exec -it` in a pseudoterminal as
the customer's UID and forwards bytes in both directions. It works for any
running container, including project containers.

- The account comes from the session, never the request. The container must
  belong to that account and be running.
- The panel checks `Origin` and `Sec-Fetch-Site` to prevent cross-site
  WebSocket hijacking. Session cookies use `SameSite=Lax`.
- Terminals close on sign-out or session expiration (checked every 15 seconds),
  inactivity (`PODHOST_SHELL_IDLE`, 30 minutes by default), maximum lifetime
  (`PODHOST_SHELL_MAX`, four hours), or shell exit.
- The per-account terminal limit is `PODHOST_MAX_SHELLS` (5 by default).
  Terminal open/close events are recorded in the agent journal with the
  `shell:` prefix.
- The terminal page has a dedicated CSP (`script-src 'self'`,
  `connect-src 'self'`). Styles allow `'unsafe-inline'` because xterm inserts
  `<style>` elements. Other pages do not execute scripts.
- The browser terminal can be popped out into a separate window or switched to
  full screen. For a local terminal emulator, use `podhostctl shell`; it
  authenticates through the HTTPS panel, prompts for the account password, and
  does not persist the credentials. See the
  [domains and templates guide](domains-and-templates.md#browser-terminal-and-podhostctl).
- Closing a terminal sends Ctrl-C and Ctrl-D, then SIGHUP after two seconds and
  SIGKILL two seconds later. A process inside the container that ignores HUP
  may remain until the container is restarted.

## Current limitations

- The container filesystem is ephemeral: Quadlet starts containers with
  `--rm --replace`. Persist data using the data-path option or Compose volumes.
- Containers are not exposed directly. Public HTTP ingress requires the
  administrator-installed reverse proxy and a configured application domain;
  arbitrary TCP/UDP port forwarding is not supported.
- A stop is not persistent across a system reboot; the service is configured
  with `WantedBy=default.target`.
- Individual containers cannot be edited in place; delete and recreate them.
  Compose `ports`, `build`, `healthcheck`, and `entrypoint` are not supported.
- Images from any registry are allowed. Operators should set account cgroup
  limits to control resource usage.
- Administrators cannot manage customer containers through the panel.
- The agent disconnects open terminals when it restarts.
- The YAML parser (`internal/yamlv3`) is vendored from `gopkg.in/yaml.v3`
  v3.0.1. Security updates must be applied manually.

## System requirements and implementation notes

The target host needs Podman 4.4 or later (Quadlet), `uidmap`
(`newuidmap`/`newgidmap`), systemd with a functioning `user@UID.service`,
`dbus-user-session` on Debian/Ubuntu, and `coreutils` (`realpath`). The agent
starts the user manager before operations when needed.

The agent unit intentionally does not set `NoNewPrivileges`,
`ProtectControlGroups`, or `ProtectKernelTunables`: the first prevents
`newuidmap` from working, and the latter two interfere with `podman exec` and
cgroup limits. Generated Quadlet files have been checked with Podman 4.9.3 on
Ubuntu 24.04 and Rocky 9. Network aliases use
`PodmanArgs=--network-alias` because `NetworkAlias=` and `Entrypoint=` require
Podman 5.

## Manual acceptance test

1. As an administrator, create a customer account with a password at
   `/accounts`, sign out, and sign in as the customer.
2. Create a container using `debian:trixie`, command `sleep infinity`, and
   **Start after creation**. Wait for the status to change from starting to
   running. Open its terminal and run `id` and `cat /etc/os-release`.
3. Create a project with two services, such as `mariadb` with a volume and
   `debian` with `command: sleep infinity`. In the Debian service terminal,
   run `getent hosts db` to verify that services can resolve each other by
   name.
4. On the server, inspect the user service and generated files:

   ```sh
   UID=$(id -u alice)
   sudo -u alice env XDG_RUNTIME_DIR=/run/user/$UID systemctl --user status podhost-<name>
   ls -l /home/alice/.config/containers/systemd/ /home/alice/.config/podhost/env/
   sudo systemd-cgls /user.slice/user-$UID.slice
   journalctl -u podhost-agent -n 30
   ```

   Generated files should be owned by `alice` and have mode `0600`. The agent
   journal should contain `audit:` and `shell:` events.
5. Submit a Compose file containing `volumes: ['/etc:/host']` or
   `privileged: true`; the panel should reject it and display the validation
   problems.
6. Have an administrator set a 128 MiB memory limit. In the customer
   container terminal, run `head -c 400M /dev/zero | tail -c 1`; the process
   should be terminated by the limit.
7. Reboot the server and verify that containers and projects start again.

## Troubleshooting

| Symptom | Check |
| --- | --- |
| A Debian container immediately stops | No command or interactive mode was configured; see [Operating system images and commands](#operating-system-images-and-commands). |
| A container stays in “starting” | The image may still be downloading. Check service logs on the container page; startup can take up to 15 minutes. |
| “Quadlet rejected the definition” | Check `podman --version` (4.4 or later is required) and `journalctl -b _COMM=quadlet-generator`. |
| “bind mount … resolves outside the project directory” | A symlink in `~/podhost/<project>/` points outside the project; remove it. |
| `newuidmap` or `uid_map` errors | Check `ls -l /usr/bin/newuidmap` (setuid bit or file capabilities) and the account's `/etc/subuid` entry. |
| “Failed to connect to bus” | Check `systemctl status user@UID` and linger with `loginctl show-user alice`. |
| The terminal disconnects immediately | Check `journalctl -u podhost-agent`, whether the container has `/bin/sh`, and `PODHOST_MAX_SHELLS`. |
| On RHEL/Rocky, containers work only as root | Check SELinux denials with `ausearch -m avc -ts recent`. |
