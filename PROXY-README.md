# Podhost Reverse Proxy and Application Ingress

Podhost's web panel does not provide a TLS listener. It serves HTTP on
`127.0.0.1:8080` by default. For HTTPS access, keep the panel on loopback and
put a reverse proxy in front of it. The proxy terminates TLS and forwards
requests to the panel. The same proxy can expose customer HTTP applications
without publishing their container ports to the network.

This guide covers the interactive installer and manual Caddy, Nginx, and
Apache HTTP Server setup on Rocky Linux 9, Debian, and Ubuntu.

## Interactive package installation

Release builds include `install-podhost.sh` alongside the deb/rpm packages. Use
the helper for a first-time installation with proxy selection:

```sh
chmod +x install-podhost.sh
sudo ./install-podhost.sh ./podhost_VERSION_ARCH.deb
# or
sudo ./install-podhost.sh ./podhost_VERSION_ARCH.rpm
```

The helper prompts for a proxy and explains the TLS choices before installing
Podhost and the selected proxy in one APT/DNF transaction. Direct package
installation stays non-interactive for automation. Caddy is recommended when
the host has a public DNS name and inbound TCP 80/443; it can obtain public
certificates automatically. Nginx and Apache can use a supplied or
self-signed wildcard certificate, or HTTP-only mode for private/testing use.
The helper offers Caddy only if it is installed or available from the
configured repositories.

When a proxy is selected, the helper also asks for an application base domain,
the backend port range, and the maximum number of public endpoints per account.
Create a wildcard DNS A/AAAA record for `*.apps.example.com` (using the domain
you entered) pointing to the server. The panel uses `panel.apps.example.com`;
an application named `web` in account UID 10000 receives
`web-u10000.apps.example.com`.

Customers enable ingress on a container's detail page by selecting its HTTP
listening port **inside** the container. Podhost allocates the host-side port
automatically from the configured pool and binds it only to `127.0.0.1`.
Customers cannot select host ports, and firewall rules should expose only the
proxy's ports 80/443. Public URLs and TLS behavior depend on the proxy/TLS
choice made during installation.

The generated application routes are stored in
`/etc/podhost/proxy/routes.generated` and are managed by `podhost-agent`; do not
edit that file directly. Change the port pool or per-account endpoint limit in
`/etc/podhost/agent.env`, then restart `podhost-agent`.

## Shared Podhost Configuration

Install and start Podhost as described in the main [README](README.md). No
Podhost package reinstall is required to add or change a reverse proxy. Keep
the panel bound to loopback:

```ini
PODHOST_PANEL_LISTEN=127.0.0.1:8080
```

Edit `/etc/podhost/panel.env` and enable proxy trust when the reverse proxy is
on the same host:

```ini
PODHOST_PANEL_TRUST_PROXY=true
```

The panel uses `X-Forwarded-For` for client-IP rate limiting and
`X-Forwarded-Proto` to set the session cookie's `Secure` attribute. Keep
`PODHOST_PANEL_SECURE_COOKIES=auto` (the default). Restart the panel after
changing its configuration:

```sh
sudo systemctl restart podhost-panel
```

Only enable proxy trust when clients cannot connect directly to the panel or
forge forwarded headers. Keep port 8080 private; expose only the proxy's HTTP
and HTTPS ports as needed. The proxy must preserve the original `Host` header
for same-origin checks, set accurate forwarded IP and protocol headers, and
support WebSocket upgrades for the browser terminal.

If the proxy is on a different host, do not simply enable `PODHOST_PANEL_TRUST_PROXY`
and expose the panel. Use a private, access-controlled network between the
proxy and panel, restrict access to the panel listener, and ensure only the
trusted proxy can send forwarded headers.

## Certificate Choices

### Caddy's local CA

Caddy can issue a certificate using its own local certificate authority with
`tls internal`. This is convenient for private networks, but client devices
must trust Caddy's root CA before browsers will accept the certificate without
a warning. Copy only the public `root.crt` to clients; never copy or disclose
the CA private key.

### OpenSSL self-signed certificate

For Nginx or Apache, the following creates a one-year self-signed certificate
and private key. Replace the example DNS name and IP with the actual address
used by clients. Omit the `IP:` entry if clients will not use that IP address.

```sh
sudo install -d -m 0755 /etc/pki/tls/certs
sudo install -d -m 0700 /etc/pki/tls/private
sudo openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
  -keyout /etc/pki/tls/private/podhost.key \
  -out /etc/pki/tls/certs/podhost.crt \
  -subj "/CN=panel.example.com" \
  -addext "subjectAltName=DNS:panel.example.com,IP:192.0.2.10"
sudo chmod 0600 /etc/pki/tls/private/podhost.key
```

The private key is unencrypted so the proxy can start unattended; its file
permissions must remain restricted. A self-signed certificate is not
automatically trusted. Import the public certificate into the trust store of
each client device. On Rocky Linux clients:

```sh
sudo install -m 0644 podhost.crt \
  /etc/pki/ca-trust/source/anchors/podhost.crt
sudo update-ca-trust
```

On Debian or Ubuntu clients, install a self-signed certificate or Caddy's
public root certificate with:

```sh
sudo install -m 0644 podhost.crt \
  /usr/local/share/ca-certificates/podhost.crt
sudo update-ca-certificates
```

Use the public certificate file (`podhost.crt` or `root.crt`), not the private
key.

Restart the browser after updating its trust store. Some browsers use a
separate certificate store. Do not use `curl -k` as a permanent workaround;
it disables certificate verification.

## Caddy

Install Caddy from its RPM repository:

```sh
sudo dnf install 'dnf-command(copr)'
sudo dnf copr enable @caddy/caddy
sudo dnf install caddy
```

Create or edit `/etc/caddy/Caddyfile`:

```caddyfile
panel.example.com {
    tls internal
    reverse_proxy 127.0.0.1:8080
}
```

Caddy handles the HTTP-to-HTTPS redirect, forwarded headers, and WebSocket
proxying. `tls internal` uses Caddy's local CA instead of a public CA.

Validate and start the service:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
sudo systemctl enable --now caddy
sudo systemctl reload caddy
```

The local CA root certificate is typically stored under Caddy's data directory
at `pki/authorities/local/root.crt` (commonly
`/var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt` for the
system service). Locate and securely copy that public certificate to each
client, then add it to the client's trusted root certificates as described
above. The exact data directory can vary with the Caddy package and service
configuration.

On a Rocky Linux client, install Caddy's public root certificate with:

```sh
sudo install -m 0644 root.crt \
  /etc/pki/ca-trust/source/anchors/podhost-caddy-root.crt
sudo update-ca-trust
```

### Debian and Ubuntu: Caddy

Install Caddy from its official Debian package repository:

```sh
sudo apt update
sudo apt install -y debian-keyring debian-archive-keyring apt-transport-https curl
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
  | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
  | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo apt update
sudo apt install caddy
```

Use the same `/etc/caddy/Caddyfile` shown above. Validate and start it:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
sudo systemctl enable --now caddy
sudo systemctl reload caddy
```

Caddy's local CA root is usually below
`/var/lib/caddy/.local/share/caddy/` when running as the packaged system
service. Locate `pki/authorities/local/root.crt` and install that public
certificate on Debian or Ubuntu clients with `update-ca-certificates` as
described above.

## Nginx

Install Nginx and OpenSSL:

```sh
sudo dnf install nginx openssl
```

Create the self-signed certificate using the command in
[Certificate Choices](#openssl-self-signed-certificate), then create
`/etc/nginx/conf.d/podhost.conf`:

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 80;
    server_name panel.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    server_name panel.example.com;

    ssl_certificate     /etc/pki/tls/certs/podhost.crt;
    ssl_certificate_key /etc/pki/tls/private/podhost.key;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
    }
}
```

`X-Forwarded-For` is set to the connecting client address rather than appended
to a client-supplied value. This is important because Podhost uses the first
address in that header for rate limiting.

Check the configuration and enable Nginx:

```sh
sudo nginx -t
sudo systemctl enable --now nginx
sudo systemctl reload nginx
```

### Debian and Ubuntu: Nginx

Install Nginx and OpenSSL:

```sh
sudo apt update
sudo apt install nginx openssl
```

Create a self-signed certificate using the Debian/Ubuntu paths:

```sh
sudo install -d -m 0755 /etc/ssl/certs
sudo install -d -m 0700 /etc/ssl/private
sudo openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
  -keyout /etc/ssl/private/podhost.key \
  -out /etc/ssl/certs/podhost.crt \
  -subj "/CN=panel.example.com" \
  -addext "subjectAltName=DNS:panel.example.com,IP:192.0.2.10"
sudo chmod 0600 /etc/ssl/private/podhost.key
```

Create `/etc/nginx/sites-available/podhost` with the Nginx server
configuration shown above, changing the certificate directives to:

```nginx
ssl_certificate     /etc/ssl/certs/podhost.crt;
ssl_certificate_key /etc/ssl/private/podhost.key;
```

Enable the site and reload Nginx:

```sh
sudo ln -s /etc/nginx/sites-available/podhost /etc/nginx/sites-enabled/podhost
sudo nginx -t
sudo systemctl enable --now nginx
sudo systemctl reload nginx
```

If the symbolic link already exists, do not create it again; edit the existing
site file and reload after `nginx -t` succeeds.

## Apache HTTP Server

Install Apache, its TLS module, and OpenSSL:

```sh
sudo dnf install httpd mod_ssl openssl
```

Create the self-signed certificate using the command in
[Certificate Choices](#openssl-self-signed-certificate), then create
`/etc/httpd/conf.d/podhost.conf`:

```apache
<VirtualHost *:80>
    ServerName panel.example.com
    Redirect permanent / https://panel.example.com/
</VirtualHost>

<VirtualHost *:443>
    ServerName panel.example.com

    SSLEngine on
    SSLCertificateFile /etc/pki/tls/certs/podhost.crt
    SSLCertificateKeyFile /etc/pki/tls/private/podhost.key

    ProxyRequests Off
    ProxyPreserveHost On
    ProxyAddHeaders On
    RequestHeader unset X-Forwarded-For
    RequestHeader set X-Forwarded-Proto "https"

    ProxyPass / http://127.0.0.1:8080/ upgrade=websocket
    ProxyPassReverse / http://127.0.0.1:8080/
</VirtualHost>
```

The `upgrade=websocket` option requires Apache HTTP Server 2.4.47 or later.
Rocky Linux 9 provides a recent 2.4 release. The configuration removes any
client-supplied `X-Forwarded-For`; Apache's proxy module then adds the actual
client address.

Check the configuration and enable Apache:

```sh
sudo httpd -t
sudo systemctl enable --now httpd
sudo systemctl reload httpd
```

### Debian and Ubuntu: Apache

Install Apache HTTP Server, its TLS module, and OpenSSL:

```sh
sudo apt update
sudo apt install apache2 openssl
sudo a2enmod ssl proxy proxy_http proxy_wstunnel headers
```

Create a self-signed certificate using the Debian/Ubuntu paths from the
[Nginx instructions](#debian-and-ubuntu-nginx). Create
`/etc/apache2/sites-available/podhost.conf` using the Apache virtual host
configuration above, changing the certificate directives to:

```apache
SSLCertificateFile /etc/ssl/certs/podhost.crt
SSLCertificateKeyFile /etc/ssl/private/podhost.key
```

Enable the site and start Apache:

```sh
sudo a2ensite podhost
sudo apache2ctl configtest
sudo systemctl enable --now apache2
sudo systemctl reload apache2
```

## Firewall and SELinux

If `firewalld` is active and remote clients need access, allow the proxy's
ports. HTTP is only needed for the redirect to HTTPS:

```sh
sudo firewall-cmd --permanent --add-service=https
sudo firewall-cmd --permanent --add-service=http
sudo firewall-cmd --reload
```

On Ubuntu, if UFW is enabled, allow only the proxy ports:

```sh
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
```

Debian installations using UFW can use the same commands. If UFW is not
enabled, configure the host or network firewall to expose the proxy ports and
keep port 8080 inaccessible remotely.

Do not open port 8080 to remote clients. If SELinux prevents Nginx or Apache
from connecting to the local panel, inspect the audit log first. Enabling the
following boolean allows web-server processes to make network connections and
reduces their confinement, so apply it only if required by the host policy:

```sh
sudo setsebool -P httpd_can_network_connect 1
```

This SELinux setting is for systems using SELinux, such as Rocky Linux.
Debian and Ubuntu commonly use AppArmor instead; their standard Nginx and
Apache profiles allow local proxy connections. If a custom AppArmor profile
blocks the upstream connection, inspect the system audit log and adjust that
profile narrowly rather than disabling AppArmor.

## Verification and Troubleshooting

After configuring the proxy and trusting its certificate on the client, open
`https://panel.example.com`. Check the panel health endpoint through the proxy:

```sh
curl --cacert /path/to/trusted-root-or-self-signed.crt \
  --resolve panel.example.com:443:127.0.0.1 \
  https://panel.example.com/healthz
```

It should return `ok`. For a remote client, omit `--resolve` after DNS points
the hostname to the server. Verify the browser terminal as well; a proxy that
does not forward WebSocket upgrades may allow normal pages but break terminals.

Check service logs when a request fails:

```sh
sudo journalctl -u podhost-panel
sudo journalctl -u caddy
sudo journalctl -u nginx
sudo journalctl -u httpd
```

Only the log for the proxy in use will exist. Common causes include a hostname
that does not match the certificate SAN, a client that does not trust the
self-signed certificate or local CA, a stopped proxy, SELinux denying the
upstream connection, or an incorrect `PODHOST_PANEL_TRUST_PROXY` setting.

For additional panel security details, see the
[panel guide](docs/panel.md#https-and-reverse-proxy).
