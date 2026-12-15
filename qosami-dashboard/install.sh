#!/usr/bin/env bash
set -euo pipefail

if [[ "$EUID" -ne 0 ]]; then
  echo "Run this installer with sudo on the Ubuntu/Debian server." >&2
  exit 1
fi
if ! command -v go >/dev/null 2>&1; then
  echo "Go 1.22 or newer is required. Install Go, then run this script again." >&2
  exit 1
fi
if ! command -v systemctl >/dev/null 2>&1; then
  echo "systemd is required for the always-on service." >&2
  exit 1
fi

source_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
install -d -o root -g root -m 0755 /opt/qosami-dashboard
if ! id qosami-dashboard >/dev/null 2>&1; then
  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin qosami-dashboard
fi

(
  cd "$source_dir"
  go build -trimpath -ldflags="-s -w" -o /opt/qosami-dashboard/server .
)
chown root:root /opt/qosami-dashboard/server
chmod 0755 /opt/qosami-dashboard/server
install -o root -g root -m 0644 "$source_dir/systemd/qosami-dashboard.service" \
  /etc/systemd/system/qosami-dashboard.service

if [[ ! -e /etc/qosami-dashboard.env ]]; then
  install -o root -g root -m 0600 "$source_dir/.env.example" /etc/qosami-dashboard.env
fi

systemctl daemon-reload
echo "Installed the dashboard binary and systemd unit."
echo "Edit /etc/qosami-dashboard.env with sudoedit; do not paste secrets into chat."
echo "Then run: systemctl enable --now qosami-dashboard"
