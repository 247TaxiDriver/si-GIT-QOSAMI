# QOSAMI Control Room — first release

This is a self-hosted, owner-only status dashboard for GitHub, GitLab, and
Supabase. It is a small Go service with no third-party Go dependencies. It is
not installed or running until you deploy it on your own Ubuntu/Debian host.

## What this release does

- Sends a Supabase Auth one-time sign-in link and only creates a session for
  `OWNER_EMAIL`.
- Keeps the session ID in an `HttpOnly`, `Secure`, `SameSite=Strict` cookie.
  Sessions are held in memory and expire; restarting the service signs out all
  devices.
- Checks the authenticated GitHub and GitLab identities using read-only API
  requests, and checks the Supabase Auth health endpoint using the public anon
  key.
- Reads provider tokens only from the root-owned systemd environment file.
  Tokens are never returned to the browser or written to application logs.
- Has no deploy, delete, permission-changing, arbitrary shell, or write-to-Git
  endpoints. A connected account does not grant those capabilities.

This is an initial status dashboard, not an integration with every platform.
Additional providers and write actions require separate, explicitly scoped
implementation and confirmation UX.

## Configure Supabase Auth

1. Use a Supabase project with Auth email sign-in enabled and an account for the
   owner email.
2. Set the Supabase **Site URL** to the dashboard origin, for example
   `https://control.example.com`.
3. Add the exact redirect URL `https://control.example.com/auth/callback` to the
   allowed redirect URLs.
4. Configure email delivery in Supabase Auth. The app requests an OTP with
   `create_user=false`; it will not create accounts.
5. Use only the project's public anon key here. Never use a `service_role`,
   secret key, or Supabase management token.

The application independently checks the returned email against
`OWNER_EMAIL`. An authenticated email that is not on that allowlist receives no
dashboard session.

## Connect GitHub and GitLab

Create separate read-only tokens and place them in the systemd environment
file. For GitHub, grant only the user identity/read metadata permissions needed
for `GET /user`. For GitLab, use the `read_user` scope. The service does not
accept tokens from the browser and does not make write requests.

For a self-hosted GitLab, set `GITLAB_BASE_URL` to its HTTPS origin. It is
validated at startup and cannot be changed through the web UI.

## Install on your server

On the Ubuntu/Debian server, run this single command as your normal sudo-enabled
user. It clones the current `main` branch into a temporary directory, starts
the interactive installer, then removes only that temporary checkout:

```sh
workdir="$(mktemp -d)" && trap 'rm -rf -- "$workdir"' EXIT && \
git clone --depth 1 https://github.com/247TaxiDriver/si-GIT-QOSAMI.git "$workdir/repo" && \
cd "$workdir/repo/qosami-dashboard" && sudo ./deploy-linux.sh
```

The installer asks for a public domain, owner email, Supabase project URL and
public anon key; provider tokens are optional and hidden while typed. It
installs Go if missing, builds the service, configures Nginx and Certbot,
creates a root-only credentials file, and enables the systemd service. Before
running it, point your domain's DNS A/AAAA records to this server and allow
inbound TCP 80/443 in its firewall. If the server has an older Go than 1.22,
upgrade Go first and rerun the command. The installer refuses to overwrite an
existing dashboard environment file or an Nginx site with the same name.

The public service uses HTTP/HTTPS on ports 80/443. Its backend binds only to
loopback on port 8765, or picks a free unprivileged loopback port if 8765 is
already occupied. If UFW is already enabled, the script adds allow rules for
TCP 80/443 only. It never scans or opens every port, changes SSH rules, or
enables a firewall that was disabled; those actions could expose unrelated
services or lock you out.

After it finishes, set the Supabase Auth **Site URL** to
`https://your-domain.example` and add
`https://your-domain.example/auth/callback` to the allowed redirect URLs. This
one Supabase dashboard step is required for email sign-in. Port 8765 remains
bound to loopback; do not expose it directly.

Check `/healthz` through HTTPS for a basic liveness response. The service runs
under systemd and restarts on failure. Provider status is polled every five
minutes in the background, and the dashboard refreshes its view while open.
This is availability monitoring, not a guarantee of zero downtime.

## Local checks

```sh
go test ./...
go vet ./...
```
