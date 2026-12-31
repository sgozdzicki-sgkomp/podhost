# `podhost-agent` API

The agent listens on the Unix socket `/run/podhost/agent.sock`, normally owned
by `root:podhost` with mode `0660`. Only root and the configured panel user's
UID are allowed to connect. The server verifies peers with Linux
`SO_PEERCRED`; an HTTP header cannot spoof this identity.

Mutating requests are written to the system journal. Inspect them with:

```sh
sudo journalctl -u podhost-agent | grep audit
```

The API uses HTTP over the Unix socket. For example:

```sh
S="--unix-socket /run/podhost/agent.sock"
sudo curl $S http://localhost/healthz
```

## Endpoints

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/healthz` | Health check; returns `ok`. |
| `GET`, `POST` | `/v1/accounts/{name}/containers` | List or create a container. Create body: `{"name","image","env","data_path","command":["arg",...],"interactive","start"}`. |
| `PUT`, `DELETE` | `/v1/accounts/{name}/containers/{container}/public` | Enable or remove public HTTP access. PUT body: `{"container_port":80,"domain":"example.com","subdomain":"app"}`; domain and subdomain may be omitted to use the generated hostname. The agent allocates the loopback-only host port. |
| `GET`, `POST` | `/v1/accounts/{name}/shared-volumes` | List or create account-scoped shared storage. Create body: `{"name"}`. |
| `DELETE` | `/v1/accounts/{name}/shared-volumes/{volume}` | Delete a shared volume; deletion is rejected while a registered container uses it. |
| `GET` | `/v1/accounts/{name}/domains` | List the account's assigned custom domains and the configured default application domain. |
| `POST` | `/v1/accounts/{name}/domains` | Assign a domain. Body: `{"domain","tls_cert","tls_key"}`; certificate and key are optional together and must form a wildcard certificate for the domain. |
| `DELETE` | `/v1/accounts/{name}/domains/{domain}` | Remove a custom domain; rejected while a registered public route uses it. |
| `GET`, `POST` | `/v1/accounts/{name}/app-templates` | List built-in and account-private custom Compose templates, or save a custom template. Save body: `{"name","title","description","compose"}`. |
| `DELETE` | `/v1/accounts/{name}/app-templates/{template}` | Delete a custom template. Built-in templates cannot be deleted. |
| `GET` | `/v1/accounts/{name}/containers/{container}` | Get container details and state. |
| `POST` | `/v1/accounts/{name}/containers/{container}/{start\|stop\|restart}` | Start, stop, or restart a container. Start and restart are asynchronous. |
| `DELETE` | `/v1/accounts/{name}/containers/{container}[?purge_data=true]` | Delete a container; optionally delete its data volume. |
| `GET` | `/v1/accounts/{name}/containers/{container}/logs?lines=N` | Read service and container logs. |
| `GET`, `POST` | `/v1/accounts/{name}/projects` | List or create a Compose project. Create body: `{"name","compose":"<yaml>","start"}`. |
| `GET`, `PUT` | `/v1/accounts/{name}/projects/{project}` | Get project details or update its Compose file. Update body: `{"compose","restart"}`. |
| `POST` | `/v1/accounts/{name}/projects/{project}/{start\|stop\|restart}` | Apply an action to all project services. |
| `DELETE` | `/v1/accounts/{name}/projects/{project}[?purge_data=true]` | Delete a project; optionally delete its volumes and data directory. |
| `GET` (WebSocket) | `/v1/accounts/{name}/containers/{container}/shell?cols=&rows=` | Open a terminal. Binary frames carry bytes; text frames use `{"type":"resize",...}`. |
| `POST` | `/v1/auth` | Verify a system password and return the user's role for the panel. |
| `GET` | `/v1/accounts` | List managed accounts. |
| `POST` | `/v1/accounts` | Create and configure a local account (`useradd`). |
| `GET` | `/v1/accounts/{name}` | Get an account record. |
| `POST` | `/v1/accounts/{name}/adopt` | Adopt an existing account visible through NSS (for example, LDAP/sssd). |
| `PUT` | `/v1/accounts/{name}/limits` | Replace all resource limits. |
| `PUT` | `/v1/accounts/{name}/password` | Set a local account password (`chpasswd`; password is sent on stdin). |
| `DELETE` | `/v1/accounts/{name}[?purge=true]` | Disable/remove a managed account. |

Account-specific paths are available only for accounts managed by the agent.
The panel scopes customer requests to the account in the authenticated
session.

Public access requires an administrator-configured reverse proxy and application
domain. Each application receives a subdomain derived from its container name
and account UID. Only HTTP services are supported; the selected container port
is private to the host proxy.

Standalone container creation accepts an optional `shared_volumes` array with
entries of `{"name","target","read_only"}`. The volume name must refer to
account-scoped storage created through the shared-volumes endpoint. Compose
projects may reference the same storage using a top-level volume declaration
containing only `external: true`; its key must match the shared storage name.
External shared volumes are not owned by the Compose project and are preserved
when the project is deleted.

## Status codes

| Status | Meaning |
| --- | --- |
| `200`, `201`, `204` | Success. |
| `400` | Invalid request or validation error. |
| `401` | Authentication failed. |
| `403` | The socket peer is not allowed. |
| `404` | Resource not found. |
| `409` | Conflict, such as a duplicate name or a resource limit. |
| `429` | Too many failed authentication attempts. |
| `500` | Internal error; details are written to the journal, not returned to the client. |

## Account management

Create a local account with limits:

```sh
sudo curl $S -X POST http://localhost/v1/accounts \
  -d '{"name":"alice","limits":{"memory_max":"512M","cpu_quota":"50%","tasks_max":"256","io_weight":100}}'
```

Adopt an LDAP/NSS account. It must be visible through `getent passwd` and its
UID must fall within the agent's configured range:

```sh
sudo curl $S -X POST http://localhost/v1/accounts/bob/adopt \
  -d '{"limits":{"memory_max":"1G"}}'
```

Replace all limits for an account:

```sh
sudo curl $S -X PUT http://localhost/v1/accounts/alice/limits \
  -d '{"memory_max":"1G","cpu_quota":"100%"}'
```

Delete an account while keeping its home directory, or explicitly purge a
local account's home directory:

```sh
sudo curl $S -X DELETE http://localhost/v1/accounts/alice
sudo curl $S -X DELETE 'http://localhost/v1/accounts/alice?purge=true'
```

`POST /v1/accounts` validates the account name (`^[a-z][a-z0-9_-]{1,30}$`)
and requested limits, creates a local account in the configured UID range
without a password, sets its home directory to mode `0700`, assigns the
calculated `/etc/subuid` and `/etc/subgid` ranges, enables systemd linger,
applies cgroup limits, and writes a record under
`/var/lib/podhost-agent/accounts/`. A conflicting subordinate-ID range returns
`409`. If provisioning fails, the agent attempts to roll back the created user,
subordinate-ID entries, linger state, limits, and registry record.

## Authentication

`POST /v1/auth` accepts a username and system password:

```sh
curl $S -X POST http://localhost/v1/auth \
  -d '{"username":"alice","password":"..."}'
```

A successful response contains the user's name, UID, and role, for example:
`{"name":"alice","uid":10000,"role":"customer"}`. Authentication uses
`unix_chkpwd` as root. The panel does not read `/etc/shadow`, and passwords are
not included in command-line arguments or logs.

Roles:

- `admin`: a member of the configured administrator group (default:
  `podhost-admin`), including membership through the primary group.
- `customer`: an account present in the agent registry with a matching UID.
- All other accounts, including root, system accounts, and unmanaged users,
  are denied even when their password is correct.

Five failed attempts for an account within ten minutes trigger a ten-minute
lockout, including for otherwise correct credentials. Failed attempts incur a
fixed 300 ms delay. Unknown accounts and incorrect passwords receive the same
response.

## Security and ownership rules

- The agent manages only accounts with its own registry record. Deleting an
  account without a record returns `404`. The registry is inaccessible to the
  panel.
- Accounts outside the configured UID range—including root and ordinary system
  accounts—are rejected, including during adoption.
- External accounts such as LDAP users are detached from Podhost; the agent
  never calls `userdel` for them or removes their home directories.
- Deleting an account without `purge=true` does not remove customer data.
- Host commands run without a shell, with a fixed `PATH`, a 30-second timeout,
  and validated inputs.
- Mutating operations are detached from the client request and finish even if
  the client disconnects, avoiding partially applied state.

## Known limitations

- LDAP/sssd accounts cannot sign in to the panel yet. Their passwords are not
  in `/etc/shadow`, and `unix_chkpwd` does not authenticate through sssd.
  Authentication through a PAM backend is needed. Adopted LDAP accounts can
  still be managed by an administrator.
- Disk quotas (such as XFS/project quotas) are not implemented.
- `/etc/subuid` and `/etc/subgid` are replaced atomically, but the agent does
  not use a lock shared with `useradd`/`usermod`; concurrent manual edits may
  race with agent operations.
- NSS account lookups use `getent`. For LDAP, ensure sssd starts before the
  agent; the systemd unit orders it after `nss-user-lookup.target`.
- The agent does not force a user-manager restart after `systemctl
  set-property`; limits apply immediately to an active slice.
