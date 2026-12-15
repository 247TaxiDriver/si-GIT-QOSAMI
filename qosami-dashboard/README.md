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

The installer must be run by you on your own Ubuntu/Debian machine; this
session cannot access your server or keep a service running for you.

1. Copy this directory to the server and ensure Go 1.22+ and systemd are
   available.
2. Run `sudo ./install.sh` from this directory. It builds the binary, creates
   a locked-down service account and installs the systemd unit. It does not
   start the service or alter Nginx.
3. Edit `/etc/qosami-dashboard.env` with `sudoedit`. Set the public HTTPS
   origin, Supabase URL and anon key, owner email, and optional read-only
   provider tokens. Keep this file root-owned with mode `0600`.
4. Configure your existing Nginx HTTPS virtual host to proxy the dashboard
   origin to `http://127.0.0.1:8765`. Preserve the original `Host` header and
   set `X-Real-IP` from Nginx's `$remote_addr` (do not pass a client-supplied
   value). Keep your existing TLS configuration and add HSTS at the TLS
   virtual host.
5. Add the exact Supabase redirect URL from the first section, then run:

   ```sh
   sudo systemctl enable --now qosami-dashboard
   sudo systemctl status qosami-dashboard
   ```

The service listens only on loopback. Do not expose port `8765` directly to the
internet. Check `/healthz` through the HTTPS reverse proxy for a basic liveness
response; it reveals no configuration or provider details.

Example location block for an existing TLS virtual host:

```nginx
location / {
    proxy_pass http://127.0.0.1:8765;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-Proto https;
}
```

## Local checks

```sh
go test ./...
go vet ./...
```
