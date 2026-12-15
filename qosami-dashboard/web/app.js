"use strict";

const loginPanel = document.querySelector("#login-panel");
const dashboardPanel = document.querySelector("#dashboard-panel");
const loginForm = document.querySelector("#login-form");
const loginMessage = document.querySelector("#login-message");
const dashboardMessage = document.querySelector("#dashboard-message");
const integrations = document.querySelector("#integrations");
let refreshing = false;

async function request(path, options = {}) {
  const response = await fetch(path, {
    credentials: "same-origin",
    cache: "no-store",
    ...options,
    headers: {
      "Content-Type": "application/json",
      ...(options.headers || {}),
    },
  });
  let payload = {};
  try {
    payload = await response.json();
  } catch {
    payload = {};
  }
  if (!response.ok) {
    throw new Error(payload.error || `Request failed (${response.status})`);
  }
  return payload;
}

function showLogin(message = "") {
  loginPanel.hidden = false;
  dashboardPanel.hidden = true;
  loginMessage.textContent = message;
}

function showDashboard(email) {
  loginPanel.hidden = true;
  dashboardPanel.hidden = false;
  document.querySelector("#owner-email").textContent = email;
}

function setMessage(element, message) {
  element.textContent = message;
}

function renderIntegrations(items, checkedAt) {
  integrations.replaceChildren();
  for (const item of items) {
    const card = document.createElement("article");
    card.className = "integration-card";

    const header = document.createElement("div");
    header.className = "card-header";
    const title = document.createElement("h3");
    title.textContent = item.provider;
    const badge = document.createElement("span");
    badge.className = `badge badge-${item.state}`;
    badge.textContent = item.state.replaceAll("_", " ");
    header.append(title, badge);

    const identity = document.createElement("p");
    identity.className = "identity";
    identity.textContent = item.identity || "No account identity";
    const detail = document.createElement("p");
    detail.className = "detail";
    detail.textContent = item.detail;

    card.append(header, identity, detail);
    integrations.append(card);
  }
  const timestamp = new Date(checkedAt);
  document.querySelector("#updated-at").textContent = Number.isNaN(timestamp.getTime())
    ? "Status time unavailable"
    : `Checked ${timestamp.toLocaleTimeString()}`;
}

async function refreshIntegrations(force = false) {
  if (refreshing) return;
  refreshing = true;
  const button = document.querySelector("#refresh-button");
  button.disabled = true;
  setMessage(dashboardMessage, "");
  try {
    const result = await request(`/api/integrations${force ? "?refresh=1" : ""}`);
    renderIntegrations(result.integrations || [], result.checked_at);
  } catch (error) {
    if (error.message === "authentication_required") {
      showLogin("Your session expired. Request a new sign-in link.");
      return;
    }
    setMessage(dashboardMessage, "Could not load service status. Try again shortly.");
  } finally {
    button.disabled = false;
    refreshing = false;
  }
}

async function finishSignIn() {
  const params = new URLSearchParams(window.location.search);
  const hashParams = new URLSearchParams(window.location.hash.slice(1));
  const tokenHash = params.get("token_hash");
  const accessToken = hashParams.get("access_token");
  const type = params.get("type") || hashParams.get("type");
  window.history.replaceState({}, document.title, "/");
  if ((!tokenHash && !accessToken) || !type) {
    showLogin("The sign-in link is invalid or expired. Request a new one.");
    return;
  }
  showLogin("Verifying your sign-in link…");
  try {
    const result = await request("/api/auth/callback", {
      method: "POST",
      body: JSON.stringify(
        tokenHash
          ? { token_hash: tokenHash, type }
          : { access_token: accessToken, type },
      ),
    });
    showDashboard(result.email);
    await refreshIntegrations();
  } catch {
    showLogin("The sign-in link could not be verified. Request a new one.");
  }
}

loginForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  const button = loginForm.querySelector("button");
  button.disabled = true;
  setMessage(loginMessage, "Requesting a sign-in link…");
  try {
    const email = new FormData(loginForm).get("email");
    const result = await request("/api/login", {
      method: "POST",
      body: JSON.stringify({ email }),
    });
    setMessage(loginMessage, result.message || "Check your email for a sign-in link.");
  } catch {
    setMessage(loginMessage, "Could not request a sign-in link. Try again shortly.");
  } finally {
    button.disabled = false;
  }
});

document.querySelector("#refresh-button").addEventListener("click", () => refreshIntegrations(true));
document.querySelector("#logout-button").addEventListener("click", async () => {
  try {
    await request("/api/logout", { method: "POST", body: "{}" });
    showLogin("You have signed out.");
  } catch {
    setMessage(dashboardMessage, "Could not sign out; your session may still be active.");
  }
});

async function start() {
  if (window.location.pathname === "/auth/callback") {
    await finishSignIn();
    return;
  }
  try {
    const result = await request("/api/me");
    showDashboard(result.email);
    await refreshIntegrations();
  } catch {
    showLogin();
  }
}

start();
window.setInterval(() => {
  if (!document.hidden && !dashboardPanel.hidden) refreshIntegrations();
}, 60_000);
