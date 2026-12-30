#!/usr/bin/env bash
set -euo pipefail

[[ $(id -u) -eq 0 ]] || { echo "proxy setup must run as root" >&2; exit 1; }

proxy=
domain=
tls_mode=
cert=
key=
port_start=20000
port_end=29999
max_per_account=10
while [[ $# -gt 0 ]]; do
  case "$1" in
    --proxy) proxy=${2:?}; shift 2 ;;
    --domain) domain=${2:?}; shift 2 ;;
    --tls-mode) tls_mode=${2:?}; shift 2 ;;
    --cert) cert=${2:?}; shift 2 ;;
    --key) key=${2:?}; shift 2 ;;
    --port-start) port_start=${2:?}; shift 2 ;;
    --port-end) port_end=${2:?}; shift 2 ;;
    --max-per-account) max_per_account=${2:?}; shift 2 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

[[ "$proxy" == caddy || "$proxy" == nginx || "$proxy" == apache ]] || { echo "unsupported proxy" >&2; exit 2; }
[[ "$domain" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ && ${#domain} -le 180 ]] || {
  echo "invalid application domain" >&2
  exit 2
}
[[ "$port_start" =~ ^[0-9]{1,5}$ && "$port_end" =~ ^[0-9]{1,5}$ && "$max_per_account" =~ ^[0-9]{1,4}$ ]] || {
  echo "invalid port pool configuration" >&2
  exit 2
}
(( 10#$port_start >= 1024 && 10#$port_start <= 10#$port_end && 10#$port_end <= 65535 &&
   10#$max_per_account >= 1 && 10#$max_per_account <= 1000 )) || {
  echo "invalid port pool limits" >&2
  exit 2
}
if [[ -n "$cert" ]]; then
  [[ "$cert" =~ ^/[A-Za-z0-9._/-]+$ && "$key" =~ ^/[A-Za-z0-9._/-]+$ ]] || {
    echo "unsafe certificate path" >&2
    exit 2
  }
fi

install -d -o root -g root -m 0755 /etc/podhost/proxy
routes=/etc/podhost/proxy/routes.generated
touch "$routes"
chmod 0644 "$routes"

if [[ -n "$cert" && ! -f "$cert" && "$cert" == /etc/podhost/proxy/wildcard.crt &&
      "$key" == /etc/podhost/proxy/wildcard.key ]]; then
  openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
    -keyout "$key" -out "$cert" -subj "/CN=*.$domain" \
    -addext "subjectAltName=DNS:*.$domain,DNS:$domain"
  chmod 0600 "$key"
  chmod 0644 "$cert"
fi
if [[ -n "$cert" ]]; then
  [[ -f "$cert" && -f "$key" ]] || { echo "certificate or private key does not exist" >&2; exit 1; }
  openssl x509 -in "$cert" -noout >/dev/null
  openssl pkey -in "$key" -noout >/dev/null
  cert_pub=$(openssl x509 -in "$cert" -pubkey -noout | openssl pkey -pubin -outform DER | sha256sum | cut -d' ' -f1)
  key_pub=$(openssl pkey -in "$key" -pubout -outform DER | sha256sum | cut -d' ' -f1)
  [[ "$cert_pub" == "$key_pub" ]] || { echo "certificate and private key do not match" >&2; exit 1; }
  openssl x509 -in "$cert" -noout -text | grep -Fq "DNS:*.$domain" || {
    echo "the certificate must include DNS:*.$domain in its subject alternative names" >&2
    exit 1
  }
fi

case "$proxy" in
  caddy) service=caddy ;;
  nginx) service=nginx ;;
  apache)
    if command -v a2enconf >/dev/null; then service=apache2; else service=httpd; fi
    ;;
esac
for candidate in caddy nginx apache2 httpd; do
  if [[ "$candidate" != "$service" ]] && systemctl is-active --quiet "$candidate"; then
    echo "Another reverse proxy is active ($candidate). Stop or migrate it before selecting $proxy." >&2
    exit 1
  fi
done

set_env() {
  local file=$1 name=$2 value=$3 tmp
  tmp=$(mktemp)
  if [[ -f "$file" ]]; then
    awk -v name="$name" -v value="$value" '
      BEGIN { found = 0 }
      index($0, name "=") == 1 { print name "=" value; found = 1; next }
      { print }
      END { if (!found) print name "=" value }
    ' "$file" >"$tmp"
  else
    printf '%s=%s\n' "$name" "$value" >"$tmp"
  fi
  install -o root -g podhost -m 0640 "$tmp" "$file"
  rm -f "$tmp"
}

set_env /etc/podhost/agent.env PODHOST_PROXY_TYPE "$proxy"
set_env /etc/podhost/agent.env PODHOST_PUBLIC_DOMAIN "$domain"
set_env /etc/podhost/agent.env PODHOST_PROXY_PORT_START "$port_start"
set_env /etc/podhost/agent.env PODHOST_PROXY_PORT_END "$port_end"
set_env /etc/podhost/agent.env PODHOST_PROXY_MAX_PER_ACCOUNT "$max_per_account"
set_env /etc/podhost/agent.env PODHOST_PROXY_ROUTES_FILE "$routes"
set_env /etc/podhost/agent.env PODHOST_PROXY_TLS_MODE "$tls_mode"
set_env /etc/podhost/agent.env PODHOST_PROXY_TLS_CERT "$cert"
set_env /etc/podhost/agent.env PODHOST_PROXY_TLS_KEY "$key"
set_env /etc/podhost/agent.env PODHOST_PROXY_SERVICE "$service"
set_env /etc/podhost/panel.env PODHOST_PANEL_LISTEN 127.0.0.1:8080
set_env /etc/podhost/panel.env PODHOST_PANEL_TRUST_PROXY true

case "$proxy" in
  caddy)
    config=/etc/caddy/Caddyfile
    install -d -o root -g root -m 0755 /etc/caddy
    touch "$config"
    if ! grep -Fq "import $routes" "$config"; then
      printf '\n# Podhost-managed application and panel routes.\nimport %s\n' "$routes" >>"$config"
    fi
    ;;
  nginx)
    install -d -o root -g root -m 0755 /etc/nginx/conf.d
    cat >/etc/nginx/conf.d/podhost-ingress.conf <<EOF
map \$http_upgrade \$podhost_connection_upgrade {
    default upgrade;
    ''      close;
}
include $routes;
EOF
    chmod 0644 /etc/nginx/conf.d/podhost-ingress.conf
    ;;
  apache)
    if command -v a2enconf >/dev/null; then
      a2enmod proxy proxy_http proxy_wstunnel headers >/dev/null
      [[ -z "$cert" ]] || a2enmod ssl >/dev/null
      cat >/etc/apache2/conf-available/podhost-ingress.conf <<EOF
IncludeOptional $routes
EOF
      chmod 0644 /etc/apache2/conf-available/podhost-ingress.conf
      a2enconf podhost-ingress >/dev/null
    else
      cat >/etc/httpd/conf.d/podhost-ingress.conf <<EOF
IncludeOptional $routes
EOF
      chmod 0644 /etc/httpd/conf.d/podhost-ingress.conf
    fi
    ;;
esac

install -d -o root -g root -m 0755 /etc/systemd/system/podhost-agent.service.d
printf '[Unit]\nWants=%s.service\nAfter=%s.service\n' "$service" "$service" \
  >/etc/systemd/system/podhost-agent.service.d/20-reverse-proxy.conf
chmod 0644 /etc/systemd/system/podhost-agent.service.d/20-reverse-proxy.conf

if [[ -n "$cert" && "$proxy" == apache ]] && command -v a2enmod >/dev/null; then
  a2enmod ssl >/dev/null
fi

systemctl daemon-reload
systemctl enable --now "$service"
systemctl restart "$service"
systemctl restart podhost-agent.service
systemctl restart podhost-panel.service

if ! grep -Fq "panel.$domain" "$routes"; then
  echo "Podhost did not generate its panel route; inspect journalctl -u podhost-agent." >&2
  exit 1
fi

echo
echo "Proxy configured: $proxy"
echo "Panel URL: $([[ "$proxy" == caddy || -n "$cert" ]] && echo https || echo http)://panel.$domain"
echo "Application DNS: create *.${domain} pointing to this server."
echo "Allow inbound TCP ports 80 and 443 in the host/network firewall."
echo "Application backend ports ${port_start}-${port_end} are assigned automatically and bound to 127.0.0.1."
if [[ "$tls_mode" == internal ]]; then
  echo "Caddy uses its internal CA; install its public root certificate on client devices."
elif [[ "$proxy" != caddy && -z "$cert" ]]; then
  echo "This HTTP-only setup is not encrypted; configure a wildcard certificate before public use."
fi
if [[ -f /etc/rocky-release || -f /etc/redhat-release ]] &&
   command -v getenforce >/dev/null && [[ $(getenforce) == Enforcing ]] &&
   [[ "$proxy" == nginx || "$proxy" == apache ]]; then
  echo "If SELinux blocks upstream connections, review audit logs before enabling httpd_can_network_connect."
fi
