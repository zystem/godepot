// The pages of godepot. They use only the API of /api/v1/ and keep the token in this page's memory, never in a cookie: a request made by another site carries no credential, so there is
// nothing to forge, and a reload asks again. Everything that comes from the server is put in with textContent, never as HTML.
"use strict";

let token = null;
let me = null;
const main = document.getElementById("main");
const nav = document.getElementById("nav");

function el(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "on") for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
    else if (v !== false && v !== null && v !== undefined) e.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) if (k !== null && k !== undefined && k !== false) e.append(k.nodeType ? k : document.createTextNode(String(k)));
  return e;
}

async function api(method, path, body) {
  const init = { method, headers: { Authorization: "Bearer " + token }, credentials: "omit" };
  if (body !== undefined) { init.headers["Content-Type"] = "application/json"; init.body = JSON.stringify(body); }
  const r = await fetch("/api/v1/" + path, init);
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { data = { error: text.slice(0, 200) }; }
  if (r.status === 401) { signOut(); throw new Error("the token is not valid any more: sign in again"); }
  if (!r.ok) throw new Error((data && data.error) || ("answer " + r.status));
  return data;
}

function when(t) { return t ? new Date(t * 1000).toISOString().replace(".000Z", "Z") : ""; }
function cell(k, v) {
  if (v === null || v === undefined) return "";
  if (typeof v === "object") return JSON.stringify(v);
  if ((k === "at" || k.endsWith("_at")) && typeof v === "number") return when(v);
  return String(v);
}

// table makes a table of rows (objects); actions(row) gives the buttons of a row.
function table(rows, cols, actions) {
  if (!rows || rows.length === 0) return el("p", { class: "note" }, "Nothing here.");
  cols = cols || Object.keys(rows[0]);
  return el("table", {},
    el("thead", {}, el("tr", {}, cols.map(c => el("th", {}, c)), actions ? el("th", {}) : null)),
    el("tbody", {}, rows.map(r => el("tr", {}, cols.map(c => el("td", {}, cell(c, r[c]))), actions ? el("td", {}, actions(r)) : null))));
}

function shown(view, ...kids) { main.replaceChildren(el("h1", {}, view), ...kids); }
function problem(e) { return el("p", { class: "error", role: "alert" }, e.message); }
async function guarded(fn) {
  try { await fn(); } catch (e) { main.append(problem(e)); }
}

const views = {
  // What the token may read: the repositories, and the files of one. Any account may open it; the admin pages are the others.
  async browse(extra, repo) {
    if (!repo) {
      const list = (await api("GET", "browse")).repositories;
      const link = r => el("a", { href: "#browse/" + encodeURIComponent(r.name) }, r.name);
      shown("Browse", list.length ? el("table", {},
        el("thead", {}, el("tr", {}, ["name", "format", "kind", "members"].map(c => el("th", {}, c)))),
        el("tbody", {}, list.map(r => el("tr", {}, el("td", {}, link(r)), el("td", {}, r.format), el("td", {}, r.kind), el("td", {}, (r.members || []).join(", ")))))) : el("p", { class: "note" }, "Nothing here: this token may not read any repository at its root."));
      return;
    }
    const prefix = el("input", { name: "prefix", value: extra && extra.prefix || "", autocomplete: "off" });
    const body = el("tbody", {});
    const more = el("button", { hidden: true }, "More");
    const note = el("p", { class: "note" });
    let next = "", shownRows = 0;
    const load = async reset => {
      if (reset) { body.replaceChildren(); next = ""; shownRows = 0; }
      const q = new URLSearchParams({ limit: "100" });
      if (prefix.value) q.set("prefix", prefix.value);
      if (next) q.set("after", next);
      const r = await api("GET", "browse/" + encodeURIComponent(repo) + "?" + q);
      for (const f of r.files) {
        body.append(el("tr", {}, ["path", "size", "digest", "component", "version", "created_by", "created_at"].map(c => el("td", { title: c === "digest" ? f[c] : null }, c === "digest" ? String(f[c]).slice(0, 12) : cell(c, f[c])))));
        shownRows++;
      }
      next = r.next || "";
      more.hidden = !next;
      note.textContent = shownRows === 0 && !next ? "No files." : shownRows + (shownRows === 1 ? " file shown" : " files shown") + (next ? ", more follow." : ".");
    };
    more.addEventListener("click", () => guarded(() => load(false)));
    const form = el("form", { on: { submit: ev => { ev.preventDefault(); guarded(() => load(true)); } } }, el("label", {}, "path begins with", prefix), el("button", { class: "primary" }, "Show"));
    shown(repo, el("p", {}, el("a", { href: "#browse" }, "all repositories")), form,
      el("table", {}, el("thead", {}, el("tr", {}, ["path", "size", "digest", "component", "version", "created_by", "created_at"].map(c => el("th", {}, c)))), body), note, more);
    await load(true);
  },

  async accounts() {
    const kind = el("select", { name: "kind" }, el("option", { value: "user" }, "user"), el("option", { value: "robot" }, "robot"));
    const name = el("input", { name: "name", required: true, autocomplete: "off" });
    const admin = el("input", { type: "checkbox", name: "admin" });
    const form = el("form", { on: { submit: async ev => {
      ev.preventDefault();
      await guarded(async () => { await api("POST", "accounts", { name: name.value, kind: kind.value, admin: admin.checked }); route(); });
    } } },
      el("label", {}, "name", name), el("label", {}, "kind", kind), el("label", {}, "admin", admin), el("button", { class: "primary" }, "Make account"));
    const list = (await api("GET", "accounts")).items;
    const toggle = r => el("button", { on: { click: async () => { await guarded(async () => { await api("POST", "accounts/" + encodeURIComponent(r.name) + (r.disabled ? "/enable" : "/disable")); route(); }); } } }, r.disabled ? "Enable" : "Disable");
    shown("Accounts", form, table(list, ["name", "kind", "admin", "disabled", "created_at", "source"], toggle));
  },

  async tokens(extra) {
    const secret = extra ? el("div", { class: "secret" }, el("p", {}, "This is the only time the token is shown:"), el("code", {}, extra.token)) : el("div", {});
    const account = el("input", { name: "account", value: me.account, required: true });
    const repos = el("input", { name: "repositories", value: "*", required: true });
    const actions = el("input", { name: "actions", value: "read", required: true });
    const hours = el("input", { name: "hours", type: "number", min: "1", value: "24", required: true });
    const note = el("input", { name: "note" });
    const split = s => s.split(",").map(x => x.trim()).filter(Boolean);
    const form = el("form", { on: { submit: async ev => {
      ev.preventDefault();
      await guarded(async () => {
        const r = await api("POST", "tokens", { account: account.value, scope: [{ repositories: split(repos.value), actions: split(actions.value) }], life_seconds: Number(hours.value) * 3600, note: note.value });
        route({ token: r.token });
      });
    } } },
      el("label", {}, "account", account), el("label", {}, "repositories (comma)", repos), el("label", {}, "actions (comma)", actions),
      el("label", {}, "hours", hours), el("label", {}, "note", note), el("button", { class: "primary" }, "Make token"));
    const list = (await api("GET", "tokens?all=1")).items;
    const revoke = r => r.revoked ? "revoked" : el("button", { on: { click: async () => { await guarded(async () => { await api("DELETE", "tokens/" + encodeURIComponent(r.id)); route(); }); } } }, "Revoke");
    shown("Tokens", form, secret, table(list, ["id", "account", "scope", "note", "created_at", "expires_at"], revoke));
  },

  async repositories() {
    const list = (await api("GET", "repositories")).items;
    shown("Repositories", table(list), el("p", { class: "note" }, "Set up through the API: docs/settings.md."));
  },

  async audit() {
    const r = await api("GET", "audit?limit=100");
    shown("Audit log", table(r.items, ["id", "at", "actor", "action", "repo", "path", "result", "detail"]));
  },

  async trash() {
    const r = await api("GET", "trash");
    const act = row => [
      el("button", { on: { click: async () => { await guarded(async () => { await api("POST", "trash/" + encodeURIComponent(row.id) + "/restore"); route(); }); } } }, "Restore"), " ",
      el("button", { on: { click: async () => { if (confirm("Empty this item now? This cannot be undone.")) await guarded(async () => { await api("DELETE", "trash/" + encodeURIComponent(row.id)); route(); }); } } }, "Empty"),
    ];
    shown("Trash", el("p", { class: "note" }, "Items are kept " + r.days + " days."), table(r.items, ["id", "repository", "name", "version", "deleted_at", "deleted_by", "reason", "bytes", "assets", "purge_at"], act));
  },
};
const adminViews = ["accounts", "tokens", "repositories", "audit", "trash"];
let mayAdmin = false;

async function route(extra) {
  const [view, arg] = (location.hash.slice(1) || (mayAdmin ? "accounts" : "browse")).split("/", 2);
  for (const a of nav.querySelectorAll("a")) a.toggleAttribute("aria-current", a.dataset.view === view);
  if (!views[view] || (adminViews.includes(view) && !mayAdmin)) { shown("Not found", el("p", {}, "No such page.")); return; }
  try {
    await views[view](extra, arg ? decodeURIComponent(arg) : "");
  } catch (e) { if (token) main.append(problem(e)); }
}

function signOut() {
  token = null; me = null; mayAdmin = false;
  nav.hidden = true; document.getElementById("logout").hidden = true; document.getElementById("who").textContent = "";
  loginPage();
}

function enter() {
  document.getElementById("who").textContent = me.account + (me.admin ? " (admin)" : "");
  document.getElementById("logout").hidden = false;
  mayAdmin = me.admin && (me.scope || []).some(g => (g.actions || []).includes("admin") && (g.repositories || []).includes("*"));
  nav.replaceChildren(...["browse", ...(mayAdmin ? adminViews : [])].map(v => el("a", { "data-view": v, href: "#" + v }, v[0].toUpperCase() + v.slice(1))));
  nav.hidden = false;
  shown("Loading");
  route();
}

async function useToken(t) {
  token = t;
  try { me = await api("GET", "whoami"); } catch (e) { token = null; throw e; }
  enter();
}

function loginPage(msg) {
  const account = el("input", { name: "account", autocomplete: "username", required: true });
  const password = el("input", { name: "password", type: "password", autocomplete: "current-password", required: true });
  const err = el("p", { class: "error", role: "alert" }, msg || "");
  const byPassword = el("form", { on: { submit: async ev => {
    ev.preventDefault();
    try {
      const r = await fetch("/api/v1/login", { method: "POST", credentials: "omit", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ account: account.value, password: password.value, life_seconds: 3600, note: "web pages" }) });
      const d = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(d.error || ("answer " + r.status));
      password.value = "";
      await useToken(d.token);
    } catch (e) { err.textContent = e.message; }
  } } }, el("label", {}, "account", account), el("label", {}, "password", password), el("button", { class: "primary" }, "Sign in"));
  const tok = el("input", { name: "token", type: "password", autocomplete: "off", required: true });
  const byToken = el("form", { on: { submit: async ev => {
    ev.preventDefault();
    try { const t = tok.value; tok.value = ""; await useToken(t); } catch (e) { err.textContent = e.message; }
  } } }, el("label", {}, "or a token", tok), el("button", {}, "Use token"));
  shown("Sign in", byPassword, byToken, err, el("p", { class: "note" }, "The token stays in this page only; a reload asks again."));
}

document.getElementById("logout").addEventListener("click", signOut);
window.addEventListener("hashchange", () => { if (token) route(); });
loginPage();
