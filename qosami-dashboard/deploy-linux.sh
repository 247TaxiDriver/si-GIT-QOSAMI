#!/usr/bin/env bash
set -Eeuo pipefail

readonly SERVICE_NAME="qosami-dashboard"
readonly APP_DIR="/opt/qosami-dashboard"
readonly ENV_FILE="/etc/qosami-dashboard.env"
readonly NGINX_AVAILABLE="/etc/nginx/sites-available/qosami-dashboard"
readonly NGINX_ENABLED="/etc/nginx/sites-enabled/qosami-dashboard"
BUILD_DIR=""
cleanup() {
  if [[ -n "$BUILD_DIR" && "$BUILD_DIR" == /tmp/qosami-dashboard-build.* ]]; then
    rm -rf -- "$BUILD_DIR"
  fi
}
trap cleanup EXIT

if [[ "$EUID" -ne 0 ]]; then
  echo "Run this script with sudo: sudo ./deploy-linux.sh" >&2
  exit 1
fi

if [[ ! -f /etc/os-release ]]; then
  echo "Cannot identify this Linux distribution." >&2
  exit 1
fi
# shellcheck disable=SC1091
. /etc/os-release
if [[ "${ID:-}" != "ubuntu" && "${ID:-}" != "debian" &&
      " ${ID_LIKE:-} " != *" debian "* ]]; then
  echo "This installer supports Ubuntu and Debian only." >&2
  exit 1
fi

if [[ -z "${SUDO_USER:-}" || "$SUDO_USER" == "root" ]]; then
  echo "Run with sudo from your normal login account so Go and source files can be found." >&2
  exit 1
fi
readonly LOGIN_USER="$SUDO_USER"
readonly SOURCE_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

read_value() {
  local prompt="$1" value
  while true; do
    read -r -p "$prompt: " value
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"
    if [[ -n "$value" ]]; then
      printf '%s' "$value"
      return
    fi
    echo "A value is required." >&2
  done
}

valid_https_origin() {
  [[ "$1" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]]
}

valid_supabase_url() {
  [[ "$1" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]]
}

valid_domain() {
  [[ ${#1} -le 253 &&
     "$1" =~ ^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$ ]]
}

valid_email() {
  [[ ${#1} -le 254 &&
     "$1" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$ ]]
}

valid_token() {
  [[ "$1" =~ ^[A-Za-z0-9._~+/-]+=*$ ]]
}

port_is_free() {
  if (( $1 < 1024 || $1 > 65535 )); then
    return 1
  fi
  python3 - "$1" <<'PY'
import socket
import sys

try:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as server:
        server.bind(("127.0.0.1", int(sys.argv[1])))
except (OSError, ValueError):
    raise SystemExit(1)
PY
}

find_local_port() {
  python3 - <<'PY'
import socket

with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as server:
    server.bind(("127.0.0.1", 0))
    print(server.getsockname()[1])
PY
}

echo "QOSAMI Control Room — Ubuntu/Debian deployment"
echo "This installs a private dashboard; external ingress is limited to HTTP/HTTPS."

domain="$(read_value 'Public dashboard domain (DNS A/AAAA must point to this server)')"
domain="${domain,,}"
valid_domain "$domain" || { echo "Invalid public domain." >&2; exit 1; }

owner_email="$(read_value 'Owner email (currently tourasami@gmail.com)')"
owner_email="${owner_email,,}"
valid_email "$owner_email" || { echo "Invalid owner email." >&2; exit 1; }

supabase_url="$(read_value 'Supabase project URL (https://<project>.supabase.co)')"
supabase_url="${supabase_url%/}"
valid_supabase_url "$supabase_url" || { echo "Invalid Supabase HTTPS origin." >&2; exit 1; }

read -r -s -p "Supabase public anon/publishable key (not service_role): " supabase_anon
printf '\n'
valid_token "$supabase_anon" || { echo "Invalid key characters." >&2; exit 1; }
if [[ "$supabase_anon" == sb_secret_* || "$supabase_anon" == *service_role* ]]; then
  echo "Secret/service_role keys are forbidden. Use a public anon/publishable key." >&2
  exit 1
fi

github_token=""
gitlab_token=""
read -r -p "Configure owner-only GitHub issue management now? [y/N] " answer
if [[ "$answer" =~ ^[Yy]$ ]]; then
  read -r -s -p "Fine-grained GitHub token (Metadata read + Issues read/write for this repository): " github_token
  printf '\n'
  valid_token "$github_token" || { echo "Invalid GitHub token characters." >&2; exit 1; }
fi
read -r -p "Configure GitLab read_user token now? [y/N] " answer
if [[ "$answer" =~ ^[Yy]$ ]]; then
  read -r -s -p "GitLab token (read_user only): " gitlab_token
  printf '\n'
  valid_token "$gitlab_token" || { echo "Invalid GitLab token characters." >&2; exit 1; }
fi

gitlab_base_url="https://gitlab.com"
read -r -p "GitLab HTTPS origin [https://gitlab.com]: " answer
if [[ -n "$answer" ]]; then
  gitlab_base_url="${answer%/}"
fi
[[ "$gitlab_base_url" =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]] || {
  echo "GitLab base URL must be an HTTPS origin without a path." >&2
  exit 1
}

if [[ -f "$ENV_FILE" ]]; then
  echo "$ENV_FILE already exists; refusing to replace existing credentials." >&2
  exit 1
fi
resume_nginx_site=false
if [[ -e "$NGINX_AVAILABLE" || -L "$NGINX_AVAILABLE" ||
      -e "$NGINX_ENABLED" || -L "$NGINX_ENABLED" ]]; then
  if [[ -f "$NGINX_AVAILABLE" && -L "$NGINX_ENABLED" &&
        "$(readlink -f "$NGINX_ENABLED")" == "$(readlink -f "$NGINX_AVAILABLE")" ]] &&
     grep -Fqx "# managed-by-qosami-dashboard" "$NGINX_AVAILABLE" &&
     grep -Fqx "    server_name $domain;" "$NGINX_AVAILABLE"; then
    resume_nginx_site=true
  else
    echo "An Nginx site named qosami-dashboard already exists and is not this install; refusing to overwrite it." >&2
    exit 1
  fi
fi

if ! command -v go >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1; then
  apt-get update
  missing_packages=()
  command -v go >/dev/null 2>&1 || missing_packages+=(golang-go)
  command -v python3 >/dev/null 2>&1 || missing_packages+=(python3)
  if ((${#missing_packages[@]})); then
    DEBIAN_FRONTEND=noninteractive apt-get install -y "${missing_packages[@]}"
  fi
fi
if ! command -v go >/dev/null 2>&1; then
  echo "Go installation failed." >&2
  exit 1
fi
go_version="$(go version | awk '{print $3}' | sed 's/^go//')"
if [[ "$go_version" =~ ^([0-9]+)\.([0-9]+) ]]; then
  go_major="${BASH_REMATCH[1]}"
  go_minor="${BASH_REMATCH[2]}"
else
  echo "Could not determine installed Go version." >&2
  exit 1
fi
if (( go_major < 1 || (go_major == 1 && go_minor < 22) )); then
  echo "Go 1.22 or newer is required (found $go_version). Install a newer Go toolchain first." >&2
  exit 1
fi

if ! getent ahosts "$domain" >/dev/null; then
  echo "DNS for $domain does not resolve yet; create the DNS record and rerun." >&2
  exit 1
fi

echo
echo "Ready to install the dashboard for https://$domain"
echo "This will install packages if needed, configure this Nginx site, request a TLS certificate,"
echo "create a root-only environment file, and enable the systemd service."
read -r -p "Continue? [y/N] " answer
if [[ ! "$answer" =~ ^[Yy]$ ]]; then
  echo "Cancelled; no system changes were made."
  exit 0
fi

if ! command -v nginx >/dev/null 2>&1 || ! command -v certbot >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y nginx certbot python3-certbot-nginx curl
elif ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y curl
fi

dashboard_port=8765
if [[ "$resume_nginx_site" == true ]]; then
  configured_port="$(sed -nE 's/^[[:space:]]*proxy_pass http:\/\/127\.0\.0\.1:([0-9]+);.*/\1/p' "$NGINX_AVAILABLE" | head -n 1)"
  proxy_count="$(grep -Ec '^[[:space:]]*proxy_pass http://127\.0\.0\.1:[0-9]+;[[:space:]]*$' "$NGINX_AVAILABLE" || true)"
  if [[ "$proxy_count" != "1" ]]; then
    echo "Managed Nginx site must contain exactly one loopback proxy; refusing to edit it." >&2
    exit 1
  fi
  if [[ "$configured_port" =~ ^[0-9]+$ ]] && port_is_free "$configured_port"; then
    dashboard_port="$configured_port"
  else
    dashboard_port="$(find_local_port)"
    if [[ -z "$configured_port" ]]; then
      echo "Managed Nginx site does not contain a valid local proxy port; refusing to edit it." >&2
      exit 1
    fi
    sed -i -E "s#(proxy_pass http://127\.0\.0\.1:)[0-9]+;#\1${dashboard_port};#" "$NGINX_AVAILABLE"
  fi
elif ! port_is_free "$dashboard_port"; then
  dashboard_port="$(find_local_port)"
fi

if ! id qosami-dashboard >/dev/null 2>&1; then
  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin qosami-dashboard
fi
install -d -o root -g root -m 0755 "$APP_DIR"
BUILD_DIR="$(mktemp -d /tmp/qosami-dashboard-build.XXXXXX)"
chown "$LOGIN_USER:$(id -gn "$LOGIN_USER")" "$BUILD_DIR"
(
  cd "$SOURCE_DIR"
  sudo -u "$LOGIN_USER" env CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$BUILD_DIR/server" .
)
install -o root -g root -m 0755 "$BUILD_DIR/server" "$APP_DIR/server"

if [[ "$resume_nginx_site" != true ]]; then
cat > "$NGINX_AVAILABLE" <<NGINX
# managed-by-qosami-dashboard
server {
    listen 80;
    listen [::]:80;
    server_name $domain;
    server_tokens off;

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/html;
    }

    location / {
        proxy_pass http://127.0.0.1:$dashboard_port;
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto https;
        proxy_connect_timeout 5s;
        proxy_read_timeout 20s;
    }
}
NGINX
ln -s "$NGINX_AVAILABLE" "$NGINX_ENABLED"
fi
nginx -t
systemctl enable --now nginx
systemctl reload nginx

if command -v ufw >/dev/null 2>&1 && ufw status | grep -q '^Status: active'; then
  ufw allow 80/tcp
  ufw allow 443/tcp
fi

if ! certbot --nginx --non-interactive --agree-tos --redirect \
     --email "$owner_email" -d "$domain"; then
  echo "TLS setup failed. The service is installed but will not be started without HTTPS." >&2
  echo "Check public DNS and firewall ports 80/443, then rerun Certbot manually." >&2
  exit 1
fi

umask 077
{
  printf 'DASHBOARD_ORIGIN=https://%s\n' "$domain"
  printf 'OWNER_EMAIL=%s\n' "$owner_email"
  printf 'SUPABASE_URL=%s\n' "$supabase_url"
  printf 'SUPABASE_ANON_KEY=%s\n' "$supabase_anon"
  printf 'GITHUB_REPOSITORY_TOKEN=%s\n' "$github_token"
  printf 'QOSAMI_GITHUB_REPOSITORY=247TaxiDriver/si-GIT-QOSAMI\n'
  printf 'GITLAB_READ_TOKEN=%s\n' "$gitlab_token"
  printf 'GITLAB_BASE_URL=%s\n' "$gitlab_base_url"
  printf 'LISTEN_ADDR=127.0.0.1:%s\n' "$dashboard_port"
} > "$ENV_FILE"
chown root:root "$ENV_FILE"
chmod 0600 "$ENV_FILE"

install -o root -g root -m 0644 "$SOURCE_DIR/systemd/qosami-dashboard.service" \
  /etc/systemd/system/qosami-dashboard.service
systemctl daemon-reload
systemctl enable --now "$SERVICE_NAME"
systemctl is-active --quiet "$SERVICE_NAME"
curl --fail --silent --show-error "https://$domain/healthz"

echo
echo "Dashboard deployed: https://$domain"
echo "Supabase Auth Site URL: https://$domain"
echo "Supabase allowed redirect URL: https://$domain/auth/callback"
echo "Check service: sudo systemctl status $SERVICE_NAME"
echo "Logs: sudo journalctl -u $SERVICE_NAME -n 50 --no-pager"
