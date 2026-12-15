#requires -Version 7.0

[CmdletBinding()]
param()

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Read-RequiredValue {
    param([string]$Prompt)
    while ($true) {
        $value = (Read-Host $Prompt).Trim()
        if ($value) { return $value }
        Write-Host "A value is required." -ForegroundColor Yellow
    }
}

function Assert-PublishableSupabaseKey {
    param([string]$Key)

    if ($Key -match "^sb_secret_" -or $Key -match "(?i)service[_-]?role") {
        throw "Do not enter a Supabase secret or service_role key. Use a publishable key or the legacy anon key."
    }
    if ($Key -match "^sb_publishable_[A-Za-z0-9_-]+$") { return }

    $parts = $Key.Split(".")
    if ($parts.Length -ne 3) {
        throw "The key must be a Supabase publishable key (sb_publishable_...) or a legacy anon JWT."
    }

    try {
        $payload = $parts[1].Replace("-", "+").Replace("_", "/")
        switch ($payload.Length % 4) {
            2 { $payload += "==" }
            3 { $payload += "=" }
        }
        $claimsJson = [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($payload))
        $claims = $claimsJson | ConvertFrom-Json
    }
    catch {
        throw "The Supabase JWT could not be validated. Check that you copied the publishable or legacy anon key."
    }

    if ($claims.role -ne "anon") {
        throw "The Supabase JWT is not an anon key. Never use a service_role or secret key in this browser app."
    }
}

$requiredFiles = @(
    "index.html",
    "manifest.webmanifest",
    "service-worker.js",
    "app-icon.svg",
    "app-icon.png",
    "app-icon-192.png",
    "supabase/schema.sql"
)
foreach ($file in $requiredFiles) {
    if (-not (Test-Path -LiteralPath (Join-Path $PSScriptRoot $file) -PathType Leaf)) {
        throw "Required project file is missing: $file"
    }
}

foreach ($command in @("ssh", "scp")) {
    if (-not (Get-Command $command -ErrorAction SilentlyContinue)) {
        throw "The OpenSSH '$command' command is required. Install the OpenSSH client and run this script again."
    }
}

$sshHost = Read-RequiredValue "Ubuntu/Debian server IP address or SSH hostname"
if ($sshHost -notmatch "^[A-Za-z0-9][A-Za-z0-9.-]*$") {
    throw "Enter a hostname or IPv4 address (IPv6 SSH addresses are not supported by this installer)."
}

$sshUser = Read-RequiredValue "SSH user with sudo access"
if ($sshUser -notmatch "^[a-z_][a-z0-9_-]*[$]?$") {
    throw "The SSH user name contains unsupported characters."
}

$domain = (Read-RequiredValue "Public domain name, for example beat.example.com").ToLowerInvariant()
if ($domain.Length -gt 253 -or $domain -notmatch "^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$") {
    throw "Enter a valid public DNS name (not localhost or an IP address)."
}

$email = Read-RequiredValue "Email address for Let's Encrypt certificate renewal notices"
if ($email -notmatch "^[A-Za-z0-9._%+-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$") {
    throw "Enter a valid email address."
}

$supabaseUrl = (Read-RequiredValue "Supabase project URL (for example https://your-project.supabase.co)").TrimEnd("/")
$parsedSupabaseUrl = $null
if (-not [Uri]::TryCreate($supabaseUrl, [UriKind]::Absolute, [ref]$parsedSupabaseUrl) -or
    $parsedSupabaseUrl.Scheme -ne "https" -or $parsedSupabaseUrl.AbsolutePath -ne "/" -or
    $parsedSupabaseUrl.Query -or $parsedSupabaseUrl.Fragment -or
    $parsedSupabaseUrl.UserInfo) {
    throw "Enter the HTTPS Supabase project URL without a path, query, or credentials."
}

$supabaseKey = Read-RequiredValue "Supabase publishable key or legacy anon key (never a secret/service_role key)"
Assert-PublishableSupabaseKey $supabaseKey

$target = "${sshUser}@${sshHost}"
$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) "beat-lab-deploy-$([Guid]::NewGuid().ToString('N'))"
$remoteStage = $null
$remoteStageForCleanup = $null

$remoteScript = @'
#!/usr/bin/env bash
set -Eeuo pipefail

domain="$1"
email="$2"
stage="$3"

if [[ "$EUID" -ne 0 ]]; then
  echo "This installer must run through sudo." >&2
  exit 1
fi
if [[ "$stage" != /tmp/beat-lab-deploy.* || ! -d "$stage" ]]; then
  echo "The temporary deployment directory is invalid." >&2
  exit 1
fi
trap 'rm -rf -- "$stage"' EXIT

if [[ ! -r /etc/os-release ]]; then
  echo "Cannot identify the Linux distribution." >&2
  exit 1
fi
. /etc/os-release
if [[ "${ID:-}" != ubuntu && "${ID:-}" != debian && " ${ID_LIKE:-} " != *" debian "* ]]; then
  echo "This installer supports Ubuntu and Debian servers." >&2
  exit 1
fi

apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y nginx certbot python3-certbot-nginx

root="/var/www/beat-lab"
install -d -o www-data -g www-data -m 0755 "$root"
for asset in index.html manifest.webmanifest service-worker.js supabase-config.js app-icon.svg app-icon.png app-icon-192.png; do
  if [[ ! -f "$stage/$asset" ]]; then
    echo "Deployment asset is missing: $asset" >&2
    exit 1
  fi
  install -o www-data -g www-data -m 0644 "$stage/$asset" "$root/$asset"
done

install -d -m 0755 /opt/beat-lab/supabase
install -o root -g root -m 0644 "$stage/schema.sql" /opt/beat-lab/supabase/schema.sql

site_file="/etc/nginx/sites-available/beat-lab"
enabled_file="/etc/nginx/sites-enabled/beat-lab"
cert_file="/etc/letsencrypt/live/$domain/fullchain.pem"
if [[ -e "$site_file" ]] && ! grep -q "managed-by-beat-lab-deploy" "$site_file"; then
  echo "$site_file already exists and is not managed by this installer; refusing to overwrite it." >&2
  exit 1
fi
if [[ -e "$site_file" ]] && ! grep -Fq "server_name $domain;" "$site_file"; then
  echo "$site_file is managed by this installer but is configured for another domain; refusing to change it." >&2
  exit 1
fi
if [[ -f "$cert_file" && ! -e "$site_file" ]]; then
  echo "A certificate already exists for $domain but this installer has no matching Nginx config; refusing to replace server configuration." >&2
  exit 1
fi

if [[ ! -e "$site_file" ]]; then
  cat > "$site_file" <<NGINX
# managed-by-beat-lab-deploy
server {
    listen 80;
    server_name $domain;
    root /var/www/beat-lab;
    index index.html;
    server_tokens off;
    autoindex off;

    include /etc/nginx/mime.types;

    add_header X-Content-Type-Options "nosniff" always;
    add_header Referrer-Policy "strict-origin-when-cross-origin" always;
    add_header X-Frame-Options "DENY" always;
    add_header Permissions-Policy "camera=(), microphone=(), geolocation=()" always;
    add_header Content-Security-Policy "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' https:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'" always;

    location = /supabase-config.js {
        try_files \$uri =404;
    }

    location = /service-worker.js {
        try_files \$uri =404;
    }

    location = /manifest.webmanifest {
        default_type application/manifest+json;
        try_files \$uri =404;
    }

    location ^~ /supabase/ {
        deny all;
    }

    location / {
        try_files \$uri \$uri/ =404;
    }
}
NGINX
fi

if [[ -e "$enabled_file" && ! -L "$enabled_file" ]]; then
  echo "$enabled_file exists and is not a symlink; refusing to replace it." >&2
  exit 1
fi
if [[ -L "$enabled_file" && "$(readlink "$enabled_file")" != "$site_file" ]]; then
  echo "$enabled_file points to another site; refusing to replace it." >&2
  exit 1
fi

ln -sfn "$site_file" "$enabled_file"
nginx -t
systemctl enable --now nginx
systemctl reload nginx

if [[ ! -f "$cert_file" ]]; then
  certbot --nginx --non-interactive --agree-tos --no-eff-email \
    --email "$email" --domain "$domain" --redirect
else
  echo "Existing Let's Encrypt certificate found; keeping the existing HTTPS configuration."
fi

if systemctl list-unit-files certbot.timer --no-legend 2>/dev/null | grep -q '^certbot.timer'; then
  systemctl enable --now certbot.timer
fi

nginx -t
systemctl reload nginx
echo
echo "Beat Lab is installed at https://$domain/"
echo "Supabase schema: /opt/beat-lab/supabase/schema.sql"
echo "If you have not applied it yet, paste that SQL into your Supabase project's SQL Editor."
'@

try {
    New-Item -ItemType Directory -Path $tempRoot -Force | Out-Null
    $config = @{
        url     = $supabaseUrl
        anonKey = $supabaseKey
    } | ConvertTo-Json -Compress
    $configJs = "window.BEAT_LAB_SUPABASE_CONFIG = $config;`n"

    Set-Content -LiteralPath (Join-Path $tempRoot "supabase-config.js") -Value $configJs -Encoding utf8
    Set-Content -LiteralPath (Join-Path $tempRoot "deploy-remote.sh") -Value $remoteScript -Encoding utf8
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot "supabase/schema.sql") -Destination (Join-Path $tempRoot "schema.sql")

    & ssh $target "true"
    if ($LASTEXITCODE -ne 0) {
        throw "SSH connection failed. Check the server address, SSH key, and host-key prompt."
    }

    $stageOutput = & ssh $target 'stage=$(mktemp -d /tmp/beat-lab-deploy.XXXXXX) && chmod 755 "$stage" && printf "%s" "$stage"'
    if ($LASTEXITCODE -ne 0) {
        throw "Could not create a temporary deployment directory on the server."
    }
    $remoteStage = ($stageOutput -join "").Trim()
    if ($remoteStage -notmatch "^/tmp/beat-lab-deploy\.[A-Za-z0-9]+$") {
        throw "The server returned an invalid temporary deployment path."
    }
    $remoteStageForCleanup = $remoteStage

    $uploadPaths = @(
        (Join-Path $PSScriptRoot "index.html"),
        (Join-Path $PSScriptRoot "manifest.webmanifest"),
        (Join-Path $PSScriptRoot "service-worker.js"),
        (Join-Path $PSScriptRoot "app-icon.svg"),
        (Join-Path $PSScriptRoot "app-icon.png"),
        (Join-Path $PSScriptRoot "app-icon-192.png"),
        (Join-Path $tempRoot "supabase-config.js"),
        (Join-Path $tempRoot "schema.sql"),
        (Join-Path $tempRoot "deploy-remote.sh")
    )
    & scp @uploadPaths ("{0}:{1}/" -f $target, $remoteStage)
    if ($LASTEXITCODE -ne 0) {
        throw "Uploading the app failed."
    }

    Write-Host "`nInstalling Nginx and requesting the HTTPS certificate. Sudo may ask for your server password." -ForegroundColor Cyan
    $remoteCommand = "sudo bash '$remoteStage/deploy-remote.sh' '$domain' '$email' '$remoteStage'"
    & ssh -t $target $remoteCommand
    if ($LASTEXITCODE -ne 0) {
        throw "The remote installation did not complete. Review the server output above."
    }

    Write-Host "`nBefore signing up for cloud sync, open supabase/schema.sql from this project and run it in the Supabase SQL Editor." -ForegroundColor Yellow
    Write-Host "In Supabase Auth URL Configuration, set https://$domain as the Site URL and an allowed redirect URL."
    Write-Host "On iPhone/iPad, open the HTTPS URL in Safari and choose Share > Add to Home Screen."
}
finally {
    if ($remoteStageForCleanup -and $remoteStageForCleanup -match "^/tmp/beat-lab-deploy\.[A-Za-z0-9]+$") {
        & ssh $target "rm -rf -- '$remoteStageForCleanup'" 2>$null | Out-Null
    }
    if (Test-Path -LiteralPath $tempRoot) {
        Remove-Item -LiteralPath $tempRoot -Recurse -Force
    }
}
