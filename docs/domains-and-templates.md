# Domains, application templates, and local terminals

This guide covers customer application hostnames, the built-in and custom
Compose templates, and connecting to a container terminal from a local emulator.

## Assign domains to customer accounts

An administrator assigns domains from **Accounts → account → Assigned domains**.
The application's default domain configured for Podhost is already available
to all customer accounts and cannot be assigned a second time. A custom domain
can be assigned to only one account.

Create wildcard DNS records so application subdomains resolve to the Podhost
server. At minimum, configure the required IPv4 `A` record and, if the server
accepts IPv6 traffic, the corresponding `AAAA` record for `*.<domain>`. The
administrator remains responsible for DNS and firewall access to ports 80 and
443.

For Nginx or Apache, the administrator may provide paths to a wildcard
certificate and matching private key when assigning a domain. Both paths are
required together, must be absolute safe paths, and the certificate must cover
`*.<domain>`. Keep the private key readable by the reverse-proxy service and
not by customer accounts. Leave both paths blank to serve that domain over
HTTP; HTTP does not encrypt traffic.

Caddy obtains and renews certificates automatically for routed hostnames when
the DNS records and public ports are reachable. Caddy does not use the
certificate paths entered for Nginx or Apache; leave them empty. A Caddy
wildcard DNS record does not itself require a wildcard certificate because
Caddy can issue certificates for each hostname it serves.

An administrator cannot remove an assigned domain while a customer's public
container route uses it. First disable or change that route on the customer's
container page.

## Publish an application on an assigned domain

Open a container's detail page, choose **Enable public access**, select one of
the available domains, enter a single DNS-label subdomain, and set the
application's listening port **inside the container**. For example, selecting
`example.com`, subdomain `shop`, and port `80` creates `shop.example.com`.

The reverse proxy is the only public ingress. Podhost allocates a host port
from the administrator's pool and binds it to `127.0.0.1`; customers cannot
choose or reserve host ports. The page displays whether the URL uses HTTP or
HTTPS. A Compose project's service can also be published from that service's
container detail page. Do not publish database or internal-only services.

Each account can use its assigned domains to create its own subdomains. DNS
must resolve those names, typically using a wildcard record, before clients
can reach the server. Only HTTP(S) applications are supported; raw TCP/UDP
port forwarding is not.

## Application templates

The **App templates** page offers these built-in stacks:

| Template | Services |
| --- | --- |
| WordPress + MariaDB | WordPress, MariaDB |
| Joomla + MariaDB | Joomla, MariaDB |
| Drupal + MariaDB | Drupal, MariaDB |
| Nextcloud + Collabora | Nextcloud, MariaDB, Redis, Collabora Online |
| ownCloud + MariaDB | ownCloud, MariaDB |
| Ghost + MySQL | Ghost, MySQL |
| Gitea + PostgreSQL | Gitea, PostgreSQL |

Select a template, choose a project name, review or edit its Compose YAML, and
deploy. Podhost creates a regular Compose project under that account. Use the
project's service links to open container details, then configure public
access on the web-facing service only. The template does not automatically
publish any ports.

Secret placeholders use the form `__PODHOST_SECRET_NAME__`. Podhost replaces
each distinct placeholder with a cryptographically random value when deploying;
repeated occurrences of the same placeholder receive the same value within
that deployment. A later deployment generates new values. The resulting
Compose file is saved with the project so it can be managed normally.

The Nextcloud + Collabora template includes example hostnames ending in
`example.invalid`. Replace them with the actual public Nextcloud and Collabora
hostnames before deployment, and publish the corresponding services. The
Collabora domain setting must match the Nextcloud hostname.

Customers can save and edit up to 50 custom templates per account, each with a
64 KiB Compose file. Templates are private to the account, validated using the
same Compose allowlist as projects, and stored in root-owned Podhost state.
They support the Compose subset documented in
[Containers and Compose projects](containers.md#docker-compose-support).
Built-in templates can be deployed directly or saved as a custom copy.

## Browser terminal and `podhostctl`

The browser terminal has **Open in new window** and **Full screen** controls.
It works for running individual containers and Compose services.

For a local terminal emulator, install the Linux package containing `podhostctl`
or build the client on Linux, macOS, or Windows with Go 1.23 or later:

```sh
go install github.com/sgozdzicki-sgkomp/podhost/cmd/podhostctl@v0.8.0
```

Then run:

```sh
podhostctl shell --server https://panel.example.com --user alice web
```

Use the exact account and container names shown in Podhost. The client requires
an HTTPS panel origin, prompts for the account password without echo, signs in
through the panel, and opens the container's terminal over WebSocket. It does
not save the password or session credentials. TLS certificates are verified
using the host's normal trust store; install the issuing CA into that store
before connecting to a panel using a private or self-signed certificate.

The normal terminal limits still apply: the container must be running, each
account has a concurrent terminal limit, and idle and maximum session timeouts
are enforced by the agent.

## License

Podhost is licensed under the GNU General Public License, version 3 or (at your
option) any later version. See the repository's [LICENSE](../LICENSE) file.
The web panel footer links to the license text and states that the program is
provided without warranty.
