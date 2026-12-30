#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "Usage: $0 /path/to/podhost.deb|/path/to/podhost.rpm" >&2
  exit 2
}

[[ $# -eq 1 && -f "$1" ]] || usage
[[ -t 0 ]] || { echo "Run this installer from an interactive terminal." >&2; exit 2; }
package=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
sudo_cmd=()
if [[ $(id -u) -ne 0 ]]; then
  command -v sudo >/dev/null || { echo "Install sudo or run this script as root." >&2; exit 1; }
  sudo_cmd=(sudo)
fi

if command -v apt-get >/dev/null && [[ "$package" == *.deb ]]; then
  family=debian
elif command -v dnf >/dev/null && [[ "$package" == *.rpm ]]; then
  family=rpm
else
  echo "The package type does not match this system (supported: Debian/Ubuntu .deb and Rocky/Alma .rpm)." >&2
  exit 1
fi

domain_valid() {
  local value=$1 label
  [[ ${#value} -le 180 && "$value" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]] || return 1
  IFS=. read -r -a labels <<<"$value"
  for label in "${labels[@]}"; do
    [[ ${#label} -le 63 ]] || return 1
  done
}

caddy_available=false
if [[ "$family" == debian ]]; then
  dpkg-query -W -f='${Status}' caddy 2>/dev/null | grep -q 'install ok installed' && caddy_available=true
  apt-cache show caddy >/dev/null 2>&1 && caddy_available=true
else
  rpm -q caddy >/dev/null 2>&1 && caddy_available=true
  if command -v dnf >/dev/null && dnf -q repoquery --available caddy >/dev/null 2>&1; then
    caddy_available=true
  fi
fi

echo "Choose the reverse proxy to install with Podhost:"
if [[ "$caddy_available" == true ]]; then
  echo "  1) Caddy (recommended: automatic public HTTPS; requires DNS and inbound ports 80/443)"
  echo "  2) Nginx (widely available; HTTPS uses a supplied or self-signed wildcard certificate)"
  echo "  3) Apache HTTP Server (widely available; HTTPS uses a supplied or self-signed wildcard certificate)"
  echo "  4) None (no public application access until a proxy is configured)"
  default=1
else
  echo "  1) Nginx (recommended for this system; HTTPS uses a supplied or self-signed wildcard certificate)"
  echo "  2) Apache HTTP Server (HTTPS uses a supplied or self-signed wildcard certificate)"
  echo "  3) None (no public application access until a proxy is configured)"
  echo "  Caddy is not available from the configured package repositories."
  default=1
fi
read -r -p "Selection [$default]: " selection
selection=${selection:-$default}

proxy=none
tls_mode=none
domain=
cert=
key=
proxy_package=
extra_packages=()
if [[ "$caddy_available" == true ]]; then
  case "$selection" in
    1) proxy=caddy; proxy_package=caddy; tls_mode=auto ;;
    2) proxy=nginx; proxy_package=nginx ;;
    3) proxy=apache; proxy_package=$([[ "$family" == debian ]] && echo apache2 || echo httpd) ;;
    4) ;;
    *) echo "Invalid selection." >&2; exit 2 ;;
  esac
else
  case "$selection" in
    1) proxy=nginx; proxy_package=nginx ;;
    2) proxy=apache; proxy_package=$([[ "$family" == debian ]] && echo apache2 || echo httpd) ;;
    3) ;;
    *) echo "Invalid selection." >&2; exit 2 ;;
  esac
fi

if [[ "$proxy" != none ]]; then
  echo
  echo "Use an application base domain such as apps.example.com."
  echo 'Create a wildcard DNS A/AAAA record (*.your-domain) pointing to this server.'
  echo "The panel will use panel.<domain>; each application gets <container>-u<UID>.<domain>."
  while true; do
    read -r -p "Application base domain: " domain
    if domain_valid "$domain"; then break; fi
    echo "Enter a lowercase DNS name with at least two labels (example: apps.example.com)."
  done

  if [[ "$proxy" == caddy ]]; then
    echo
    echo "  1) Automatic public HTTPS with Let's Encrypt (recommended; public DNS and ports 80/443 required)"
    echo "  2) Caddy internal CA (private use; clients must trust Caddy's root certificate)"
    read -r -p "TLS mode [1]: " tls_choice
    case "${tls_choice:-1}" in
      1) tls_mode=auto ;;
      2) tls_mode=internal ;;
      *) echo "Invalid selection." >&2; exit 2 ;;
    esac
  else
    echo
    echo "Nginx and Apache will serve HTTP unless a wildcard certificate is configured."
    echo "For automatically managed public certificates, Caddy is the simplest option."
    echo "  1) HTTP only (private/testing use; traffic is not encrypted)"
    echo "  2) Generate a self-signed wildcard certificate (browsers will show a trust warning)"
    echo "  3) Use existing wildcard certificate and private key"
    read -r -p "TLS mode [2]: " tls_choice
    case "${tls_choice:-2}" in
      1) tls_mode=none ;;
      2)
        tls_mode=manual
        cert=/etc/podhost/proxy/wildcard.crt
        key=/etc/podhost/proxy/wildcard.key
        extra_packages+=(openssl)
        if [[ "$proxy" == apache && "$family" == rpm ]]; then extra_packages+=(mod_ssl); fi
        ;;
      3)
        tls_mode=manual
        while true; do
          read -r -p "Absolute path to wildcard certificate: " cert
          [[ "$cert" =~ ^/[A-Za-z0-9._/-]+$ && -f "$cert" ]] && break
          echo "The certificate must exist at a safe absolute path."
        done
        while true; do
          read -r -p "Absolute path to matching private key: " key
          [[ "$key" =~ ^/[A-Za-z0-9._/-]+$ && -f "$key" ]] && break
          echo "The private key must exist at a safe absolute path."
        done
        if [[ "$proxy" == apache && "$family" == rpm ]]; then extra_packages+=(mod_ssl); fi
        ;;
      *) echo "Invalid selection." >&2; exit 2 ;;
    esac
  fi

  echo
  echo "Podhost publishes no container port directly to the network. Backend ports are loopback-only."
  read -r -p "First backend port [20000]: " port_start
  port_start=${port_start:-20000}
  read -r -p "Last backend port [29999]: " port_end
  port_end=${port_end:-29999}
  read -r -p "Maximum public applications per account [10]: " max_per_account
  max_per_account=${max_per_account:-10}
  if [[ ! "$port_start" =~ ^[0-9]{1,5}$ || ! "$port_end" =~ ^[0-9]{1,5}$ || ! "$max_per_account" =~ ^[0-9]{1,4}$ ]] ||
     (( 10#$port_start < 1024 || 10#$port_start > 10#$port_end || 10#$port_end > 65535 ||
        10#$max_per_account < 1 || 10#$max_per_account > 1000 )); then
    echo "Invalid backend port pool or per-account limit." >&2
    exit 2
  fi
fi

if [[ "$proxy" != none ]]; then
  case "$proxy" in
    caddy) selected_service=caddy ;;
    nginx) selected_service=nginx ;;
    apache) selected_service=$([[ "$family" == debian ]] && echo apache2 || echo httpd) ;;
  esac
  for candidate in caddy nginx apache2 httpd; do
    if [[ "$candidate" != "$selected_service" ]] && systemctl is-active --quiet "$candidate"; then
      echo "Another reverse proxy is active ($candidate). Stop or migrate it before installing $proxy." >&2
      exit 1
    fi
  done
fi

packages=("$package")
[[ -n "$proxy_package" ]] && packages+=("$proxy_package")
packages+=("${extra_packages[@]}")
echo
echo "The package manager will install: ${packages[*]}"
if [[ "$family" == debian ]]; then
  "${sudo_cmd[@]}" apt-get install "${packages[@]}"
else
  "${sudo_cmd[@]}" dnf install "${packages[@]}"
fi

if [[ "$proxy" != none ]]; then
  "${sudo_cmd[@]}" /usr/libexec/podhost/proxy-setup \
    --proxy "$proxy" --domain "$domain" --tls-mode "$tls_mode" --cert "$cert" --key "$key" \
    --port-start "$port_start" --port-end "$port_end" --max-per-account "$max_per_account"
fi
