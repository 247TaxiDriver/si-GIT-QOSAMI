# QOSAMI Control Room

This is the self-hosted, owner-only management dashboard for
`247TaxiDriver/si-GIT-QOSAMI`. It uses Go's standard library and runs on the
Ubuntu/Debian server where you deploy it.

## What it manages

- Supabase Auth emails a one-time sign-in link. A session is created only when
  the returned account matches `OWNER_EMAIL`.
- The dashboard lists, creates, edits, closes, and reopens issues in the
  configured GitHub repository. These actions are available only in the
  authenticated owner session and do not require a separate confirmation.
- GitHub repository access, GitLab identity, and Supabase Auth health are
  displayed. GitLab and Supabase are currently status-only.
- Provider tokens are kept in the root-owned systemd environment file; they
  are never sent to the browser or written to application logs.
- There is no arbitrary shell, port-scanning, general deployment, repository
  content, workflow, permission, or repository-deletion API.

This is a specific API management surface, not a generic proxy to all endpoints
of every platform.

## Configure Supabase Auth

1. Use a Supabase project with Auth email sign-in enabled and an account for the
   owner email.
2. Set the Supabase **Site URL** to the dashboard origin, for example
   `https://control.example.com`.
3. Add `https://control.example.com/auth/callback` to the allowed redirect
   URLs.
4. Configure email delivery in Supabase Auth. The app requests an OTP with
   `create_user=false`; it will not create accounts.
5. Use only the project's public anon key. Never use a `service_role`, secret
   key, or Supabase management token.

The application independently checks the returned email against
`OWNER_EMAIL`. Other accounts cannot receive a dashboard session.

## Configure provider access

For GitHub issue management, create a **fine-grained personal access token**
limited to `247TaxiDriver/si-GIT-QOSAMI`, with **Metadata: read-only** and
**Issues: read and write**. Do not grant Contents, Actions, Administration, or
organization permissions. The deployment script prompts for this token
without echoing it and stores it in the root-only environment file.

The default repository is `247TaxiDriver/si-GIT-QOSAMI`. To intentionally use
another repository you control, set `QOSAMI_GITHUB_REPOSITORY` in
`/etc/qosami-dashboard.env` to its exact `owner/repository` name.

For GitLab status only, use a separate token with `read_user` scope. Do not
reuse the GitHub token. A self-hosted GitLab can be configured through
`GITLAB_BASE_URL`.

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
public anon key; GitHub issue management and GitLab status tokens are optional
and hidden while typed. It installs Go if needed, builds the service,
configures Nginx and Certbot, creates a root-only credentials file, and enables
the systemd service. Before running it, point your domain's DNS A/AAAA records
to this server and allow inbound TCP 80/443 in its firewall. If the server has
an older Go than 1.22, upgrade Go first and rerun the command. The installer
refuses to overwrite an existing dashboard environment file or an unrelated
Nginx site.

Public ingress is HTTP/HTTPS on ports 80/443. The backend binds only to
loopback on port 8765, or picks a free unprivileged loopback port if 8765 is
occupied. If UFW is already enabled, the script allows TCP 80/443 only. It
never scans or opens every port, changes SSH rules, or enables a disabled
firewall.

After installation, set the Supabase Auth **Site URL** to
`https://your-domain.example` and add
`https://your-domain.example/auth/callback` to its allowed redirect URLs.

The service runs under systemd and restarts on failure. Provider status is
polled every five minutes and the open dashboard refreshes its view
periodically; this is not a guarantee of zero downtime.

## Local checks

```sh
go test ./...
go vet ./...
```
