"use strict";

const loginPanel = document.querySelector("#login-panel");
const dashboardPanel = document.querySelector("#dashboard-panel");
const loginForm = document.querySelector("#login-form");
const loginMessage = document.querySelector("#login-message");
const dashboardMessage = document.querySelector("#dashboard-message");
const integrations = document.querySelector("#integrations");
const issueList = document.querySelector("#issues-list");
const issueForm = document.querySelector("#issue-form");
const issueFormHeading = document.querySelector("#issue-form-heading");
const issueSubmit = document.querySelector("#issue-submit");
const issueCancel = document.querySelector("#issue-cancel");
let refreshing = false;
let editingIssue = null;
let githubRepository = "";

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

function showDashboard(email, repository) {
  loginPanel.hidden = true;
  dashboardPanel.hidden = false;
  document.querySelector("#owner-email").textContent = email;
  githubRepository = repository || "";
  document.querySelector("#github-repository-label").textContent =
    `GITHUB · ${githubRepository || "REPOSITORY NOT CONFIGURED"}`;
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

function setIssuesMessage(message) {
  document.querySelector("#issues-message").textContent = message;
}

function resetIssueForm() {
  editingIssue = null;
  issueForm.reset();
  issueFormHeading.textContent = "CREATE ISSUE";
  issueSubmit.textContent = "Create issue";
  issueCancel.hidden = true;
}

function renderIssues(items) {
  issueList.replaceChildren();
  if (items.length === 0) {
    const empty = document.createElement("p");
    empty.className = "muted";
    empty.textContent = "No issues match this filter.";
    issueList.append(empty);
    return;
  }
  for (const issue of items) {
    const card = document.createElement("article");
    card.className = "issue-card";
    const header = document.createElement("div");
    header.className = "issue-header";
    const title = document.createElement("a");
    const expectedPrefix = `https://github.com/${githubRepository}/issues/`;
    title.href = issue.html_url.startsWith(expectedPrefix)
      ? issue.html_url
      : `${expectedPrefix}${issue.number}`;
    title.target = "_blank";
    title.rel = "noopener noreferrer";
    title.textContent = `#${issue.number} ${issue.title}`;
    const state = document.createElement("span");
    state.className = `badge badge-${issue.state === "open" ? "connected" : "closed"}`;
    state.textContent = issue.state;
    header.append(title, state);

    const description = document.createElement("p");
    description.className = "issue-description";
    description.textContent = issue.body || "No description.";
    const meta = document.createElement("p");
    meta.className = "detail";
    const updatedAt = new Date(issue.updated_at);
    meta.textContent = `${issue.user?.login || "Unknown"} · ${
      Number.isNaN(updatedAt.getTime()) ? "updated time unavailable" : updatedAt.toLocaleString()
    }`;

    const actions = document.createElement("div");
    actions.className = "issue-actions";
    const edit = document.createElement("button");
    edit.type = "button";
    edit.className = "secondary";
    edit.textContent = "Edit";
    edit.addEventListener("click", () => {
      editingIssue = issue.number;
      document.querySelector("#issue-title").value = issue.title;
      document.querySelector("#issue-body").value = issue.body || "";
      issueFormHeading.textContent = `EDIT ISSUE #${issue.number}`;
      issueSubmit.textContent = "Save changes";
      issueCancel.hidden = false;
      document.querySelector("#issue-title").focus();
    });
    const toggle = document.createElement("button");
    toggle.type = "button";
    toggle.className = "secondary";
    toggle.textContent = issue.state === "open" ? "Close issue" : "Reopen issue";
    toggle.addEventListener("click", () => updateIssue(issue.number, { state: issue.state === "open" ? "closed" : "open" }));
    actions.append(edit, toggle);

    card.append(header, description, meta, actions);
    issueList.append(card);
  }
}

async function refreshIssues() {
  const button = document.querySelector("#issues-refresh");
  button.disabled = true;
  setIssuesMessage("");
  try {
    const state = document.querySelector("#issue-state").value;
    const result = await request(`/api/github/issues?state=${encodeURIComponent(state)}`);
    githubRepository = result.repository || githubRepository;
    document.querySelector("#github-repository-label").textContent = `GITHUB · ${githubRepository}`;
    renderIssues(result.issues || []);
    document.querySelector("#issues-heading").textContent = `Repository issues · ${result.repository}`;
  } catch (error) {
    if (error.message === "authentication_required") {
      showLogin("Your session expired. Request a new sign-in link.");
      return;
    }
    if (error.message === "github_repository_token_not_configured") {
      setIssuesMessage("GitHub is not configured yet. Add a repository-scoped token to the server environment.");
    } else {
      setIssuesMessage("Could not load issues. Check the GitHub token permissions and try again.");
    }
    issueList.replaceChildren();
  } finally {
    button.disabled = false;
  }
}

async function updateIssue(number, changes) {
  setIssuesMessage("");
  try {
    await request(`/api/github/issues/${number}`, {
      method: "PATCH",
      body: JSON.stringify(changes),
    });
    if (editingIssue === number) resetIssueForm();
    await refreshIssues();
  } catch (error) {
    setIssuesMessage(error.message === "github_repository_token_not_configured"
      ? "GitHub issue write token is not configured."
      : "Could not update the issue. Check token permissions and try again.");
  }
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
    await refreshIssues();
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
    showDashboard(result.email, result.github_repository);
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
document.querySelector("#issues-refresh").addEventListener("click", refreshIssues);
document.querySelector("#issue-state").addEventListener("change", refreshIssues);
issueCancel.addEventListener("click", resetIssueForm);
issueForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  issueSubmit.disabled = true;
  setIssuesMessage("");
  const values = new FormData(issueForm);
  const payload = {
    title: values.get("title"),
    body: values.get("body"),
  };
  try {
    if (editingIssue === null) {
      await request("/api/github/issues", {
        method: "POST",
        body: JSON.stringify(payload),
      });
    } else {
      await request(`/api/github/issues/${editingIssue}`, {
        method: "PATCH",
        body: JSON.stringify(payload),
      });
    }
    resetIssueForm();
    await refreshIssues();
  } catch (error) {
    setIssuesMessage(error.message === "github_repository_token_not_configured"
      ? "GitHub issue write token is not configured."
      : "Could not save the issue. Check the GitHub token permissions and try again.");
  } finally {
    issueSubmit.disabled = false;
  }
});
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
    showDashboard(result.email, result.github_repository);
    await refreshIntegrations();
  } catch {
    showLogin();
  }
}

start();
window.setInterval(() => {
  if (!document.hidden && !dashboardPanel.hidden) refreshIntegrations();
}, 60_000);
