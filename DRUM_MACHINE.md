# Beat Lab

Beat Lab is a browser-based drum machine packaged as an installable Progressive Web App (PWA). It runs on Windows, Linux, macOS, iPhone, and iPad without separate platform builds. The sequencer and synthesized sounds work offline; pattern sync requires an internet connection and a Supabase project.

## One-command server deployment

The cross-platform PowerShell 7 installer is [`deploy.ps1`](deploy.ps1). From Windows PowerShell or Linux with `pwsh`, run `pwsh -File ./deploy.ps1` in the project directory. It uploads the PWA to an Ubuntu/Debian server over SSH, installs Nginx and Certbot, and requests/renews an HTTPS certificate. The computer running PowerShell needs the OpenSSH client; use an SSH account with `sudo` access.

Before deploying, point the domain's DNS A record at the server and allow inbound TCP ports 80 and 443 in the server/cloud firewall. The installer prompts for the server, domain, Let's Encrypt email, and Supabase project URL/publishable key. It never asks for a Supabase password or accepts a secret/service-role key. Configure Supabase's Site URL and allowed redirect URL to use the deployed HTTPS domain.

To enable signup and sync, run [`supabase/schema.sql`](supabase/schema.sql) once in the Supabase SQL Editor; the deployment script also saves a copy at `/opt/beat-lab/supabase/schema.sql` on the server. Running the installer configures the public Supabase client key, but it does not create or modify a Supabase account. Each device signs in to the same account in the app.

## Run and install

Serve this directory over HTTPS (or `localhost` while developing). A `file://` URL cannot register the offline service worker.

```sh
python3 -m http.server 8000
```

Open `http://localhost:8000` in a modern browser. Install from the browser's Install app menu on desktop. On iPhone or iPad, open the site in Safari, tap **Share**, then **Add to Home Screen**.

## Enable cross-device sync

1. Create a Supabase project and open its SQL Editor.
2. Run [`supabase/schema.sql`](supabase/schema.sql). Row-level security restricts every pattern to its owner.
3. In Supabase Auth URL Configuration, set the deployed app URL as the Site URL and allow it as a redirect URL for email confirmation.
4. In the app, open **Configure Supabase** and enter the project's URL and its **publishable** key (or legacy `anon` key). Never use a `service_role` or secret key in the browser.
5. Create an account with an email and password. If email confirmation is enabled, confirm the message before signing in.
6. Sign in on your other devices with the same account. Sync runs on sign-in and after changes, and can also be started with **Sync now**.

Patterns are saved locally for offline use. The cloud sync merges patterns by ID and keeps the most recently edited copy. Local deletions are queued until they can sync. Export and import provide a portable backup independent of an account.

The app stores its Supabase session in this browser so it can sync without repeated sign-ins. Use **Sign out** on shared devices. The Supabase publishable/anon key is intended for browser use; row-level security protects pattern data.

## Features

- 16-step sequencer with synthesized kick, snare, closed hat, and open hat.
- Tempo and swing controls, live preview, random pattern generation, and keyboard play/pause.
- Named local pattern library with import/export and per-pattern tempo.
- Optional Supabase email accounts and private cross-device pattern sync.
- Installable PWA shell with offline caching; no runtime JavaScript dependencies.
