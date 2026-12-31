"use strict";

/* ------------------------------------------------------------------ utils */

const $ = (sel, root) => (root || document).querySelector(sel);
const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));

function esc(value) {
  return String(value == null ? "" : value)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function bytes(n) {
  n = Number(n);
  if (!isFinite(n) || n <= 0) return "0 Б";
  const units = ["Б", "КБ", "МБ", "ГБ", "ТБ"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n.toFixed(0) : n.toFixed(n < 10 ? 2 : 1)) + " " + units[i];
}

function rate(n) {
  n = Number(n);
  if (!isFinite(n) || n <= 0) return "0 Б/с";
  return bytes(n) + "/с";
}

function duration(sec) {
  sec = Math.floor(Number(sec) || 0);
  if (sec <= 0) return "—";
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return d + " д " + h + " ч";
  if (h > 0) return h + " ч " + m + " мин";
  if (m > 0) return m + " мин";
  return sec + " с";
}

function ago(ts) {
  if (!ts) return "—";
  const sec = Math.max(0, Math.round((Date.now() - Number(ts)) / 1000));
  if (sec < 5) return "только что";
  if (sec < 60) return sec + " с назад";
  if (sec < 3600) return Math.round(sec / 60) + " мин назад";
  if (sec < 86400) return Math.round(sec / 3600) + " ч назад";
  return Math.round(sec / 86400) + " дн назад";
}

function num(value, digits) {
  const n = Number(value);
  if (!isFinite(n)) return esc(value);
  const d = digits == null ? (Math.abs(n) < 10 && n % 1 !== 0 ? 1 : 0) : digits;
  return n.toFixed(d);
}

function fmtValue(value) {
  if (value === null || value === undefined) return "—";
  if (typeof value === "boolean") return value ? "да" : "нет";
  if (typeof value === "number") return num(value);
  if (typeof value === "string") return value === "" ? "—" : value;
  if (Array.isArray(value)) return value.length + " эл.";
  if (typeof value === "object") {
    const keys = Object.keys(value);
    const preview = keys.slice(0, 3).map(k => k + ": " + fmtValue(value[k])).join(", ");
    return "{" + preview + (keys.length > 3 ? ", …" : "") + "}";
  }
  return String(value);
}

function pretty(value) {
  try { return JSON.stringify(value, null, 2); } catch (e) { return String(value); }
}

// Inline Lucide icon from the sprite in index.html. Icons inherit the text
// colour (currentColor) and share one stroke weight across the whole panel.
function icon(name, cls) {
  return `<svg class="ico${cls ? " " + cls : ""}" aria-hidden="true" focusable="false"><use href="#i-${name}"></use></svg>`;
}

let toastTimer = 0;
function toast(message, kind) {
  const el = $("#toast");
  el.textContent = message;
  el.className = "toast " + (kind || "");
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 4200);
}

/* ------------------------------------------------------------ formatting */

function parseTs(ts) {
  if (typeof ts === "number") return ts;
  if (!ts) return 0;
  const parsed = Date.parse(ts);
  return isFinite(parsed) ? parsed : 0;
}

function pad2(n) {
  return n < 10 ? "0" + n : String(n);
}

function fmtDateTime(ts) {
  const ms = parseTs(ts);
  if (!ms) return "—";
  const d = new Date(ms);
  return pad2(d.getDate()) + "." + pad2(d.getMonth() + 1) + "." + d.getFullYear() +
    " " + pad2(d.getHours()) + ":" + pad2(d.getMinutes()) + ":" + pad2(d.getSeconds());
}

function fmtCompactDateTime(ts) {
  const ms = parseTs(ts);
  if (!ms) return "—";
  const d = new Date(ms);
  const now = new Date();
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
  const time = pad2(d.getHours()) + ":" + pad2(d.getMinutes()) + ":" + pad2(d.getSeconds());
  return sameDay ? time : pad2(d.getDate()) + "." + pad2(d.getMonth() + 1) + " " + time;
}

function fmtMs(ms) {
  const n = Number(ms);
  if (!isFinite(n) || n < 0) return "—";
  if (n < 1000) return Math.round(n) + " мс";
  if (n < 60000) return (n / 1000).toFixed(n < 10000 ? 2 : 1) + " с";
  return Math.floor(n / 60000) + " мин " + Math.round((n % 60000) / 1000) + " с";
}

const PAGE_TITLES = {
  dashboard: "Обзор",
  devices: "Устройства",
  "relays-actions": "Реле и действия",
  automation: "Автоматизация",
  state: "Состояние",
  integrations: "Интеграции",
  tools: "Инструменты",
  settings: "Настройки"
};

// Подвкладки разделов. kind определяет рендерер app.js, а platform —
// встроенную секцию из platform.js (section).
const SUBTABS = {
  devices: [
    { id: "devices", label: "Устройства", icon: "plug", kind: "devices" },
    { id: "rooms-templates", label: "Комнаты и шаблоны", icon: "layout-dashboard", kind: "platform", section: "devices" }
  ],
  "relays-actions": [
    { id: "relays", label: "Реле", icon: "zap", kind: "platform", section: "relays" },
    { id: "actions", label: "Действия", icon: "mouse-pointer-click", kind: "buttons" }
  ],
  automation: [
    { id: "automations", label: "Автоматизации", icon: "sparkles", kind: "platform", section: "automations" },
    { id: "filters", label: "Фильтры", icon: "filter", kind: "filters" }
  ],
  state: [
    { id: "system", label: "Система", icon: "cpu", kind: "state-system" },
    { id: "sensors", label: "Сенсоры", icon: "thermometer", kind: "platform", section: "sensors" },
    { id: "topics", label: "Темы состояния", icon: "activity", kind: "topics" }
  ],
  integrations: [
    { id: "matter-bridge", label: "Matter · мост", icon: "router", kind: "matter-bridge" },
    { id: "matter-controller", label: "Matter · контроллер", icon: "cpu", kind: "platform", section: "matter" },
    { id: "http", label: "HTTP Engine", icon: "globe", kind: "platform", section: "http" },
    { id: "network", label: "Сеть", icon: "network", kind: "platform", section: "network" }
  ],
  tools: [
    { id: "diagnostics", label: "Диагностика", icon: "activity", kind: "platform", section: "diagnostics" },
    { id: "backups", label: "Бэкапы", icon: "database", kind: "platform", section: "backups" },
    { id: "plugins", label: "Плагины", icon: "code-2", kind: "platform", section: "plugins" },
    { id: "security", label: "Безопасность", icon: "shield-check", kind: "platform", section: "security" },
    { id: "events", label: "WebSocket", icon: "terminal", kind: "platform", section: "events" },
    { id: "overview", label: "Обзор платформы", icon: "layout-dashboard", kind: "platform", section: "overview" }
  ]
};

// Маршрутизация platform-секций в новое меню: section -> [вкладка, подвкладка].
const PLATFORM_ROUTES = {
  overview: ["tools", "overview"],
  devices: ["devices", "rooms-templates"],
  sensors: ["state", "sensors"],
  relays: ["relays-actions", "relays"],
  automations: ["automation", "automations"],
  http: ["integrations", "http"],
  network: ["integrations", "network"],
  matter: ["integrations", "matter-controller"],
  diagnostics: ["tools", "diagnostics"],
  backups: ["tools", "backups"],
  plugins: ["tools", "plugins"],
  security: ["tools", "security"],
  events: ["tools", "events"]
};

function setPageTitle(tab) {
  const title = PAGE_TITLES[tab] || "Панель";
  const el = $("#page-title");
  if (el) el.textContent = title;
  const brand = ($("#brand-name") && $("#brand-name").textContent.trim()) || "Router Matter";
  document.title = title + " — " + brand;
}

/* ------------------------------------------------------------- navigation */

function defaultSub(tab) {
  const list = SUBTABS[tab] || [];
  return list.length ? list[0].id : "";
}

function currentSub(tab) {
  tab = tab || S.tab;
  const list = SUBTABS[tab] || [];
  if (!list.length) return "";
  const want = (S.sub && S.sub[tab]) || "";
  return list.some(x => x.id === want) ? want : list[0].id;
}

function currentSubDef(tab) {
  tab = tab || S.tab;
  const list = SUBTABS[tab] || [];
  const id = currentSub(tab);
  return list.find(x => x.id === id) || null;
}

function currentKind() {
  if (S.tab === "dashboard") return "dashboard";
  if (S.tab === "settings") return "settings";
  const def = currentSubDef();
  return def ? def.kind : "dashboard";
}

function subTabsHtml() {
  const list = SUBTABS[S.tab] || [];
  if (!list.length) return "";
  const cur = currentSub();
  return `<nav class="subtabs" aria-label="Подразделы">
    ${list.map(s => `<button type="button" class="subtab${s.id === cur ? " active" : ""}" data-sub="${esc(s.id)}"${s.id === cur ? ' aria-current="page"' : ""}>${icon(s.icon)}<span>${esc(s.label)}</span></button>`).join("")}
  </nav>`;
}

function syncPlatformEmbed(section) {
  if (!window.RMPlatform) return `<div class="card"><div class="empty">Платформа недоступна</div></div>`;
  if (typeof RMPlatform.activateEmbedded === "function") RMPlatform.activateEmbedded(section);
  const body = typeof RMPlatform.renderEmbedded === "function" ? RMPlatform.renderEmbedded() : RMPlatform.render();
  return `<div id="pf-embed" class="pf-section">${body}</div>`;
}

// Маршрутизатор из platform.js: кнопки [data-pfs] внутри встроенных секций
// открывают соответствующую host-подвкладку вместо отдельной вкладки.
window.RMHost = {
  openPlatformSection(section) {
    const route = PLATFORM_ROUTES[section];
    if (!route) return false;
    selectTab(route[0], route[1]);
    return true;
  }
};

/* --------------------------------------------------------- action helpers */

function humanizeId(id) {
  const s = String(id || "").replace(/[_\-.]+/g, " ").replace(/\s+/g, " ").trim();
  if (!s) return "";
  return s.charAt(0).toUpperCase() + s.slice(1);
}

function actionButtonFor(id) {
  const buttons = (S.config && S.config.buttons) || [];
  for (const b of buttons) { if (b && b.action === id) return b; }
  return null;
}

function actionEndpointFor(id) {
  const endpoints = (S.config && S.config.endpoints) || [];
  for (const ep of endpoints) { if (ep && ep.write && ep.write.action === id) return ep; }
  return null;
}

function actionDisplayName(id, a) {
  a = a || ((S.config && S.config.actions) || {})[id] || {};
  const btn = actionButtonFor(id);
  if (btn && btn.name) return btn.name;
  const ep = actionEndpointFor(id);
  if (ep && ep.name) return ep.name;
  return humanizeId(id) || String(id || "");
}

function actionTypeIcon(type) {
  switch (type) {
    case "shell": return "terminal";
    case "http": return "globe";
    case "ubus": return "network";
    case "rci": return "sliders-horizontal";
    case "sequence": return "list";
    default: return "zap";
  }
}

function describeAction(a) {
  a = a || {};
  switch (a.type) {
    case "shell": return Array.isArray(a.command) ? a.command.join(" ") : (a.command || "");
    case "http": return (a.method || "GET") + " " + (a.url || "");
    case "ubus": return "ubus call " + (a.method || "");
    case "rci": return "RCI " + (a.path || "");
    case "sequence": return (a.steps || []).length + " шагов";
    default: return a.type || "";
  }
}

function isDangerousAction(id, a) {
  a = a || {};
  const btn = actionButtonFor(id);
  if (btn && (btn.confirm || btn.color === "danger")) return true;
  const rx = /(?:^|[^a-z0-9])(reboot|poweroff|shutdown|halt|reset|firstboot|factory[_-]?reset)(?:[^a-z0-9]|$)/i;
  if (rx.test(String(id || ""))) return true;
  const cmd = Array.isArray(a.command) ? a.command.join(" ") : (typeof a.command === "string" ? a.command : "");
  if (cmd) {
    if (/(?:^|[^a-z0-9])(reboot|poweroff|shutdown|halt|firstboot|factory[_-]?reset)(?:[^a-z0-9]|$)/i.test(cmd)) return true;
    if (/\brm\s+-[a-z]*r[a-z]*f\b|\brm\s+-[a-z]*f[a-z]*r\b|--no-preserve-root/i.test(cmd)) return true;
  }
  return false;
}

function auditKey(entry) {
  if (!entry) return "";
  return String(entry.ts || "") + "|" + String(entry.id || "");
}

function dedupeAudit(list) {
  const seen = new Set();
  const out = [];
  for (const entry of list || []) {
    if (!entry) continue;
    const key = auditKey(entry);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(entry);
  }
  return out;
}

function auditByAction() {
  const map = {};
  const list = (S.audit || []).slice().sort((x, y) => parseTs(y.ts) - parseTs(x.ts));
  for (const entry of list) {
    if (!entry || !entry.id) continue;
    if (!map[entry.id]) map[entry.id] = entry;
  }
  return map;
}

function auditResultBadge(entry) {
  if (!entry) return "";
  if (entry.ok) return `<span class="badge ok">успешно</span>`;
  const title = entry.error ? ` title="${esc(entry.error)}"` : "";
  return `<span class="badge bad"${title}>ошибка</span>`;
}

function triggerLabel(trigger) {
  const t = String(trigger || "").trim();
  if (!t) return "вручную";
  if (t === "web") return "вручную (веб)";
  if (t === "cli") return "CLI";
  if (t.startsWith("filter:")) return "фильтр " + t.slice(7);
  if (t.startsWith("matter:button:")) return "Matter-кнопка " + t.slice(14);
  if (t.startsWith("matter:endpoint:")) return "Matter " + t.slice(16);
  return t;
}

function friendlyActionError(err, id, res) {
  const data = res || (err && err.data) || {};
  const raw = String((data && data.error) || (err && err.message) || "неизвестная ошибка");
  if (/unknown action/i.test(raw)) return "действие не найдено в текущей конфигурации";
  if (/is disabled/i.test(raw)) return "действие выключено в конфигурации";
  if (/already running/i.test(raw)) return "действие уже выполняется";
  if (/CLI-only/i.test(raw)) return "действие доступно только из CLI";
  if (/actions are disabled|forbidden/i.test(raw)) return "запуск действий запрещён в настройках";
  if (/deadline exceeded|timed out/i.test(raw)) return "превышено время ожидания";
  if (err && err.status === 401) return "сессия истекла — войдите заново";
  if (err && err.status === 404) return "действие не найдено на сервере";
  return raw;
}

function shellQuote(value) {
  const s = String(value == null ? "" : value);
  if (s === "") return "''";
  if (/^[A-Za-z0-9_@%+=:,./-]+$/.test(s)) return s;
  return "'" + s.replace(/'/g, "'\\''") + "'";
}

function commandBlocksFor(a) {
  a = a || {};
  const blocks = [];
  const type = a.type;
  if (type === "shell") {
    const cmd = Array.isArray(a.command) ? a.command.map(shellQuote).join(" ") : String(a.command || "");
    if (cmd) blocks.push({ title: "Команда shell", text: cmd });
  } else if (type === "http") {
    let text = (a.method || "GET") + " " + (a.url || "");
    const headers = a.headers || {};
    const keys = Object.keys(headers);
    if (keys.length) text += "\n" + keys.map(k => k + ": " + headers[k]).join("\n");
    if (a.body !== undefined && a.body !== null && a.body !== "") {
      text += "\n\n" + (typeof a.body === "string" ? a.body : pretty(a.body));
    }
    blocks.push({ title: "HTTP-запрос", text });
  } else if (type === "ubus") {
    let text = "ubus call " + (a.method || "");
    if (a.args !== undefined && a.args !== null) {
      text += " " + shellQuote(typeof a.args === "string" ? a.args : JSON.stringify(a.args));
    }
    blocks.push({ title: "ubus", text });
  } else if (type === "rci") {
    let text = "RCI " + (a.path || "");
    if (a.body !== undefined && a.body !== null && a.body !== "") {
      text += "\n\n" + (typeof a.body === "string" ? a.body : pretty(a.body));
    }
    blocks.push({ title: "RCI", text });
  } else if (type === "sequence") {
    (a.steps || []).forEach((s, i) => {
      const parts = [];
      if (s.action) parts.push("Действие: " + s.action + (s.params ? " " + JSON.stringify(s.params) : ""));
      if (s.http) {
        let http = "HTTP: " + (s.http.method || "GET") + " " + (s.http.url || "");
        if (s.http.body !== undefined && s.http.body !== null) {
          http += "\n" + (typeof s.http.body === "string" ? s.http.body : pretty(s.http.body));
        }
        parts.push(http);
      }
      if (s.set) parts.push("Установить: " + s.set.topic + " = " + JSON.stringify(s.set.value));
      blocks.push({ title: "Шаг " + (i + 1), text: parts.join("\n") || "—" });
    });
    if (!blocks.length) blocks.push({ title: "sequence", text: "шаги не заданы" });
  }
  return blocks;
}

function cmdBlocksHtml(blocks) {
  if (!blocks || !blocks.length) return "";
  return `<div class="cmd-blocks">${blocks.map(b => `
    <div class="cmd-block">
      <div class="cmd-block-head">
        <span class="cmd-block-title">${esc(b.title)}</span>
        <button class="btn small icon-only" type="button" data-act="copy-cmd" data-copy="${esc(b.text)}" title="Скопировать" aria-label="Скопировать: ${esc(b.title)}">${icon("copy")}</button>
      </div>
      <pre class="cmd-code">${esc(b.text)}</pre>
    </div>`).join("")}</div>`;
}

function actionCmdDisclosure(a) {
  const blocks = commandBlocksFor(a);
  if (!blocks.length) return "";
  return `<details class="disclosure cmd-disclosure">
    <summary>${icon("chevron-down")}<span>Команда${blocks.length > 1 ? " · " + blocks.length : ""}</span></summary>
    <div class="disclosure-body">${cmdBlocksHtml(blocks)}</div>
  </details>`;
}

async function copyText(text) {
  const value = String(text == null ? "" : text);
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(value);
      return true;
    }
  } catch (e) {}
  try {
    const ta = document.createElement("textarea");
    ta.value = value;
    ta.setAttribute("readonly", "");
    ta.className = "clip-proxy";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  } catch (e) {
    return false;
  }
}

/* -------------------------------------------------------------------- api */

// web.auth.mode = "token": the token is returned by /api/login and kept for
// this browser tab only (sessionStorage). It travels as X-Auth-Token on REST
// calls and as ?token= on EventSource/WebSocket. Password and none modes do
// not keep a token in the browser.
const AUTH_STORAGE_KEY = "rm-auth-token";

function storedAuthToken() {
  try { return sessionStorage.getItem(AUTH_STORAGE_KEY) || ""; } catch (e) { return ""; }
}

function setStoredAuthToken(token) {
  try {
    if (token) sessionStorage.setItem(AUTH_STORAGE_KEY, token);
    else sessionStorage.removeItem(AUTH_STORAGE_KEY);
  } catch (e) {}
}

async function api(path, opts) {
  opts = opts || {};
  const headers = { "X-Requested-With": "router-matter" };
  const authToken = storedAuthToken();
  if (authToken) headers["X-Auth-Token"] = authToken;
  const init = {
    method: opts.method || "GET",
    credentials: "same-origin",
    headers
  };
  if (opts.body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(opts.body);
  }
  const res = await fetch(path, init);
  let data = null;
  const text = await res.text();
  if (text) {
    try { data = JSON.parse(text); } catch (e) { data = { error: text }; }
  }
  if (!res.ok) {
    const err = new Error((data && (data.error || (data.details && data.details.join("; ")))) || ("HTTP " + res.status));
    err.status = res.status;
    err.data = data;
    throw err;
  }
  return data || {};
}

/* ------------------------------------------------------------------ state */

const S = {
  session: null,
  tab: "dashboard",
  sub: {},
  dash: {
    loading: false,
    loadedAt: 0,
    dns: null, dnsError: "",
    interfaces: null, interfacesError: "",
    http: null, httpError: "",
    health: null, healthError: "",
    matter: null, matterError: ""
  },
  topics: {},
  updatedAt: 0,
  collector: {},
  config: {},
  configPath: "",
  warnings: [],
  logs: [],
  audit: [],
  triggers: [],
  matter: {},
  matterQR: null,
  devices: { devices: [], status: {} },
  deviceDraft: null,
  deviceErrors: [],
  search: "",
  selectedTopic: null,
  series: [],
  seriesTopic: "",
  sse: null,
  dirty: false,
  renderTimer: 0,
  actionQuery: "",
  actionType: "all",
  actionStatus: "all",
  actionSort: { key: "name", dir: 1 },
  journalAction: "all",
  journalResult: "all",
  auditHidden: new Set(),
  running: new Set(),
  modal: null
};

/* ------------------------------------------------------------------ boot */

async function boot() {
  bindLogin();
  bindShell();
  try {
    const session = await api("/api/session");
    S.session = session;
    if (session.authenticated) {
      enterApp();
    } else {
      showLogin(session);
    }
  } catch (e) {
    showLogin({ mode: "password" });
    toast("Сервер недоступен: " + e.message, "bad");
  }
}

function showLogin(session) {
  $("#app").classList.add("hidden");
  $("#login").classList.remove("hidden");
  const mode = (session && session.mode) || "password";
  const setup = mode === "password" && session && session.passwordSet === false;
  $("#login-user").closest(".field").hidden = mode !== "password";
  $("#login-pass").closest(".field").hidden = mode !== "password";
  $("#login-token-field").hidden = mode !== "token";
  $("#login-repeat-field").hidden = !setup;
  const greeting = $("#login-greeting");
  greeting.hidden = !setup;
  $("#login-submit").textContent = mode === "none" ? "Открыть панель" : (setup ? "Создать пароль" : "Войти");
  $("#login-pass").setAttribute("autocomplete", setup ? "new-password" : "current-password");
  const hint = $("#login-hint");
  hint.hidden = false;
  if (setup) {
    hint.textContent = "Логин по умолчанию — admin, его можно изменить. Пароль — не короче 8 символов.";
  } else if (mode === "password") {
    hint.innerHTML = "Забыли пароль? Удалите строку <code>web.auth.passwordHash</code> в <code>config.json</code> и перезапустите сервис — панель снова предложит создать пароль.";
  } else if (mode === "token") {
    hint.innerHTML = "Токен указан в <code>web.auth.token</code> файла <code>config.json</code>.";
  } else {
    hint.hidden = true;
  }
  if (mode === "password" && session && session.username) $("#login-user").value = session.username;
  setTimeout(() => {
    const focus = mode === "token" ? $("#login-token") : (mode === "password" ? $("#login-pass") : $("#login-submit"));
    if (focus) focus.focus();
  }, 60);
}

// Ask the browser's password manager to store the credentials. On plain HTTP
// the Credential Management API is unavailable, but browsers still offer to
// save after the form submission followed by a real navigation below.
function saveCredentials(username, password) {
  try {
    if (window.PasswordCredential && navigator.credentials && navigator.credentials.store) {
      const cred = new PasswordCredential({ id: username, name: username, password });
      navigator.credentials.store(cred).catch(() => {});
    }
  } catch (e) {}
}

function bindLogin() {
  $("#login-form").addEventListener("submit", async ev => {
    ev.preventDefault();
    const mode = S.session && S.session.mode ? S.session.mode : "password";
    const setup = mode === "password" && S.session && S.session.passwordSet === false;
    const err = $("#login-error");
    err.hidden = true;
    const btn = $("#login-submit");
    const username = $("#login-user").value.trim() || "admin";
    const password = $("#login-pass").value;
    if (setup) {
      if (!/^[A-Za-z0-9._-]{1,32}$/.test(username)) {
        err.textContent = "Логин: латиница, цифры, точка, дефис или подчёркивание, до 32 символов.";
        err.hidden = false;
        return;
      }
      if (password.length < 8) {
        err.textContent = "Пароль должен быть не короче 8 символов.";
        err.hidden = false;
        return;
      }
      if (password !== $("#login-repeat").value) {
        err.textContent = "Пароли не совпадают.";
        err.hidden = false;
        return;
      }
    }
    btn.disabled = true;
    try {
      if (mode === "none") {
        await api("/api/login", { method: "POST", body: {} });
      } else if (mode === "token") {
        const token = $("#login-token").value.trim();
        const res = await api("/api/login", { method: "POST", body: { token } });
        setStoredAuthToken((res && res.token) || token);
      } else if (setup) {
        await api("/api/setup", { method: "POST", body: { username, password } });
      } else {
        await api("/api/login", { method: "POST", body: { username, password } });
      }
      if (mode !== "token") setStoredAuthToken("");
      if (mode === "password") {
        saveCredentials(username, password);
        // A real navigation lets the browser detect a successful sign-in and
        // offer to save the username and password.
        setTimeout(() => location.assign("/"), 120);
      } else {
        S.session = await api("/api/session");
        enterApp();
      }
    } catch (e) {
      err.textContent = e.status === 429
        ? "Слишком много попыток, подождите немного."
        : (setup ? "Не удалось установить пароль: " : "Не удалось войти: ") + e.message;
      err.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });
}

function syncSidebarUi() {
  const app = $("#app");
  if (!app) return;
  const collapsed = app.classList.contains("side-collapsed");
  const open = app.classList.contains("side-open");
  const toggle = $("#sidebar-toggle");
  if (toggle) {
    const label = collapsed ? "Развернуть меню" : "Свернуть меню";
    toggle.title = label;
    toggle.setAttribute("aria-label", label);
    toggle.setAttribute("aria-expanded", collapsed ? "false" : "true");
    const use = $("#sidebar-toggle-icon");
    if (use) use.setAttribute("href", collapsed ? "#i-panel-left-open" : "#i-panel-left-close");
  }
  const menu = $("#menu-btn");
  if (menu) menu.setAttribute("aria-expanded", open ? "true" : "false");
  const scrim = $("#side-scrim");
  if (scrim) scrim.hidden = !open;
}

function closeDrawer() {
  const app = $("#app");
  if (!app || !app.classList.contains("side-open")) return;
  app.classList.remove("side-open");
  syncSidebarUi();
}

function toggleDrawer() {
  const app = $("#app");
  if (!app) return;
  app.classList.toggle("side-open");
  syncSidebarUi();
}

function restoreSidebarPref() {
  let collapsed = false;
  try { collapsed = localStorage.getItem("rm-sidebar-collapsed") === "1"; } catch (e) {}
  const app = $("#app");
  if (app) app.classList.toggle("side-collapsed", collapsed);
}

function bindShell() {
  if (window.RMTheme) RMTheme.apply(RMTheme.current(), false);
  restoreSidebarPref();
  syncSidebarUi();
  $("#theme-btn").addEventListener("click", () => {
    if (!window.RMTheme) return;
    RMTheme.cycle();
    const theme = RMTheme.find(RMTheme.current());
    if (theme) toast("Тема: " + theme.name);
    if (S.tab === "settings") render();
  });
  $("#tabs").addEventListener("click", ev => {
    const tab = ev.target.closest(".tab");
    if (!tab) return;
    selectTab(tab.dataset.tab);
  });
  const sideToggle = $("#sidebar-toggle");
  if (sideToggle) {
    sideToggle.addEventListener("click", () => {
      const app = $("#app");
      if (!app) return;
      const collapsed = !app.classList.contains("side-collapsed");
      app.classList.toggle("side-collapsed", collapsed);
      try { localStorage.setItem("rm-sidebar-collapsed", collapsed ? "1" : "0"); } catch (e) {}
      syncSidebarUi();
    });
  }
  const menuBtn = $("#menu-btn");
  if (menuBtn) menuBtn.addEventListener("click", toggleDrawer);
  const scrim = $("#side-scrim");
  if (scrim) scrim.addEventListener("click", closeDrawer);
  window.addEventListener("keydown", ev => {
    if (ev.key !== "Escape") return;
    if (S.modal) { closeModal(); return; }
    if ($("#app") && $("#app").classList.contains("side-open")) closeDrawer();
  });
  if (window.matchMedia) {
    const mq = window.matchMedia("(max-width: 1024px)");
    const onChange = () => {
      if (!mq.matches) closeDrawer();
      syncSidebarUi();
    };
    if (mq.addEventListener) mq.addEventListener("change", onChange);
    else if (mq.addListener) mq.addListener(onChange);
  }
  $("#logout-btn").addEventListener("click", async () => {
    try { await api("/api/logout", { method: "POST", body: {} }); } catch (e) {}
    setStoredAuthToken("");
    if (S.sse) { S.sse.close(); S.sse = null; }
    location.reload();
  });
  $("#view").addEventListener("click", onViewClick);
  $("#view").addEventListener("input", onViewInput);
  $("#view").addEventListener("change", onViewChange);
  $("#view").addEventListener("submit", onViewSubmit);
  const modal = $("#action-modal");
  if (modal) {
    modal.addEventListener("click", onViewClick);
    modal.addEventListener("submit", onModalSubmit);
  }
}

async function enterApp() {
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  const session = S.session || {};
  if (session.deviceName) $("#brand-name").textContent = session.deviceName;
  const brandSub = session.routerName && session.routerName !== session.deviceName ? session.routerName : "";
  $("#brand-router").textContent = brandSub;
  $("#brand-router").hidden = !brandSub;
  if (session.version) $("#version-line").textContent = "v" + session.version;
  selectTab(S.tab || "dashboard");
  await refresh(true);
  connectEvents();
  setInterval(() => {
    if (!S.session || !S.session.authenticated) return;
    if (S.tab === "dashboard") {
      loadDashboardServices();
      return;
    }
    if (S.tab === "state") {
      if (currentKind() === "state-system") loadDashboardServices();
      else requestRender();
      return;
    }
    if (S.tab === "devices" && currentKind() === "devices" && !S.deviceDraft) {
      api("/api/devices").then(d => {
        if (S.tab !== "devices" || currentKind() !== "devices") return;
        S.devices = { devices: d.devices || [], status: d.status || {} };
        requestRender();
      }).catch(() => {});
    }
  }, 10000);
}

function selectTab(tab, sub) {
  S.tab = PAGE_TITLES[tab] ? tab : "dashboard";
  const list = SUBTABS[S.tab] || [];
  if (list.length) {
    if (sub && list.some(x => x.id === sub)) S.sub[S.tab] = sub;
    else if (!list.some(x => x.id === currentSub(S.tab))) S.sub[S.tab] = list[0].id;
  }
  if (S.modal) {
    S.modal = null;
    renderModal();
  }
  $$(".tab").forEach(el => {
    const on = el.dataset.tab === S.tab;
    el.classList.toggle("active", on);
    if (on) el.setAttribute("aria-current", "page"); else el.removeAttribute("aria-current");
  });
  setPageTitle(S.tab);
  closeDrawer();
  requestRender(true);
  refresh(false);
  if (S.tab === "dashboard" || (S.tab === "state" && currentSub() === "system")) loadDashboardServices();
}

function selectSub(sub) {
  const list = SUBTABS[S.tab] || [];
  if (!list.some(x => x.id === sub) || currentSub() === sub) return;
  S.sub[S.tab] = sub;
  if (S.modal) {
    S.modal = null;
    renderModal();
  }
  requestRender(true);
  refresh(false);
  if (S.tab === "state" && sub === "system") loadDashboardServices();
}

/* --------------------------------------------------------------- refresh */

async function refresh(full) {
  const jobs = [];
  jobs.push(api("/api/state").then(d => {
    S.topics = d.topics || {};
    S.updatedAt = d.updatedAt || 0;
    S.collector = d.collector || {};
  }).catch(e => setConn(false, e.message)));

  jobs.push(api("/api/config").then(d => {
    S.config = d.config || {};
    S.configPath = d.configPath || "";
    S.warnings = d.warnings || [];
    if (S.config.logLevel) S.logLevel = S.config.logLevel;
    const name = (S.config.matter && S.config.matter.deviceName) || "";
    if (name) $("#brand-name").textContent = name;
    const routerName = (S.config.router && S.config.router.name) || "";
    const sub = routerName && routerName !== name ? routerName : "";
    $("#brand-router").textContent = sub;
    $("#brand-router").hidden = !sub;
  }).catch(() => {}));

  jobs.push(api("/api/devices").then(d => {
    S.devices = { devices: d.devices || [], status: d.status || {} };
  }).catch(() => {}));

  if (S.tab !== "settings") {
    jobs.push(api("/api/filters/triggers").then(d => { S.triggers = d.triggers || []; }).catch(() => {}));
    jobs.push(api("/api/matter").then(d => {
      S.matter = d;
      ensureMatterQR();
      const st = d.status || {};
      setConn(st.state === "running" || !d.enabled ? true : false,
        !d.enabled ? "Matter выключен" : (st.state === "running" ? "Matter работает" : "Matter: " + matterStateLabel(st.state, d.enabled)));
    }).catch(() => {}));
  }

  if (S.tab === "dashboard") loadDashboardServices();

  if (full) {
    jobs.push(api("/api/logs?limit=200").then(d => { S.logs = d.logs || []; }).catch(() => {}));
  }
  if (full || currentKind() === "buttons") {
    jobs.push(api("/api/audit").then(d => { S.audit = dedupeAudit(d.audit || []); }).catch(() => {}));
  }

  await Promise.all(jobs);
  setConn(true, "подключено");
  requestRender();
}

function setConn(ok, text) {
  const dot = $("#conn-dot");
  if (!dot) return;
  const label = text || (ok ? "подключено" : "нет связи");
  dot.className = "dot " + (ok ? "ok" : "bad");
  $("#conn-text").textContent = label;
  const chip = $("#conn-chip");
  if (chip) {
    chip.classList.toggle("ok", !!ok);
    chip.classList.toggle("bad", !ok);
    chip.title = "Статус подключения: " + label;
  }
}

function connectEvents() {
  if (S.sse) S.sse.close();
  const authToken = storedAuthToken();
  const es = new EventSource("/api/events" + (authToken ? "?token=" + encodeURIComponent(authToken) : ""));
  S.sse = es;
  es.addEventListener("hello", () => setConn(true, "подключено"));
  es.addEventListener("state", ev => {
    try {
      const change = JSON.parse(ev.data);
      const cur = S.topics[change.topic] || {};
      S.topics[change.topic] = { value: change.value, ts: change.ts, prev: cur.value, source: change.source };
      S.updatedAt = change.ts || Date.now();
    } catch (e) {}
    requestRender();
  });
  es.addEventListener("log", ev => {
    try {
      S.logs.unshift(JSON.parse(ev.data));
      if (S.logs.length > 300) S.logs.length = 300;
    } catch (e) {}
  });
  es.addEventListener("audit", ev => {
    try {
      const entry = JSON.parse(ev.data);
      if (entry && entry.id) {
        const key = auditKey(entry);
        if (!S.audit.some(x => auditKey(x) === key)) {
          S.audit.unshift(entry);
          if (S.audit.length > 300) S.audit.length = 300;
        }
      }
    } catch (e) {}
    if (currentKind() === "buttons") requestRender();
  });
  es.addEventListener("trigger", ev => {
    try {
      S.triggers.unshift(JSON.parse(ev.data));
      if (S.triggers.length > 50) S.triggers.length = 50;
    } catch (e) {}
    toast("Сработал фильтр", "ok");
    if (currentKind() === "filters") requestRender();
  });
  es.addEventListener("matter", ev => {
    try {
      const status = JSON.parse(ev.data);
      S.matter = Object.assign({}, S.matter, { status });
      if (S.dash && S.dash.matter) {
        S.dash.matter = Object.assign({}, S.dash.matter, { status });
      } else if (S.dash) {
        S.dash.matter = { enabled: !!(S.matter && S.matter.enabled), status };
      }
      ensureMatterQR();
    } catch (e) {}
    if (S.tab === "dashboard" || (S.tab === "integrations" && currentSub() === "matter-bridge")) requestRender();
  });
  es.onerror = () => setConn(false, "переподключение…");
}

/* ---------------------------------------------------------------- render */

function requestRender(force) {
  if (S.renderTimer) {
    if (!force) return;
    clearTimeout(S.renderTimer);
    S.renderTimer = 0;
  }
  S.renderTimer = setTimeout(() => {
    S.renderTimer = 0;
    const active = document.activeElement;
    const typing = active && (active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.tagName === "SELECT");
    if (typing && !force) return;
    // Background state events must not wipe a device form or an action editor
    // that is open for editing; the drafts may contain unsaved values.
    if (!force && document.querySelector('form[data-form="device"]')) return;
    if (!force && document.querySelector('#view form[data-pf-form]')) return;
    if (!force && S.modal && S.modal.mode === "edit") return;
    render();
  }, 120);
}

function captureFocusState() {
  const el = document.activeElement;
  if (!el || !el.id) return null;
  const view = $("#view");
  if (!view || !view.contains(el)) return null;
  const state = { id: el.id, start: null, end: null };
  try {
    if (typeof el.selectionStart === "number") {
      state.start = el.selectionStart;
      state.end = el.selectionEnd;
    }
  } catch (e) {}
  return state;
}

function restoreFocusState(state) {
  if (!state) return;
  const el = document.getElementById(state.id);
  if (!el) return;
  try {
    el.focus({ preventScroll: true });
    if (state.start != null && typeof el.setSelectionRange === "function") {
      el.setSelectionRange(state.start, state.end);
    }
  } catch (e) {}
}

function renderTabContent() {
  if (S.tab === "dashboard") return renderDashboard();
  if (S.tab === "settings") return renderSettings();
  const def = currentSubDef();
  if (!def) return renderDashboard();
  let inner;
  switch (def.kind) {
    case "platform": inner = syncPlatformEmbed(def.section); break;
    case "devices": inner = renderDevices(); break;
    case "buttons": inner = renderButtons(); break;
    case "filters": inner = renderFilters(); break;
    case "topics": inner = renderTopics(); break;
    case "matter-bridge": inner = renderMatter(); break;
    case "state-system": inner = renderStateSystem(); break;
    default: inner = renderDashboard();
  }
  return `${subTabsHtml()}
  <div class="subtab-body">${inner}</div>`;
}

function render(opts) {
  const keep = opts && opts.keepFocus ? captureFocusState() : null;
  const view = $("#view");
  const scrollTop = view.scrollTop;
  const def = currentSubDef();
  if ((!def || def.kind !== "platform") && window.RMPlatform && typeof RMPlatform.deactivate === "function") {
    RMPlatform.deactivate();
  }
  view.innerHTML = `<div class="page">${renderTabContent()}</div>`;
  if (S.selectedTopic) drawSeries();
  view.scrollTop = scrollTop;
  if (!S.modal || S.modal.mode !== "edit") renderModal();
  if (keep) restoreFocusState(keep);
}



/* ------------------------------------------------------------- dashboard */

function topicValue(topic) {
  const entry = S.topics[topic];
  return entry ? entry.value : undefined;
}

function settleReq(promise) {
  return promise.then(value => ({ ok: true, value }), error => ({ ok: false, error }));
}

function errMessage(e) {
  if (!e) return "неизвестная ошибка";
  if (e.status === 401) return "требуется вход";
  if (e.status === 403) return "недостаточно прав";
  if (e.status === 503) return "сервис недоступен";
  return String(e.message || e);
}

function pNum(value) {
  if (value === null || value === undefined || value === "") return null;
  const n = Number(value);
  return isFinite(n) ? n : null;
}

function bitrate(n) {
  n = Number(n);
  if (!isFinite(n) || n <= 0) return "0 Кбит/с";
  const bits = n * 8;
  if (bits >= 1e6) return (bits / 1e6).toFixed(bits >= 1e7 ? 0 : 1) + " Мбит/с";
  if (bits >= 1e3) return (bits / 1e3).toFixed(bits >= 1e5 ? 0 : 1) + " Кбит/с";
  return Math.round(bits) + " бит/с";
}

function pluralRu(n, one, few, many) {
  n = Math.abs(Math.floor(Number(n) || 0));
  const m10 = n % 10, m100 = n % 100;
  if (m10 === 1 && m100 !== 11) return one;
  if (m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14)) return few;
  return many;
}

function uptimeSpan(sec) {
  sec = Math.floor(Number(sec) || 0);
  if (sec <= 0) return "";
  const days = Math.floor(sec / 86400);
  const hours = Math.floor((sec % 86400) / 3600);
  const mins = Math.floor((sec % 3600) / 60);
  if (days > 0) return days + " " + pluralRu(days, "день", "дня", "дней") + (hours ? " " + hours + " ч" : "");
  if (hours > 0) return hours + " " + pluralRu(hours, "час", "часа", "часов") + (mins ? " " + mins + " мин" : "");
  if (mins > 0) return mins + " " + pluralRu(mins, "минута", "минуты", "минут");
  return "меньше минуты";
}

async function loadDashboardServices() {
  const d = S.dash;
  if (!d || d.loading) return;
  d.loading = true;
  const [dns, ifaces, http, health, matter] = await Promise.all([
    settleReq(api("/api/platform/network/dns")),
    settleReq(api("/api/platform/network/interfaces")),
    settleReq(api("/api/platform/http/stats")),
    settleReq(api("/api/platform/diagnostics/health")),
    settleReq(api("/api/matter")),
  ]);
  d.dns = dns.ok ? dns.value : null;
  d.dnsError = dns.ok ? "" : errMessage(dns.error);
  d.interfaces = ifaces.ok ? ifaces.value : null;
  d.interfacesError = ifaces.ok ? "" : errMessage(ifaces.error);
  d.http = http.ok ? http.value : null;
  d.httpError = http.ok ? "" : errMessage(http.error);
  d.health = health.ok ? health.value : null;
  d.healthError = health.ok ? "" : errMessage(health.error);
  d.matter = matter.ok ? matter.value : null;
  d.matterError = matter.ok ? "" : errMessage(matter.error);
  if (matter.ok && matter.value) {
    S.matter = Object.assign({}, S.matter || {}, matter.value);
    ensureMatterQR();
  }
  d.loadedAt = Date.now();
  d.loading = false;
  if (S.tab === "dashboard" || (S.tab === "state" && currentSub() === "system")) requestRender();
}

function dashServices() {
  const d = S.dash || {};
  const list = [];
  const idleText = d.loading && !d.loadedAt ? "проверка…" : "нет данных";

  // DNS
  if (d.dnsError) list.push({ key: "dns", label: "DNS", state: "bad", text: "ошибка", detail: d.dnsError });
  else if (d.dns) {
    const servers = Array.isArray(d.dns.servers) ? d.dns.servers.filter(Boolean) : [];
    if (d.dns.error) list.push({ key: "dns", label: "DNS", state: "bad", text: "ошибка", detail: String(d.dns.error) });
    else if (servers.length) list.push({ key: "dns", label: "DNS", state: "ok", text: "работает", detail: "серверы: " + servers.join(", ") });
    else list.push({ key: "dns", label: "DNS", state: "warn", text: "нет серверов", detail: "DNS-серверы не заданы" });
  } else list.push({ key: "dns", label: "DNS", state: "dim", text: idleText, detail: "" });

  // VPN
  if (d.interfacesError) list.push({ key: "vpn", label: "VPN", state: "bad", text: "ошибка", detail: d.interfacesError });
  else if (d.interfaces) {
    const ifaces = Array.isArray(d.interfaces.interfaces) ? d.interfaces.interfaces : [];
    const vpn = ifaces.filter(i => i && /^(wg|tun|tap|ppp|ovpn|tailscale)/i.test(String(i.name || "")));
    if (!vpn.length) list.push({ key: "vpn", label: "VPN", state: "dim", text: "не настроен", detail: "" });
    else {
      const up = vpn.filter(i => !!i.up);
      if (up.length) list.push({ key: "vpn", label: "VPN", state: "ok", text: "подключён", detail: up.map(i => i.name).join(", ") });
      else list.push({ key: "vpn", label: "VPN", state: "warn", text: "не поднят", detail: vpn.map(i => i.name).join(", ") });
    }
  } else list.push({ key: "vpn", label: "VPN", state: "dim", text: idleText, detail: "" });

  // HTTP Engine
  if (d.httpError) list.push({ key: "http", label: "HTTP Engine", state: "bad", text: "ошибка", detail: d.httpError });
  else if (d.http) {
    const reqs = pNum(d.http.requests);
    const fails = pNum(d.http.failures);
    list.push({
      key: "http", label: "HTTP Engine", state: "ok", text: "работает",
      detail: "запросов: " + (reqs == null ? 0 : reqs) + (fails ? " · ошибок: " + fails : ""),
    });
  } else list.push({ key: "http", label: "HTTP Engine", state: "dim", text: idleText, detail: "" });

  // Matter
  if (d.matterError) list.push({ key: "matter", label: "Matter", state: "bad", text: "ошибка", detail: d.matterError });
  else if (d.matter) {
    const st = d.matter.status || {};
    const state = st.state || (st.running ? "running" : "");
    if (d.matter.enabled === false) list.push({ key: "matter", label: "Matter", state: "dim", text: "выключен", detail: "" });
    else if (state === "running") list.push({ key: "matter", label: "Matter", state: "ok", text: "работает", detail: st.lastError || "" });
    else if (state === "starting") list.push({ key: "matter", label: "Matter", state: "warn", text: "запускается", detail: "" });
    else if (state === "error") list.push({ key: "matter", label: "Matter", state: "bad", text: "ошибка", detail: st.lastError || "" });
    else if (state === "stopped") list.push({ key: "matter", label: "Matter", state: "warn", text: "остановлен", detail: st.lastError || "" });
    else list.push({ key: "matter", label: "Matter", state: "warn", text: matterStateLabel(state, d.matter.enabled), detail: st.lastError || "" });
  } else list.push({ key: "matter", label: "Matter", state: "dim", text: idleText, detail: "" });

  return list;
}

function dashProblems() {
  const list = [];
  const add = (text, kind) => {
    const t = String(text == null ? "" : text).trim();
    if (!t || list.some(x => x.text === t)) return;
    list.push({ text: t, kind: kind || "warn" });
  };
  const d = S.dash || {};
  const col = S.collector || {};
  if (col.lastError) add("Сбор данных: " + col.lastError, "warn");
  if (col.ok === false) add("Сборщик данных сообщает об ошибке", "warn");
  (Array.isArray(S.warnings) ? S.warnings : []).forEach(w => add(w, "warn"));

  const h = d.health;
  if (h) {
    const checks = Array.isArray(h.checks) ? h.checks : [];
    const failed = checks.filter(c => c && c.ok === false);
    const warns = Array.isArray(h.warnings) ? h.warnings : [];
    warns.forEach(w => add(w, "warn"));
    failed.forEach(c => add((c.name ? c.name + ": " : "") + (c.detail || "проверка не пройдена"), "bad"));
    if (h.ok === false && !failed.length && !warns.length) add("Состояние системы: " + (h.status || "требует внимания"), "bad");
  } else if (d.healthError) {
    add("Диагностика: " + d.healthError, "warn");
  }

  if (d.dnsError) add("DNS: " + d.dnsError, "warn");
  if (d.dns && d.dns.error) add("DNS: " + d.dns.error, "warn");
  if (d.httpError) add("HTTP Engine: " + d.httpError, "warn");

  const m = d.matter;
  if (!d.matterError && m && m.enabled !== false) {
    const st = m.status || {};
    const state = st.state || (st.running ? "running" : "");
    if (state === "error" || st.lastError) add("Matter: " + (st.lastError || "ошибка sidecar"), "bad");
    else if (state === "stopped") add("Matter: остановлен", "warn");
    else if (state === "starting") add("Matter: запускается", "warn");
  }

  if (topicValue("router.wan.up") === false) add("WAN: нет соединения", "bad");

  const temp = pNum(topicValue("router.system.temperature_c"));
  if (temp != null && temp >= 75) add("Перегрев CPU: " + num(temp, 1) + " °C (порог 75 °C)", "bad");

  return list;
}

function renderServices() {
  const dots = { ok: "ok", warn: "warn", bad: "bad", dim: "" };
  const items = dashServices().map(s => `<div class="dash-service" data-service="${esc(s.key)}">
      <div class="dash-service-head">
        <span class="dot ${dots[s.state] || ""}"></span>
        <span class="dash-service-name">${esc(s.label)}</span>
        <span class="dash-service-state ${esc(s.state)}">${esc(s.text)}</span>
      </div>
      ${s.detail ? `<div class="dash-service-detail">${esc(s.detail)}</div>` : ""}
    </div>`).join("");
  return `<section class="card dash-panel">
    <div class="dash-card-head"><h3>${icon("activity")}<span>Состояние служб</span></h3></div>
    <div class="dash-services">${items}</div>
  </section>`;
}

function renderProblems() {
  const problems = dashProblems();
  if (!problems.length) {
    return `<section class="dash-problems">
      <div class="dash-problems-head"><h3>${icon("shield-check")}<span>Проблемы системы</span></h3></div>
      <div class="dash-ok-line"><span class="dot ok"></span><span>Нет новых проблем</span></div>
    </section>`;
  }
  const bad = problems.some(p => p.kind === "bad");
  return `<section class="dash-problems has-problems">
    <div class="dash-problems-head"><h3>${icon("triangle-alert")}<span>Проблемы системы</span></h3><span class="badge ${bad ? "bad" : "warn"}">${problems.length}</span></div>
    <ul class="dash-problem-list">${problems.map(p => `<li class="dash-problem ${esc(p.kind)}"><span class="dot ${p.kind === "bad" ? "bad" : "warn"}"></span><span>${esc(p.text)}</span></li>`).join("")}</ul>
  </section>`;
}

function renderDashboard() {
  const wanUp = topicValue("router.wan.up");
  const wanIP = topicValue("router.wan.ip");
  const uptime = pNum(topicValue("router.system.uptime"));
  const load = pNum(topicValue("router.system.cpuload"));
  const memPct = pNum(topicValue("router.system.mem_used_pct"));
  const clients = pNum(topicValue("router.clients.count"));
  const rx = pNum(topicValue("router.wan.rx_bps"));
  const tx = pNum(topicValue("router.wan.tx_bps"));
  const temp = pNum(topicValue("router.system.temperature_c"));
  const overheat = temp != null && temp >= 75;
  const memTotal = pNum(topicValue("router.system.mem_total_kb"));
  const memFree = pNum(topicValue("router.system.mem_free_kb"));
  const platform = S.collector.platform || "";
  const model = topicValue("router.system.model") || (S.config.router && S.config.router.name) || (S.session && S.session.routerName) || platform || "Роутер";
  const host = topicValue("router.system.hostname") || "";
  const problems = dashProblems();
  const hasBad = problems.some(p => p.kind === "bad");
  const stateTitle = problems.length ? "Требует внимания" : "Система работает";
  const heroCls = problems.length ? (hasBad ? "is-bad" : "is-warn") : "is-ok";
  const heroDot = problems.length ? (hasBad ? "bad" : "warn") : "ok";

  const wanLabel = wanUp === true ? "Подключён" : wanUp === false ? "Нет связи" : "Нет данных";
  const wanCls = wanUp === true ? "ok" : wanUp === false ? "bad" : "dim";
  const updated = S.dash.loadedAt ? " · проверено " + ago(S.dash.loadedAt) : "";

  const hero = `<section class="dash-hero ${heroCls}">
    <div class="dash-hero-main">
      <p class="dash-eyebrow">Обзор роутера</p>
      <h2>${esc(stateTitle)}</h2>
      <p class="dash-hero-sub">${esc(model)}${host ? " · " + esc(host) : ""}${platform ? " · " + esc(platform) : ""}${esc(updated)}</p>
      ${overheat ? `<div class="dash-overheat" role="status">${icon("thermometer")}<span>Перегрев CPU: ${esc(num(temp, 1))} °C — проверьте охлаждение</span></div>` : ""}
    </div>
    <div class="dash-hero-side">
      <span class="dash-state"><span class="dot ${heroDot}"></span><span>${problems.length ? problems.length + " " + pluralRu(problems.length, "проблема", "проблемы", "проблем") : "Проблем нет"}</span></span>
      <span class="dash-state"><span class="dot ${wanUp === true ? "ok" : wanUp === false ? "bad" : ""}"></span><span>${wanUp === true ? "Интернет подключён" : wanUp === false ? "Интернета нет" : "Статус интернета неизвестен"}</span></span>
    </div>
  </section>`;

  const uptimeOk = uptime != null && uptime > 0;
  const cards = `<div class="dash-cards">
    <div class="card dash-card">
      <div class="dash-card-head"><span class="dash-card-icon">${icon("globe")}</span><span>Интернет</span></div>
      <div class="dash-card-value ${wanCls}">${esc(wanLabel)}</div>
      <div class="dash-card-sub">${wanIP ? "WAN IP: " + esc(wanIP) : "WAN IP не определён"}</div>
    </div>
    <div class="card dash-card">
      <div class="dash-card-head"><span class="dash-card-icon">${icon("users")}</span><span>Клиенты</span></div>
      <div class="dash-card-value ${clients != null ? "ok" : "dim"}">${clients != null ? esc(num(clients, 0)) : "—"}</div>
      <div class="dash-card-sub">${clients != null ? "устройств в сети" : "нет данных"}</div>
    </div>
    <div class="card dash-card">
      <div class="dash-card-head"><span class="dash-card-icon">${icon("router")}</span><span>Система</span></div>
      <div class="dash-card-value ${uptimeOk ? "ok" : "dim"}">${uptimeOk ? "Работает" : "—"}</div>
      <div class="dash-card-sub">${uptimeOk ? esc(uptimeSpan(uptime)) : "нет данных"}${host ? " · " + esc(host) : ""}</div>
    </div>
  </div>`;

  const meterCls = pct => pct >= 85 ? " is-high" : pct >= 60 ? " is-mid" : "";
  const cpuPct = load == null ? null : Math.max(0, Math.min(100, load));
  const memPctClamped = memPct == null ? null : Math.max(0, Math.min(100, memPct));
  const resources = `<section class="card dash-panel">
    <div class="dash-card-head"><h3>${icon("cpu")}<span>Ресурсы</span></h3></div>
    <div class="dash-meter-row">
      <div class="dash-meter-head"><span class="dash-meter-label">CPU</span><strong>${cpuPct == null ? "—" : esc(num(cpuPct, 0)) + "%"}</strong></div>
      <progress class="dash-meter${cpuPct == null ? "" : meterCls(cpuPct)}" max="100" value="${cpuPct == null ? 0 : esc(num(cpuPct, 0))}"></progress>
    </div>
    <div class="dash-meter-row">
      <div class="dash-meter-head"><span class="dash-meter-label">RAM</span><strong>${memPctClamped == null ? "—" : esc(num(memPctClamped, 0)) + "%"}</strong></div>
      <progress class="dash-meter${memPctClamped == null ? "" : meterCls(memPctClamped)}" max="100" value="${memPctClamped == null ? 0 : esc(num(memPctClamped, 0))}"></progress>
    </div>
    ${memTotal != null ? `<p class="dash-meter-note">Память: ${esc(bytes(memTotal * 1024))} всего${memFree != null ? ", " + esc(bytes(memFree * 1024)) + " свободно" : ""}</p>` : ""}
  </section>`;

  const wan = `<section class="card dash-panel">
    <div class="dash-card-head"><h3>${icon("globe")}<span>Интернет-соединение</span></h3></div>
    <div class="dash-wan-grid">
      <div class="dash-wan-item"><span class="dash-wan-label">WAN IP</span><strong class="dash-wan-value">${wanIP ? esc(wanIP) : "—"}</strong></div>
      <div class="dash-wan-item"><span class="dash-wan-label">${icon("arrow-down")}<span>Входящий</span></span><strong class="dash-wan-value">${rx == null ? "—" : esc(bitrate(rx))}</strong></div>
      <div class="dash-wan-item"><span class="dash-wan-label">${icon("arrow-up")}<span>Исходящий</span></span><strong class="dash-wan-value">${tx == null ? "—" : esc(bitrate(tx))}</strong></div>
    </div>
  </section>`;

  return `${hero}
  ${renderDashboardPairing()}
  ${cards}
  <div class="dash-panels">
    ${resources}
    ${wan}
    ${renderServices()}
    ${renderProblems()}
  </div>`;
}

function renderStateSystem() {
  const wanUp = topicValue("router.wan.up");
  const wanIP = topicValue("router.wan.ip");
  const wanIface = topicValue("router.wan.iface");
  const uptime = pNum(topicValue("router.system.uptime"));
  const host = topicValue("router.system.hostname") || "";
  const model = topicValue("router.system.model") || (S.session && S.session.routerName) || S.collector.platform || "—";
  const clients = pNum(topicValue("router.clients.count"));
  const conn = pNum(topicValue("router.conn.count"));
  const rx = pNum(topicValue("router.wan.rx_bps"));
  const tx = pNum(topicValue("router.wan.tx_bps"));
  const problems = dashProblems();
  const ok = !problems.length;
  const dotCls = ok ? "ok" : (problems.some(p => p.kind === "bad") ? "bad" : "warn");
  const statusBadgeHtml = ok ? `<span class="badge ok">Система работает</span>` : `<span class="badge ${dotCls === "bad" ? "bad" : "warn"}">Требует внимания</span>`;

  const connKeys = Object.keys(S.topics).filter(k =>
    k.indexOf("router.conn.") === 0 || k.indexOf("router.wan.") === 0 || k.indexOf("router.clients.") === 0
  ).sort((a, b) => a.localeCompare(b));
  const rows = connKeys.map(k => {
    const e = S.topics[k] || {};
    return `<tr><td data-label="Тема"><span class="topic-name">${esc(k)}</span></td><td data-label="Значение" class="topic-value">${esc(fmtValue(e.value))}</td><td data-label="Обновлено" class="muted small">${esc(ago(e.ts))}</td></tr>`;
  }).join("");
  const table = rows
    ? `<div class="table-wrap"><table><thead><tr><th>Тема</th><th>Значение</th><th>Обновлено</th></tr></thead><tbody>${rows}</tbody></table></div>`
    : `<div class="empty">${icon("network")}<span>Данных о соединениях пока нет</span></div>`;

  const problemList = problems.length
    ? `<ul class="dash-problem-list">${problems.map(p => `<li class="dash-problem ${esc(p.kind)}"><span class="dot ${p.kind === "bad" ? "bad" : "warn"}"></span><span>${esc(p.text)}</span></li>`).join("")}</ul>`
    : `<div class="dash-ok-line"><span class="dot ok"></span><span>Нет новых проблем</span></div>`;

  return `<header class="page-head">
    <div class="page-head-main">
      <h2>Система</h2>
      <p class="page-sub">Соединения, WAN, аптайм и состояние сборщика данных.</p>
    </div>
    <div class="page-actions">
      <button class="btn small" type="button" data-act="collect">${icon("refresh-cw")}<span>Опросить сейчас</span></button>
    </div>
  </header>

  <div class="grid cols-2">
    <div class="card">
      <div class="card-head"><h3>${icon("router")}<span>${esc(model)}</span></h3>${statusBadgeHtml}</div>
      <div class="stat-row">
        <div class="metric"><div class="value">${wanIP ? esc(wanIP) : "—"}</div><div class="label">WAN IP${wanIface ? " · " + esc(wanIface) : ""}</div></div>
        <div class="metric"><div class="value">${wanUp === true ? "Подключён" : wanUp === false ? "Нет связи" : "—"}</div><div class="label">Интернет</div></div>
        <div class="metric"><div class="value">${uptime != null && uptime > 0 ? esc(uptimeSpan(uptime)) : "—"}</div><div class="label">Аптайм</div></div>
      </div>
      <dl class="kv">
        <dt>Хост</dt><dd>${host ? esc(host) : "—"}</dd>
        <dt>Клиентов</dt><dd>${clients != null ? esc(num(clients, 0)) : "—"}</dd>
        <dt>Соединений</dt><dd>${conn != null ? esc(num(conn, 0)) : "—"}</dd>
        <dt>Трафик WAN</dt><dd>${rx == null && tx == null ? "—" : "↓ " + esc(rx == null ? "—" : bitrate(rx)) + " · ↑ " + esc(tx == null ? "—" : bitrate(tx))}</dd>
        <dt>Сборщик</dt><dd>${esc(S.collector.name || S.collector.platform || "—")}${S.collector.lastMs != null ? " · " + esc(num(S.collector.lastMs, 0)) + " мс" : ""}${S.collector.lastRun ? " · " + esc(ago(S.collector.lastRun)) : ""}${S.collector.lastError ? " · ошибка: " + esc(S.collector.lastError) : ""}</dd>
      </dl>
    </div>
    <div class="card">
      <div class="card-head"><h3>${icon("shield-check")}<span>Проблемы системы</span></h3>${ok ? `<span class="badge ok">норма</span>` : `<span class="badge ${dotCls === "bad" ? "bad" : "warn"}">${problems.length}</span>`}</div>
      ${problemList}
    </div>
  </div>

  <div class="card flush">
    <div class="card-head"><h3>${icon("network")}<span>Соединения и WAN</span></h3><span class="muted small">тем: ${connKeys.length}</span></div>
    ${table}
  </div>`;
}

function renderTopics() {
  const q = S.search.trim().toLowerCase();
  const topics = Object.keys(S.topics).sort();
  const filtered = q ? topics.filter(t => t.toLowerCase().indexOf(q) >= 0) : topics;

  const rows = filtered.map(topic => {
    const entry = S.topics[topic] || {};
    const active = S.selectedTopic === topic;
    return `<tr data-act="topic" data-topic="${esc(topic)}" class="${active ? "sel" : ""}">
      <td data-label="Тема"><span class="topic-name">${esc(topic)}</span></td>
      <td data-label="Значение" class="topic-value">${esc(fmtValue(entry.value))}</td>
      <td data-label="Обновлено" class="muted small">${esc(ago(entry.ts))}</td>
      <td data-label="Источник" class="muted small">${esc(entry.source || "")}</td>
    </tr>`;
  }).join("") || `<tr><td colspan="4"><div class="empty">Ничего не найдено</div></td></tr>`;

  let detail = "";
  if (S.selectedTopic) {
    const entry = S.topics[S.selectedTopic] || {};
    detail = `<div class="card">
      <div class="card-head"><h3>${icon("activity")}<span class="break">${esc(S.selectedTopic)}</span></h3>
        <button class="btn ghost small" data-act="clear-topic">${icon("x")}<span>Закрыть</span></button></div>
      <div class="metric topic-metric"><div class="value">${esc(fmtValue(entry.value))}</div>
        <div class="label">обновлено ${esc(ago(entry.ts))}${entry.source ? " · источник " + esc(entry.source) : ""}</div></div>
      <div id="series-box" class="chart chart-box">
        <div class="chart-title">${icon("activity")}<span>История</span><span class="chart-meta">${S.series.length} точек</span></div>
        <canvas id="series-canvas" class="spark" width="900" height="140"></canvas>
      </div>
      <details class="disclosure"><summary>${icon("chevron-down")}<span>JSON</span></summary>
        <div class="disclosure-body"><pre class="json">${esc(pretty(entry.value))}</pre></div></details>
    </div>`;
  }

  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Темы состояния</h2>
      <p class="page-sub">Все темы, собранные с роутера. Нажмите на строку, чтобы увидеть историю.</p>
    </div>
    <div class="page-actions">
      <button class="btn small" type="button" data-act="collect">${icon("refresh-cw")}<span>Опросить сейчас</span></button>
    </div>
  </header>
  <div class="toolbar">
    <label class="search-wrap">${icon("search")}<input class="search" type="text" id="topic-search" placeholder="Поиск по теме…" aria-label="Поиск по теме" value="${esc(S.search)}"></label>
    <span class="badge">${filtered.length} из ${topics.length}</span>
  </div>
  <div class="split">
    <div class="card flush scroll">
      <div class="table-wrap"><table><thead><tr><th>Тема</th><th>Значение</th><th>Обновлено</th><th>Источник</th></tr></thead>
      <tbody>${rows}</tbody></table></div>
    </div>
    <div>${detail || `<div class="card"><div class="empty">${icon("activity")}<span>Выберите тему из списка</span></div></div>`}</div>
  </div>`;
}

function cssVar(name, fallback) {
  const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return value || fallback;
}

function drawSeries() {
  const canvas = $("#series-canvas");
  if (!canvas) return;
  const topic = S.selectedTopic;
  const samples = S.series && S.seriesTopic === topic ? S.series : [];
  const rect = canvas.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  const w = Math.max(1, Math.round(rect.width));
  const h = Math.max(1, Math.round(rect.height));
  if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
  }
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  const accent = cssVar("--accent", "#5b8cff");
  const muted = cssVar("--muted", "#94a3b8");
  const border = cssVar("--border", "rgba(148,163,184,.2)");
  ctx.clearRect(0, 0, w, h);

  if (!samples || samples.length < 2) {
    ctx.fillStyle = muted;
    ctx.font = "16px sans-serif";
    ctx.fillText("Недостаточно данных для графика", 16, h / 2);
    return;
  }
  const values = samples.map(s => Number(s.value)).filter(v => isFinite(v));
  if (values.length < 2) return;
  let min = Math.min.apply(null, values);
  let max = Math.max.apply(null, values);
  if (max === min) { max = min + 1; }

  const padTop = 20;
  const padBottom = 20;
  const usable = h - padTop - padBottom;
  ctx.strokeStyle = border;
  ctx.lineWidth = 1;
  for (let i = 0; i <= 2; i++) {
    const y = padTop + (usable / 2) * i;
    ctx.beginPath();
    ctx.moveTo(0, y);
    ctx.lineTo(w, y);
    ctx.stroke();
  }

  const bw = w / values.length;
  values.forEach((v, i) => {
    const bh = Math.max(1, ((v - min) / (max - min)) * usable);
    const x = i * bw;
    const y = h - padBottom - bh;
    const width = Math.max(1, bw - 2);
    ctx.fillStyle = accent;
    ctx.globalAlpha = 0.75;
    if (typeof ctx.roundRect === "function" && bh > 4) {
      ctx.beginPath();
      ctx.roundRect(x, y, width, bh, [3, 3, 0, 0]);
      ctx.fill();
    } else {
      ctx.fillRect(x, y, width, bh);
    }
  });
  ctx.globalAlpha = 1;
  ctx.fillStyle = muted;
  ctx.font = "12px ui-monospace, monospace";
  ctx.fillText(num(max, 2), 6, 14);
  ctx.fillText(num(min, 2), 6, h - 6);
}

async function selectTopic(topic) {
  S.selectedTopic = topic;
  S.series = [];
  S.seriesTopic = topic;
  requestRender(true);
  try {
    const d = await api("/api/state/series?topic=" + encodeURIComponent(topic));
    if (S.selectedTopic !== topic) return;
    S.series = d.samples || [];
    requestRender(true);
  } catch (e) {
    toast("Не удалось загрузить историю: " + e.message, "bad");
  }
}

/* -------------------------------------------------------------- devices */

const DEVICE_SENSOR_TYPES = ["temperature", "humidity", "pressure", "illuminance", "contact", "switch", "outlet", "number"];

function deviceTopic(device, sensor) {
  return sensor.topic || ("router.ext." + device.id + "." + sensor.id);
}

function emptySensor() {
  return {
    id: "", name: "", type: "number", unit: "", format: "json",
    path: "", line: 0, delimiter: "", index: 0, regex: "",
    scale: 0, offset: 0, min: null, max: null, fractionDigits: 0,
    topic: "", matter: true
  };
}

function emptyReadSensor() {
  return { format: "json", path: "", line: 0, delimiter: "", index: 0, regex: "" };
}

function emptyControlCommand(method) {
  return { method: method || "GET", url: "", body: "", headers: {} };
}

function emptyControl() {
  return {
    id: "", name: "", type: "switch", topic: "", matter: true,
    readEnabled: true, read: emptyReadSensor(),
    on: emptyControlCommand("GET"), off: emptyControlCommand("GET")
  };
}

function newDeviceDraft() {
  return {
    id: "", name: "", enabled: true, url: "", method: "GET",
    headers: {}, body: "", intervalSec: 60, timeoutSec: 5,
    sensors: [emptySensor()], controls: [], isNew: true
  };
}

function endpointTopics() {
  const eps = (S.config && S.config.endpoints) || [];
  return eps.map(ep => ep.topic);
}

function editDeviceDraft(id) {
  const d = ((S.devices && S.devices.devices) || []).find(x => x.id === id);
  if (!d) return;
  const draft = JSON.parse(JSON.stringify(d));
  const topics = endpointTopics();
  draft.isNew = false;
  draft.body = draft.body || "";
  draft.headers = draft.headers || {};
  draft.intervalSec = draft.intervalSec || 60;
  draft.timeoutSec = draft.timeoutSec || 5;
  draft.sensors = (draft.sensors || [emptySensor()]).map(s => {
    const sn = Object.assign(emptySensor(), s);
    sn.matter = topics.indexOf(deviceTopic(draft, sn)) >= 0;
    return sn;
  });
  const commandFrom = cmd => {
    const out = emptyControlCommand((cmd && cmd.method) || "GET");
    if (cmd) {
      out.url = cmd.url || "";
      out.body = cmd.body || "";
      out.headers = cmd.headers || {};
    }
    return out;
  };
  draft.controls = (draft.controls || []).map(c => {
    const ctrl = emptyControl();
    ctrl.id = c.id || "";
    ctrl.name = c.name || "";
    ctrl.type = c.type || "switch";
    ctrl.topic = c.topic || "";
    ctrl.matter = topics.indexOf(deviceTopic(draft, ctrl)) >= 0;
    ctrl.on = commandFrom(c.on);
    ctrl.off = commandFrom(c.off);
    ctrl.readEnabled = !!c.read;
    if (c.read) ctrl.read = Object.assign(emptyReadSensor(), c.read);
    return ctrl;
  });
  S.deviceDraft = draft;
  S.deviceErrors = [];
  render();
  $("#view").scrollTop = 0;
}

function headersToText(headers) {
  return Object.keys(headers || {}).map(k => k + ": " + headers[k]).join("\n");
}

function parseHeaders(text) {
  const out = {};
  String(text || "").split("\n").forEach(line => {
    const i = line.indexOf(":");
    if (i > 0) out[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  });
  return out;
}

function fieldValue(form, name) {
  const el = form.querySelector(`[name="${name}"]`);
  return el ? el.value : "";
}

// Copy the current form values back into S.deviceDraft before re-rendering,
// so adding/removing a sensor does not lose what the user has typed.
function readDeviceForm() {
  const form = $('form[data-form="device"]');
  if (!form || !S.deviceDraft) return S.deviceDraft;
  const d = S.deviceDraft;
  const numOr = (name, fallback) => {
    const v = fieldValue(form, name);
    return v === "" ? fallback : Number(v);
  };
  d.id = fieldValue(form, "id").trim();
  d.name = fieldValue(form, "name").trim();
  d.url = fieldValue(form, "url").trim();
  d.method = fieldValue(form, "method") || "GET";
  d.enabled = fieldValue(form, "enabled") !== "0";
  d.intervalSec = numOr("intervalSec", 0);
  d.timeoutSec = numOr("timeoutSec", 0);
  d.body = fieldValue(form, "body");
  d.headers = parseHeaders(fieldValue(form, "headers"));
  d.sensors = $$(".sensor-row", form).map(row => {
    const get = suffix => {
      const el = row.querySelector(`[name$=".${suffix}"]`);
      return el ? el.value : "";
    };
    const nullish = v => v === "" ? null : Number(v);
    const sn = emptySensor();
    sn.id = get("id").trim();
    sn.name = get("name").trim();
    sn.type = get("type") || "number";
    sn.unit = get("unit").trim();
    sn.format = get("format") || "json";
    sn.path = get("path").trim();
    sn.line = Number(get("line")) || 0;
    sn.delimiter = get("delimiter");
    sn.index = Number(get("index")) || 0;
    sn.regex = get("regex");
    sn.scale = Number(get("scale")) || 0;
    sn.offset = Number(get("offset")) || 0;
    sn.min = nullish(get("min"));
    sn.max = nullish(get("max"));
    sn.fractionDigits = Number(get("fraction")) || 0;
    sn.topic = get("topic").trim();
    const box = row.querySelector('[name$=".matter"]');
    sn.matter = box ? box.checked : false;
    return sn;
  });
  d.controls = $$(".control-row", form).map((row, i) => {
    const get = name => fieldValue(row, "c" + i + "." + name);
    const ctrl = emptyControl();
    ctrl.id = get("id").trim();
    ctrl.name = get("name").trim();
    ctrl.type = get("type") || "switch";
    ctrl.topic = get("topic").trim();
    const matterBox = row.querySelector(`[name="c${i}.matter"]`);
    ctrl.matter = matterBox ? matterBox.checked : false;
    const readBox = row.querySelector(`[name="c${i}.readEnabled"]`);
    ctrl.readEnabled = readBox ? readBox.checked : false;
    ctrl.read = {
      format: get("format") || "json",
      path: get("path").trim(),
      line: Number(get("line")) || 0,
      delimiter: get("delimiter"),
      index: Number(get("index")) || 0,
      regex: get("regex")
    };
    ctrl.on = { method: get("on.method") || "GET", url: get("on.url").trim(), body: get("on.body"), headers: parseHeaders(get("on.headers")) };
    ctrl.off = { method: get("off.method") || "GET", url: get("off.url").trim(), body: get("off.body"), headers: parseHeaders(get("off.headers")) };
    return ctrl;
  });
  return d;
}

function cleanControlCommand(cmd) {
  cmd = cmd || {};
  const out = {};
  if (cmd.url) out.url = cmd.url;
  const method = (cmd.method || "GET").toUpperCase();
  if (method !== "GET") out.method = method;
  if (cmd.body && cmd.body.trim()) out.body = cmd.body;
  if (cmd.headers && Object.keys(cmd.headers).length) out.headers = cmd.headers;
  return out;
}

function cleanDevice(d) {
  const out = {
    id: d.id, name: d.name, url: d.url, method: d.method,
    enabled: !!d.enabled, sensors: []
  };
  if (d.intervalSec) out.intervalSec = Number(d.intervalSec);
  if (d.timeoutSec) out.timeoutSec = Number(d.timeoutSec);
  if (d.body.trim()) out.body = d.body;
  if (Object.keys(d.headers).length) out.headers = d.headers;
  out.sensors = d.sensors.map(s => {
    const sn = { id: s.id, name: s.name, type: s.type, format: s.format };
    if (s.unit) sn.unit = s.unit;
    if (s.topic) sn.topic = s.topic;
    if (s.format === "json") {
      if (s.path) sn.path = s.path;
    } else {
      if (s.line > 0) sn.line = s.line;
      if (s.delimiter) sn.delimiter = s.delimiter;
      if (s.index > 0) sn.index = s.index;
      if (s.regex) sn.regex = s.regex;
    }
    if (s.scale) sn.scale = s.scale;
    if (s.offset) sn.offset = s.offset;
    if (s.min !== null && s.min !== "") sn.min = Number(s.min);
    if (s.max !== null && s.max !== "") sn.max = Number(s.max);
    if (s.fractionDigits) sn.fractionDigits = s.fractionDigits;
    return sn;
  });
  out.controls = (d.controls || []).map(c => {
    const ctrl = { id: c.id };
    if (c.name) ctrl.name = c.name;
    ctrl.type = c.type || "switch";
    if (c.topic) ctrl.topic = c.topic;
    if (c.readEnabled) {
      const r = c.read || {};
      const read = { format: r.format || "json" };
      if (read.format === "json") {
        if (r.path) read.path = r.path;
      } else {
        if (r.line > 0) read.line = Number(r.line);
        if (r.delimiter) read.delimiter = r.delimiter;
        if (r.index > 0) read.index = Number(r.index);
        if (r.regex) read.regex = r.regex;
      }
      ctrl.read = read;
    }
    ctrl.on = cleanControlCommand(c.on);
    ctrl.off = cleanControlCommand(c.off);
    return ctrl;
  });
  return out;
}

function uniqueEndpointId(endpoints, base) {
  let id = base.replace(/[^a-zA-Z0-9._-]/g, "_") || "endpoint";
  let n = 2;
  const taken = new Set(endpoints.map(ep => ep.id));
  while (taken.has(id)) {
    id = base.replace(/[^a-zA-Z0-9._-]/g, "_") + "_" + n;
    n++;
  }
  return id;
}

// Keep Matter endpoints in sync with the sensor and control lists: a checked
// item gets an endpoint, an unchecked one loses it, and removed items drop
// their endpoint.
function syncDeviceEndpoints(cfg, device, sensors, controls, prevTopics) {
  cfg.endpoints = cfg.endpoints || [];
  controls = controls || [];
  const nextTopics = sensors.map(s => deviceTopic(device, s)).concat(controls.map(c => deviceTopic(device, c)));
  cfg.endpoints = cfg.endpoints.filter(ep => prevTopics.indexOf(ep.topic) < 0 || nextTopics.indexOf(ep.topic) >= 0);
  sensors.forEach((s, i) => {
    const topic = nextTopics[i];
    const existing = cfg.endpoints.find(ep => ep.topic === topic);
    if (s.matter) {
      if (existing) {
        existing.type = s.type;
        existing.name = s.name || s.id;
        if (s.unit) existing.unit = s.unit;
        else delete existing.unit;
      } else {
        const ep = {
          id: uniqueEndpointId(cfg.endpoints, device.id + "_" + s.id),
          type: s.type,
          name: s.name || s.id,
          topic: topic
        };
        if (s.unit) ep.unit = s.unit;
        cfg.endpoints.push(ep);
      }
      const ep = existing || cfg.endpoints[cfg.endpoints.length - 1];
      if (s.type === "number") {
        if (s.min !== null && s.min !== undefined && s.min !== "") ep.min = Number(s.min);
        else delete ep.min;
        if (s.max !== null && s.max !== undefined && s.max !== "") ep.max = Number(s.max);
        else delete ep.max;
        if (s.fractionDigits) ep.fractionDigits = Number(s.fractionDigits);
        else delete ep.fractionDigits;
      } else {
        delete ep.min;
        delete ep.max;
        delete ep.fractionDigits;
      }
    } else if (existing) {
      cfg.endpoints = cfg.endpoints.filter(ep => ep !== existing);
    }
  });
  controls.forEach(c => {
    const topic = deviceTopic(device, c);
    const existing = cfg.endpoints.find(ep => ep.topic === topic);
    if (c.matter) {
      if (existing) {
        existing.type = c.type || "switch";
        existing.name = c.name || c.id;
        existing.write = { device: device.id, control: c.id };
      } else {
        cfg.endpoints.push({
          id: uniqueEndpointId(cfg.endpoints, device.id + "_" + c.id),
          type: c.type || "switch",
          name: c.name || c.id,
          topic: topic,
          write: { device: device.id, control: c.id }
        });
      }
    } else if (existing) {
      cfg.endpoints = cfg.endpoints.filter(ep => ep !== existing);
    }
  });
}

function deviceTopics(device) {
  return (device.sensors || []).map(s => deviceTopic(device, s))
    .concat((device.controls || []).map(c => deviceTopic(device, c)));
}

async function applyConfig(cfg) {
  const res = await api("/api/config", { method: "PUT", body: cfg });
  S.warnings = res.warnings || [];
  const d = await api("/api/config");
  S.config = d.config || {};
  S.configPath = d.configPath || S.configPath;
  const dv = await api("/api/devices");
  S.devices = { devices: dv.devices || [], status: dv.status || {} };
  return res;
}

const DEVICE_ID_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/;

// Client-side mirror of the server validation: report every problem at once
// and point at the offending field instead of failing silently.
function validateDeviceDraft(d) {
  const out = [];
  const add = (name, message) => out.push({ name, message });
  if (!d.id) add("id", "ID устройства: поле не может быть пустым.");
  else if (!DEVICE_ID_RE.test(d.id)) add("id", "ID: латиница, цифры, точка, дефис или подчёркивание, первая — буква или цифра.");
  if (!d.url) add("url", "URL опроса: поле не может быть пустым.");
  else if (!/^https?:\/\/\S+$/i.test(d.url)) add("url", "URL должен начинаться с http:// или https://.");
  else {
    try { new URL(d.url); } catch (e) { add("url", "URL не разбирается: " + e.message); }
  }
  if (d.intervalSec && d.intervalSec < 5) add("intervalSec", "Интервал опроса — не меньше 5 секунд.");
  if (d.timeoutSec && (d.timeoutSec < 1 || d.timeoutSec > 120)) add("timeoutSec", "Таймаут — от 1 до 120 секунд.");
  const controls = d.controls || [];
  if (!d.sensors.length && !controls.length) add(null, "Добавьте хотя бы один датчик или реле.");
  const seen = new Set();
  const takenTopics = new Map();
  const checkTopic = (base, label, topic) => {
    if (!topic) return;
    if (takenTopics.has(topic)) add(base + "topic", label + ": тема «" + topic + "» уже занята (" + takenTopics.get(topic) + ").");
    else takenTopics.set(topic, label);
  };
  d.sensors.forEach((s, i) => {
    const base = "s" + i + ".";
    const label = "Датчик " + (i + 1);
    if (!s.id) add(base + "id", label + ": ID не может быть пустым.");
    else if (!DEVICE_ID_RE.test(s.id)) add(base + "id", label + ": ID — латиница, цифры, точка, дефис или подчёркивание.");
    else if (seen.has(s.id)) add(base + "id", label + ": ID «" + s.id + "» уже занят другим датчиком.");
    if (s.id) seen.add(s.id);
    if (s.format === "json" && !s.path) add(base + "path", label + ": укажите JSON-путь к значению.");
    if (s.format === "text" && s.regex) {
      try { new RegExp(s.regex); } catch (e) { add(base + "regex", label + ": regex не компилируется — " + e.message); }
    }
    if (s.min !== null && s.max !== null && Number(s.min) > Number(s.max)) {
      add(base + "min", label + ": минимум больше максимума.");
    }
    if (d.id && s.id) checkTopic(base, label, s.topic || ("router.ext." + d.id + "." + s.id));
  });
  controls.forEach((c, i) => {
    const base = "c" + i + ".";
    const label = "Реле " + (i + 1);
    const ctrl = c.type || "switch";
    if (!c.id) add(base + "id", label + ": ID не может быть пустым.");
    else if (!DEVICE_ID_RE.test(c.id)) add(base + "id", label + ": ID — латиница, цифры, точка, дефис или подчёркивание.");
    else if (seen.has(c.id)) add(base + "id", label + ": ID «" + c.id + "» уже занят другим датчиком или реле.");
    if (c.id) seen.add(c.id);
    if (ctrl !== "switch" && ctrl !== "outlet") add(base + "type", label + ": тип должен быть switch или outlet.");
    if (d.id && c.id) checkTopic(base, label, c.topic || ("router.ext." + d.id + "." + c.id));
    if (c.readEnabled) {
      const r = c.read || {};
      const format = r.format || "json";
      if (format === "json" && !String(r.path || "").trim()) add(base + "path", label + ": укажите JSON-путь к состоянию.");
      if (format === "text" && r.regex) {
        try { new RegExp(r.regex); } catch (e) { add(base + "regex", label + ": regex чтения состояния не компилируется — " + e.message); }
      }
    }
    [["on", "Включение"], ["off", "Выключение"]].forEach(([dir, dirLabel]) => {
      const cmd = c[dir] || {};
      const prefix = base + dir + ".";
      const msgLabel = label + " [" + dirLabel + "]";
      const url = String(cmd.url || "").trim();
      if (!url) {
        add(prefix + "url", msgLabel + ": укажите URL команды (полный или путь от URL опроса).");
      } else {
        const sample = url.replace(/\{\{\s*value(?:\s*\|\s*(?:bool10|onoff))?\s*\}\}/g, "on");
        if (/^https?:\/\//i.test(sample)) {
          try { new URL(sample); } catch (e) { add(prefix + "url", msgLabel + ": URL не разбирается — " + e.message); }
        } else if (!sample.startsWith("/")) {
          add(prefix + "url", msgLabel + ": URL должен начинаться с http://, https:// или / (путь от URL опроса).");
        }
      }
      const method = (cmd.method || "GET").toUpperCase();
      if (method !== "GET" && method !== "POST") add(prefix + "method", msgLabel + ": метод должен быть GET или POST.");
      if (method === "GET" && cmd.body && cmd.body.trim()) add(prefix + "body", msgLabel + ": тело отправляется только с методом POST.");
    });
  });
  return out;
}

function focusDeviceProblems(problems) {
  problems.forEach(p => {
    if (!p.name) return;
    const el = $(`form[data-form="device"] [name="${p.name}"]`);
    if (el) el.classList.add("bad");
  });
  const first = problems.find(p => p.name);
  if (!first) return;
  const el = $(`form[data-form="device"] [name="${first.name}"]`);
  if (!el) return;
  const details = el.closest("details");
  if (details) details.open = true;
  el.focus({ preventScroll: true });
  el.scrollIntoView({ block: "center", behavior: "smooth" });
}

async function saveDevice() {
  const draft = readDeviceForm();
  if (!draft) return;
  const problems = validateDeviceDraft(draft);
  if (problems.length) {
    S.deviceErrors = problems.map(p => p.message);
    render();
    focusDeviceProblems(problems);
    toast("Проверьте поля формы", "bad");
    return;
  }
  const cfg = JSON.parse(JSON.stringify(S.config || {}));
  cfg.devices = cfg.devices || [];
  const prev = cfg.devices.find(x => x.id === draft.id);
  const device = cleanDevice(draft);
  if (prev) {
    cfg.devices[cfg.devices.indexOf(prev)] = device;
  } else {
    cfg.devices.push(device);
  }
  const prevTopics = prev ? deviceTopics(prev) : [];
  syncDeviceEndpoints(cfg, device, draft.sensors, draft.controls || [], prevTopics);

  try {
    await applyConfig(cfg);
    S.deviceDraft = null;
    S.deviceErrors = [];
    toast("Устройство сохранено", "ok");
    render();
  } catch (e) {
    S.deviceErrors = (e.data && e.data.details) || [e.message];
    toast("Не сохранено: " + e.message, "bad");
    render();
  }
}

async function deleteDevice(id) {
  const dev = ((S.config && S.config.devices) || []).find(d => d.id === id);
  if (!dev) return;
  if (!confirm("Удалить устройство «" + (dev.name || id) + "» и его датчики/реле?")) return;
  const cfg = JSON.parse(JSON.stringify(S.config || {}));
  const topics = deviceTopics(dev);
  cfg.devices = (cfg.devices || []).filter(d => d.id !== id);
  cfg.endpoints = (cfg.endpoints || []).filter(ep => topics.indexOf(ep.topic) < 0);
  try {
    await applyConfig(cfg);
    if (S.deviceDraft && S.deviceDraft.id === id) S.deviceDraft = null;
    toast("Устройство удалено", "ok");
  } catch (e) {
    toast("Не удалено: " + e.message, "bad");
  }
  render();
}

async function pollDevice(el, id) {
  if (S.deviceDraft) readDeviceForm();
  el.disabled = true;
  try {
    await api("/api/devices/" + encodeURIComponent(id) + "/poll", { method: "POST", body: {} });
    toast("Опрошено: " + id, "ok");
  } catch (e) {
    toast("Опрос не удался: " + e.message, "bad");
  }
  try {
    const d = await api("/api/devices");
    S.devices = { devices: d.devices || [], status: d.status || {} };
  } catch (e) {}
  render();
}

async function setDeviceControl(id, control, value) {
  if (S.deviceDraft) readDeviceForm();
  try {
    await api("/api/devices/" + encodeURIComponent(id) + "/controls/" + encodeURIComponent(control), {
      method: "POST", body: { value: !!value }
    });
    toast((value ? "Включено: " : "Выключено: ") + control, "ok");
  } catch (e) {
    toast("Команда не выполнена: " + e.message, "bad");
  }
  try {
    const d = await api("/api/devices");
    S.devices = { devices: d.devices || [], status: d.status || {} };
  } catch (e) {}
  render();
}

function controlIsOn(value) {
  if (typeof value === "boolean") return value;
  if (typeof value === "number") return value !== 0;
  if (typeof value === "string") {
    return ["1", "true", "on", "yes", "up", "open", "connected"].indexOf(value.trim().toLowerCase()) >= 0;
  }
  return false;
}

function sensorRowHtml(s, i) {
  const opt = (list, cur) => list.map(v => `<option value="${esc(v)}" ${v === cur ? "selected" : ""}>${esc(v)}</option>`).join("");
  const types = [
    ["temperature", "Температура"],
    ["humidity", "Влажность"],
    ["pressure", "Давление"],
    ["illuminance", "Освещённость"],
    ["contact", "Контакт"],
    ["switch", "Переключатель"],
    ["outlet", "Розетка"],
    ["number", "Число"]
  ];
  const typeOpt = cur => types.map(([v, label]) =>
    `<option value="${v}" ${v === cur ? "selected" : ""}>${esc(label)} (${v})</option>`).join("");
  const delims = [
    ["", "Не задан"],
    ["tab", "Табуляция"],
    ["space", "Пробел"],
    ["comma", "Запятая"],
    ["semicolon", "Точка с запятой"],
    ["pipe", "Вертикальная черта"],
    ["newline", "Перевод строки"],
    ["whole", "Весь ответ"]
  ];
  if (s.delimiter && !delims.some(d => d[0] === s.delimiter)) delims.push([s.delimiter, "Свой: " + s.delimiter]);
  const delimOpt = cur => delims.map(([v, label]) =>
    `<option value="${esc(v)}" ${v === (cur || "") ? "selected" : ""}>${esc(label)}</option>`).join("");
  const isText = (s.format || "json") === "text";
  const deviceId = (S.deviceDraft && S.deviceDraft.id) || "…";
  const subtitle = s.name || s.id || "новый датчик";
  return `<section class="sensor-row sensor-card ${isText ? "is-text" : "is-json"}" data-sensor-index="${i}">
    <header class="sensor-card-head">
      <div class="sensor-card-title">
        <span class="sensor-index">${i + 1}</span>
        <div class="sensor-card-titles">
          <strong>Датчик ${i + 1}</strong>
          <span class="sensor-sub">${esc(subtitle)}</span>
        </div>
      </div>
      <button class="btn small ghost icon-btn sensor-remove" type="button" data-act="device-remove-sensor" data-index="${i}" title="Удалить датчик" aria-label="Удалить датчик ${i + 1}">${icon("trash-2")}</button>
    </header>
    <div class="sensor-card-body">
      <div class="dev-grid cols-4">
        <label class="field"><span>ID</span>
          <input name="s${i}.id" value="${esc(s.id)}" placeholder="temp" spellcheck="false" autocomplete="off" required></label>
        <label class="field"><span>Название</span>
          <input name="s${i}.name" value="${esc(s.name)}" placeholder="Температура в гараже"></label>
        <label class="field"><span>Тип Matter</span>
          <select name="s${i}.type">${typeOpt(s.type || "number")}</select></label>
        <label class="field"><span>Единица</span>
          <input name="s${i}.unit" value="${esc(s.unit)}" placeholder="°C">
          <small class="hint">Для number: °C/°F/K, %, hPa/bar/psi, lux, W/kW, V, A, Hz, Wh/kWh, m3/h, l/min и др.</small></label>
      </div>
      <div class="dev-grid cols-3">
        <label class="field"><span>Формат ответа</span>
          <select name="s${i}.format" class="sensor-format">${opt(["json", "text"], s.format || "json")}</select></label>
        <label class="field span-2 json-field"><span>JSON-путь</span>
          <input name="s${i}.path" value="${esc(s.path)}" placeholder="data.sensors[0].value" spellcheck="false" autocomplete="off">
          <small class="hint">Точки — вложенность, <code>[0]</code> — индекс массива.</small></label>
      </div>
      <div class="dev-grid cols-3 text-fields">
        <label class="field"><span>Строка</span>
          <input type="number" min="0" name="s${i}.line" value="${esc(s.line || "")}" placeholder="1"></label>
        <label class="field"><span>Разделитель</span>
          <select name="s${i}.delimiter">${delimOpt(s.delimiter)}</select></label>
        <label class="field"><span>Индекс поля</span>
          <input type="number" min="0" name="s${i}.index" value="${esc(s.index || "")}" placeholder="0"></label>
      </div>
      <details class="disclosure sensor-advanced">
        <summary>${icon("chevron-down")}<span>Дополнительно</span><span class="hint">regex, масштаб, границы, тема</span></summary>
        <div class="disclosure-body">
          <div class="dev-grid cols-3">
            <label class="field span-3"><span>Regex (берётся группа 1)</span>
              <input name="s${i}.regex" value="${esc(s.regex)}" placeholder="temperature:\\s*([0-9.]+)" spellcheck="false" autocomplete="off">
              <small class="hint">Для текста: если задан, строка и разделитель не используются.</small></label>
            <label class="field"><span>Множитель</span>
              <input type="number" step="any" name="s${i}.scale" value="${esc(s.scale || "")}" placeholder="1"></label>
            <label class="field"><span>Смещение</span>
              <input type="number" step="any" name="s${i}.offset" value="${esc(s.offset || "")}" placeholder="0"></label>
            <label class="field"><span>Знаков после запятой</span>
              <input type="number" min="0" max="6" name="s${i}.fraction" value="${esc(s.fractionDigits || "")}" placeholder="0"></label>
            <label class="field"><span>Минимум</span>
              <input type="number" step="any" name="s${i}.min" value="${s.min === null || s.min === undefined ? "" : esc(s.min)}"></label>
            <label class="field"><span>Максимум</span>
              <input type="number" step="any" name="s${i}.max" value="${s.max === null || s.max === undefined ? "" : esc(s.max)}"></label>
            <label class="field"><span>Своя тема</span>
              <input name="s${i}.topic" value="${esc(s.topic)}" placeholder="router.ext.…" spellcheck="false" autocomplete="off">
              <small class="hint">Пусто — тема по умолчанию.</small></label>
          </div>
        </div>
      </details>
    </div>
    <footer class="sensor-card-foot">
      <label class="check"><input type="checkbox" name="s${i}.matter" ${s.matter ? "checked" : ""}><span>Опубликовать в Matter</span></label>
      <code class="sensor-topic" title="Тема, в которую пишется значение">${esc(s.topic || "router.ext." + deviceId + "." + (s.id || "…"))}</code>
    </footer>
  </section>`;
}

function controlRowHtml(c, i) {
  const opt = (list, cur) => list.map(v => `<option value="${esc(v)}" ${v === cur ? "selected" : ""}>${esc(v)}</option>`).join("");
  const types = [["switch", "Переключатель"], ["outlet", "Розетка"]];
  const typeOpt = cur => types.map(([v, label]) =>
    `<option value="${v}" ${v === (cur || "switch") ? "selected" : ""}>${esc(label)} (${v})</option>`).join("");
  const delims = [
    ["", "Не задан"],
    ["tab", "Табуляция"],
    ["space", "Пробел"],
    ["comma", "Запятая"],
    ["semicolon", "Точка с запятой"],
    ["pipe", "Вертикальная черта"],
    ["newline", "Перевод строки"],
    ["whole", "Весь ответ"]
  ];
  const read = c.read || emptyReadSensor();
  if (read.delimiter && !delims.some(d => d[0] === read.delimiter)) delims.push([read.delimiter, "Свой: " + read.delimiter]);
  const delimOpt = cur => delims.map(([v, label]) =>
    `<option value="${esc(v)}" ${v === (cur || "") ? "selected" : ""}>${esc(label)}</option>`).join("");
  const isText = (read.format || "json") === "text";
  const deviceId = (S.deviceDraft && S.deviceDraft.id) || "…";
  const subtitle = c.name || c.id || "новое реле";
  const cmdCard = (dir, title, side) => {
    const cmd = c[dir] || emptyControlCommand("GET");
    const method = (cmd.method || "GET").toUpperCase();
    const headers = cmd.headers || {};
    const hasAdvanced = !!((cmd.body && cmd.body.trim()) || Object.keys(headers).length);
    const placeholder = dir === "on" ? "/relay/0?turn=on" : "/relay/0?turn=off";
    return `<div class="cmd-card is-${side}">
      <div class="cmd-card-head">
        <span class="cmd-dot"></span>
        <strong>${esc(title)}</strong>
        <span class="badge ${side === "on" ? "accent" : ""}">${side === "on" ? "ON" : "OFF"}</span>
      </div>
      <div class="dev-grid cols-3">
        <label class="field"><span>Метод</span>
          <select name="c${i}.${dir}.method">
            <option value="GET" ${method !== "POST" ? "selected" : ""}>GET</option>
            <option value="POST" ${method === "POST" ? "selected" : ""}>POST</option>
          </select></label>
        <label class="field span-2"><span>URL команды</span>
          <input name="c${i}.${dir}.url" value="${esc(cmd.url)}" placeholder="${placeholder}" spellcheck="false" autocomplete="off">
          <small class="hint">Полный URL или путь от URL опроса. Шаблоны: <code>{{value|onoff}}</code>, <code>{{value}}</code>, <code>{{value|bool10}}</code>.</small></label>
      </div>
      <details class="disclosure cmd-advanced" ${hasAdvanced ? "open" : ""}>
        <summary>${icon("chevron-down")}<span>Тело и заголовки</span><span class="hint">для POST и своих заголовков</span></summary>
        <div class="disclosure-body">
          <label class="field"><span>Тело запроса</span>
            <textarea name="c${i}.${dir}.body" rows="2" spellcheck="false" placeholder="{&quot;state&quot;: {{value}}}">${esc(cmd.body || "")}</textarea></label>
          <label class="field"><span>Доп. заголовки</span>
            <textarea name="c${i}.${dir}.headers" rows="2" spellcheck="false" placeholder="X-Token: …">${esc(headersToText(headers))}</textarea>
            <small class="hint">По одному на строку; перекрывают общие заголовки устройства.</small></label>
        </div>
      </details>
    </div>`;
  };
  return `<section class="control-row sensor-card ${c.readEnabled ? "is-readable" : ""} ${isText ? "is-text" : "is-json"}" data-control-index="${i}">
    <header class="sensor-card-head">
      <div class="sensor-card-title">
        <span class="sensor-index">${i + 1}</span>
        <div class="sensor-card-titles">
          <strong>Реле ${i + 1}</strong>
          <span class="sensor-sub">${esc(subtitle)}</span>
        </div>
      </div>
      <button class="btn small ghost icon-btn sensor-remove" type="button" data-act="device-remove-control" data-index="${i}" title="Удалить реле" aria-label="Удалить реле ${i + 1}">${icon("trash-2")}</button>
    </header>
    <div class="sensor-card-body">
      <div class="dev-grid cols-4">
        <label class="field"><span>ID</span>
          <input name="c${i}.id" value="${esc(c.id)}" placeholder="relay0" spellcheck="false" autocomplete="off" required></label>
        <label class="field"><span>Название</span>
          <input name="c${i}.name" value="${esc(c.name)}" placeholder="Свет в гараже"></label>
        <label class="field"><span>Тип Matter</span>
          <select name="c${i}.type">${typeOpt(c.type)}</select></label>
        <label class="field"><span>Своя тема</span>
          <input name="c${i}.topic" value="${esc(c.topic)}" placeholder="router.ext.…" spellcheck="false" autocomplete="off">
          <small class="hint">Пусто — тема по умолчанию.</small></label>
      </div>
      <div class="control-read">
        <label class="check"><input type="checkbox" name="c${i}.readEnabled" ${c.readEnabled ? "checked" : ""}><span>Читать состояние из ответа устройства</span></label>
        <div class="control-read-fields">
          <div class="dev-grid cols-3">
            <label class="field"><span>Формат ответа</span>
              <select name="c${i}.format">${opt(["json", "text"], read.format || "json")}</select></label>
            <label class="field span-2 json-field"><span>JSON-путь к состоянию</span>
              <input name="c${i}.path" value="${esc(read.path)}" placeholder="relays.0.ison" spellcheck="false" autocomplete="off">
              <small class="hint">Точки — вложенность, <code>[0]</code> — индекс массива. Для Tasmota это <code>POWER</code>.</small></label>
          </div>
          <div class="dev-grid cols-3 text-fields">
            <label class="field"><span>Строка</span>
              <input type="number" min="0" name="c${i}.line" value="${esc(read.line || "")}" placeholder="1"></label>
            <label class="field"><span>Разделитель</span>
              <select name="c${i}.delimiter">${delimOpt(read.delimiter)}</select></label>
            <label class="field"><span>Индекс поля</span>
              <input type="number" min="0" name="c${i}.index" value="${esc(read.index || "")}" placeholder="0"></label>
          </div>
          <div class="dev-grid cols-3 text-fields">
            <label class="field span-3"><span>Regex (берётся группа 1)</span>
              <input name="c${i}.regex" value="${esc(read.regex)}" placeholder="POWER[=:]\\s*(\\w+)" spellcheck="false" autocomplete="off">
              <small class="hint">Для текста: если задан, строка и разделитель не используются.</small></label>
          </div>
          <p class="hint">Ответ читается из того же HTTP-опроса, что и датчики. Если чтение выключено, состояние обновляется только командами.</p>
        </div>
      </div>
      <div class="cmd-grid">
        ${cmdCard("on", "Включить", "on")}
        ${cmdCard("off", "Выключить", "off")}
      </div>
    </div>
    <footer class="sensor-card-foot">
      <label class="check"><input type="checkbox" name="c${i}.matter" ${c.matter ? "checked" : ""}><span>Опубликовать в Matter</span></label>
      <code class="sensor-topic" title="Тема состояния реле">${esc(c.topic || "router.ext." + deviceId + "." + (c.id || "…"))}</code>
    </footer>
  </section>`;
}

function deviceFormHtml(d) {
  const errs = S.deviceErrors || [];
  const errBox = errs.length ? `<div class="form-errors" role="alert">
      ${icon("triangle-alert")}
      <div>
        <strong>Проверьте форму</strong>
        <ul>${errs.map(e => `<li>${esc(e)}</li>`).join("")}</ul>
      </div>
    </div>` : "";
  return `<form class="card device-form" data-form="device" autocomplete="off" novalidate>
    <header class="device-form-head">
      <div class="device-form-title">
        <span class="form-icon">${icon("plug")}</span>
        <div>
          <h3>${d.isNew ? "Новое устройство" : "Изменить устройство"}</h3>
          <p class="hint">HTTP-опрос, разбор ответа, датчики и управление реле. Значения попадут в общие темы и, при желании, в Matter.</p>
        </div>
      </div>
      <span class="badge${d.isNew ? "" : " accent"}">${d.isNew ? "новое" : esc(d.id)}</span>
    </header>

    ${errBox}

    <section class="dev-section">
      <div class="dev-section-head">
        <h4>${icon("sliders-horizontal")}<span>Основное</span></h4>
        <p class="hint">ID после создания не меняется: на нём строятся темы датчиков и реле.</p>
      </div>
      <div class="dev-grid cols-4">
        <label class="field"><span>ID устройства</span>
          <input name="id" value="${esc(d.id)}" ${d.isNew ? "" : "readonly"} placeholder="garage" spellcheck="false" autocomplete="off" required></label>
        <label class="field span-2"><span>Название</span>
          <input name="name" value="${esc(d.name)}" placeholder="Датчик в гараже"></label>
        <label class="field"><span>Опрос</span>
          <select name="enabled">
            <option value="1" ${d.enabled !== false ? "selected" : ""}>включён</option>
            <option value="0" ${d.enabled === false ? "selected" : ""}>выключен</option></select></label>
      </div>
    </section>

    <section class="dev-section">
      <div class="dev-section-head">
        <h4>${icon("globe")}<span>HTTP-запрос</span></h4>
        <p class="hint">Ответ устройства ограничен 1 МиБ, ошибки видны в карточке и логах.</p>
      </div>
      <div class="dev-grid cols-4">
        <label class="field"><span>Метод</span>
          <select name="method">
            <option value="GET" ${d.method !== "POST" ? "selected" : ""}>GET</option>
            <option value="POST" ${d.method === "POST" ? "selected" : ""}>POST</option></select></label>
        <label class="field span-3"><span>URL опроса</span>
          <input name="url" value="${esc(d.url)}" placeholder="http://192.168.1.50/api/status" spellcheck="false" autocomplete="off" required>
          <small class="hint">Только <code>http://</code> или <code>https://</code>; адрес должен быть доступен с роутера.</small></label>
      </div>
    </section>

    <section class="dev-section">
      <div class="dev-section-head">
        <h4>${icon("clock")}<span>Интервал и таймаут</span></h4>
        <p class="hint">Минимум 5 секунд между опросами, таймаут запроса — от 1 до 120 секунд.</p>
      </div>
      <div class="dev-grid cols-2">
        <label class="field"><span>Интервал опроса, сек</span>
          <input type="number" min="5" max="86400" name="intervalSec" value="${esc(d.intervalSec || 60)}"></label>
        <label class="field"><span>Таймаут запроса, сек</span>
          <input type="number" min="1" max="120" name="timeoutSec" value="${esc(d.timeoutSec || 5)}"></label>
      </div>
    </section>

    <section class="dev-section">
      <div class="dev-section-head">
        <h4>${icon("code-2")}<span>Заголовки и тело</span></h4>
        <p class="hint">Заголовки — по одному на строку. Тело отправляется только для POST.</p>
      </div>
      <div class="dev-grid cols-2">
        <label class="field"><span>HTTP-заголовки</span>
          <textarea name="headers" rows="4" spellcheck="false" placeholder="Authorization: Bearer …">${esc(headersToText(d.headers))}</textarea></label>
        <label class="field"><span>Тело POST</span>
          <textarea name="body" rows="4" spellcheck="false" placeholder="{&quot;cmd&quot;:&quot;status&quot;}">${esc(d.body)}</textarea></label>
      </div>
    </section>

    <section class="dev-section dev-sensors-section">
      <div class="dev-section-head with-action">
        <div>
          <h4>${icon("list")}<span>Датчики</span></h4>
          <p class="hint">Один ответ может дать несколько датчиков: у каждого свой путь или позиция.</p>
        </div>
        <button class="btn small" type="button" data-act="device-add-sensor">${icon("plus")}<span>Добавить датчик</span></button>
      </div>
      <div class="sensor-list">
        ${(d.sensors || []).map(sensorRowHtml).join("")}
      </div>
    </section>

    <section class="dev-section dev-controls-section">
      <div class="dev-section-head with-action">
        <div>
          <h4>${icon("zap")}<span>Реле и управление</span></h4>
          <p class="hint">Реле и розетки: HTTP-команды включения и выключения. Состояние читается из того же ответа устройства, что и датчики.</p>
        </div>
        <button class="btn small" type="button" data-act="device-add-control">${icon("plus")}<span>Добавить реле</span></button>
      </div>
      <div class="control-list sensor-list">
        ${(d.controls || []).map(controlRowHtml).join("") || `<div class="control-empty hint">Реле не добавлены — устройство будет работать только как датчик.</div>`}
      </div>
    </section>

    <footer class="device-form-actions">
      <button class="btn primary" type="submit">${icon("save")}<span>Сохранить устройство</span></button>
      <button class="btn ghost" type="button" data-act="device-cancel">${icon("x")}<span>Отмена</span></button>
    </footer>
  </form>`;
}

function deviceCard(d, st) {
  const sensors = d.sensors || [];
  const rows = sensors.map(s => {
    const value = st.values ? st.values[s.id] : undefined;
    const topic = (st.topics && st.topics[s.id]) || deviceTopic(d, s);
    const shown = value === undefined ? "—"
      : ((typeof value === "number" && s.fractionDigits) ? num(value, s.fractionDigits) : fmtValue(value)) + (s.unit ? " " + s.unit : "");
    return `<tr>
      <td data-label="Датчик"><strong>${esc(s.name || s.id)}</strong><div class="muted small">${esc(s.id)}</div></td>
      <td data-label="Тип"><span class="badge">${esc(s.type)}</span></td>
      <td data-label="Значение" class="topic-value">${esc(shown)}</td>
      <td data-label="Тема"><span class="topic-name">${esc(topic)}</span></td>
    </tr>`;
  }).join("") || `<tr><td colspan="4" class="muted">Датчиков нет</td></tr>`;
  const controls = d.controls || [];
  const controlRows = controls.map(c => {
    const raw = st.controls ? st.controls[c.id] : undefined;
    const known = raw !== undefined;
    const on = controlIsOn(raw);
    const topic = (st.controlTopics && st.controlTopics[c.id]) || deviceTopic(d, c);
    const badge = !known ? `<span class="badge">—</span>`
      : (on ? `<span class="badge ok">вкл</span>` : `<span class="badge">выкл</span>`);
    return `<tr>
      <td data-label="Реле"><strong>${esc(c.name || c.id)}</strong><div class="muted small">${esc(c.id)}</div></td>
      <td data-label="Тип"><span class="badge">${esc(c.type || "switch")}</span></td>
      <td data-label="Состояние">${badge}</td>
      <td data-label="Тема"><span class="topic-name">${esc(topic)}</span></td>
      <td data-label="Управление" class="cell-action"><button class="btn small ${on ? "" : "primary"}" data-act="device-control" data-id="${esc(d.id)}" data-control="${esc(c.id)}" data-value="${on ? "0" : "1"}">${icon("zap")}<span>${on ? "Выключить" : "Включить"}</span></button></td>
    </tr>`;
  }).join("");
  const controlsHtml = controls.length ? `<div class="device-controls-block">
      <div class="device-controls-title">${icon("zap")}<span>Реле и управление</span></div>
      <div class="table-wrap"><table><thead><tr><th>Реле</th><th>Тип</th><th>Состояние</th><th>Тема</th><th>Управление</th></tr></thead>
      <tbody>${controlRows}</tbody></table></div>
    </div>` : "";
  const statusText = st.lastRun ? `опрос ${ago(st.lastRun)} · ${st.lastMs || 0} мс` : "ещё не опрашивалось";
  return `<div class="card device-card">
    <div class="card-head">
      <h3>${icon("plug")}<span>${esc(d.name || d.id)}</span>
        ${d.enabled === false ? `<span class="badge">выкл</span>` : `<span class="badge ok">вкл</span>`}
      </h3>
      <div class="row">
        <button class="btn small" data-act="device-poll" data-id="${esc(d.id)}" ${d.enabled === false ? "disabled" : ""}>${icon("refresh-cw")}<span>Опросить</span></button>
        <button class="btn small" data-act="device-edit" data-id="${esc(d.id)}">${icon("pencil")}<span>Изменить</span></button>
        <button class="btn small danger" data-act="device-del" data-id="${esc(d.id)}">${icon("trash-2")}<span>Удалить</span></button>
      </div>
    </div>
    <dl class="kv">
      <dt>Запрос</dt><dd><code>${esc(d.method || "GET")} ${esc(d.url)}</code></dd>
      <dt>Период</dt><dd>${esc(d.intervalSec || 60)} с · таймаут ${esc(d.timeoutSec || 5)} с · ID <span class="topic-name">${esc(d.id)}</span></dd>
      <dt>Статус</dt><dd>${esc(statusText)}</dd>
    </dl>
    ${st.lastError ? `<div class="notice bad">${icon("triangle-alert")}<div class="small">${esc(st.lastError)}</div></div>` : ""}
    <div class="table-wrap"><table><thead><tr><th>Датчик</th><th>Тип</th><th>Значение</th><th>Тема</th></tr></thead>
    <tbody>${rows}</tbody></table></div>
    ${controlsHtml}
  </div>`;
}

function renderDevices() {
  const devices = (S.devices && S.devices.devices) || [];
  const status = (S.devices && S.devices.status) || {};
  const cards = devices.map(d => deviceCard(d, status[d.id] || {})).join("");
  const editor = S.deviceDraft ? deviceFormHtml(S.deviceDraft) : "";
  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Устройства</h2>
      <p class="page-sub">Свои датчики, реле и розетки: HTTP-опрос и управление, разбор JSON или текста, значения в общих темах и в Matter.</p>
    </div>
    <div class="page-actions">
      <button class="btn primary" data-act="device-new">${icon("plus")}<span>Добавить устройство</span></button>
    </div>
  </header>
  ${editor}
  ${cards || `<div class="card"><div class="empty">${icon("plug")}<span>Пока нет внешних устройств. Добавьте первое — например, датчик температуры или реле с HTTP API.</span></div></div>`}
  <div class="card">
    <div class="card-head"><h3>${icon("list")}<span>Как настроить</span></h3></div>
    <div class="device-help muted small">
      <p><strong>JSON.</strong> Путь к значению: <code>temperature</code> или <code>data.sensors[0].value</code>.</p>
      <p><strong>Текст.</strong> Выберите строку (1, 2, …), разделитель (<code>tab</code>, <code>space</code>, <code>comma</code>, <code>semicolon</code>, <code>pipe</code>, <code>newline</code>) и индекс поля с нуля. Либо regex — берётся первая группа.</p>
      <p>Один ответ может дать несколько датчиков и состояние реле: у каждого свой путь или позиция. Галочка «Опубликовать в Matter» создаёт endpoint автоматически.</p>
      <p><strong>Реле и розетки.</strong> В секции «Реле и управление» укажите, откуда читать состояние (например, <code>relays.0.ison</code> или <code>POWER</code>), и HTTP-команды включения/выключения. URL команды — полный или путь от URL опроса, например <code>/relay/0?turn={{value|onoff}}</code>; шаблоны <code>{{value}}</code>, <code>{{value|bool10}}</code>, <code>{{value|onoff}}</code> работают в URL, теле и заголовках. Галочка Matter создаёт switch/outlet endpoint, который пишет прямо в устройство.</p>
      <p>Команда из панели или Matter сразу обновляет тему реле, а следующий опрос уточняет состояние по ответу устройства. Ошибки команд видны в карточке и логах; кнопка «Опросить» запускает опрос вручную.</p>
    </div>
  </div>`;
}

/* -------------------------------------------------------------- buttons */

function buttonHtml(b, compact) {
  const actionId = b.action || b.id;
  const a = (S.config.actions || {})[actionId] || {};
  const tone = b.color === "danger" ? "danger" : (b.color === "accent" ? "primary" : "");
  const off = a.enabled === false;
  const running = S.running && S.running.has(actionId);
  return `<div class="card button-card">
    <div class="button-head">
      <span class="metric-icon">${icon(tone === "danger" ? "zap" : "play")}</span>
      <div class="button-meta">
        <div class="title">${esc(b.name || b.id)}</div>
        <div class="muted small">${esc(actionId)}</div>
      </div>
    </div>
    <button class="btn ${tone}" type="button" data-act="run" data-id="${esc(actionId)}" ${off || running ? "disabled" : ""}>
      ${running ? icon("rotate-cw", "spin") : icon(tone === "danger" ? "zap" : "play")}<span>${esc(running ? "Выполняется…" : (compact ? "Выполнить" : (b.name || b.id)))}</span></button>
  </div>`;
}

function actionViewState() {
  const actions = S.config.actions || {};
  const byAction = auditByAction();
  return Object.keys(actions).map(id => {
    const a = actions[id] || {};
    const btn = actionButtonFor(id);
    return {
      id,
      a,
      btn,
      name: actionDisplayName(id, a),
      type: a.type || "?",
      enabled: a.enabled !== false,
      cliOnly: !!a.cliOnly,
      dangerous: isDangerousAction(id, a),
      desc: describeAction(a),
      last: byAction[id] || null,
      running: S.running.has(id)
    };
  });
}

function filteredActions(rows) {
  const q = (S.actionQuery || "").trim().toLowerCase();
  const list = (rows || actionViewState()).filter(r => {
    if (S.actionType !== "all" && r.type !== S.actionType) return false;
    if (S.actionStatus === "on" && !r.enabled) return false;
    if (S.actionStatus === "off" && r.enabled) return false;
    if (q && r.id.toLowerCase().indexOf(q) < 0 && r.name.toLowerCase().indexOf(q) < 0) return false;
    return true;
  });
  const key = (S.actionSort && S.actionSort.key) || "name";
  const dir = (S.actionSort && S.actionSort.dir) === -1 ? -1 : 1;
  list.sort((x, y) => {
    let cmp = 0;
    if (key === "id") {
      cmp = x.id.localeCompare(y.id, "ru");
    } else if (key === "type") {
      cmp = String(x.type).localeCompare(String(y.type), "ru") || x.name.localeCompare(y.name, "ru");
    } else if (key === "recent") {
      const xt = x.last ? parseTs(x.last.ts) : 0;
      const yt = y.last ? parseTs(y.last.ts) : 0;
      cmp = xt - yt;
      if (cmp === 0) cmp = x.name.localeCompare(y.name, "ru");
    } else {
      cmp = x.name.localeCompare(y.name, "ru") || x.id.localeCompare(y.id, "ru");
    }
    return cmp * dir;
  });
  return list;
}

function actionRunButton(r) {
  const cls = "btn " + (r.dangerous ? "danger" : "primary");
  if (r.running) {
    return `<button class="${cls}" type="button" disabled>${icon("rotate-cw", "spin")}<span>Выполняется…</span></button>`;
  }
  const disabled = !r.enabled || r.cliOnly;
  const reason = !r.enabled ? "Действие выключено" : (r.cliOnly ? "Только для CLI" : "");
  return `<button class="${cls}" type="button" data-act="run" data-id="${esc(r.id)}" title="${esc(reason || ("Запустить: " + r.name))}" ${disabled ? "disabled" : ""}>${icon(r.dangerous ? "zap" : "play")}<span>Запустить</span></button>`;
}

function actionCardHtml(r) {
  const last = r.last;
  const cls = ["action-card"];
  if (!r.enabled) cls.push("is-off");
  if (r.dangerous) cls.push("is-danger");
  if (r.running) cls.push("is-running");
  return `<article class="${cls.join(" ")}" data-action-card="${esc(r.id)}">
    <div class="action-card-head">
      <span class="action-icon">${icon(actionTypeIcon(r.type))}</span>
      <div class="action-title">
        <div class="action-name">${esc(r.name)}</div>
        <div class="action-id" title="${esc(r.id)}">${esc(r.id)}</div>
      </div>
      ${r.enabled ? `<span class="badge ok">активно</span>` : `<span class="badge">выключено</span>`}
    </div>
    <div class="action-tags">
      <span class="badge type-badge">${icon(actionTypeIcon(r.type))}<span>${esc(r.type)}</span></span>
      ${r.dangerous ? `<span class="badge bad">${icon("triangle-alert")}<span>опасно</span></span>` : ""}
      ${r.btn ? `<span class="badge accent">кнопка: ${esc(r.btn.name || r.btn.id)}</span>` : ""}
      ${r.cliOnly ? `<span class="badge warn">только CLI</span>` : ""}
    </div>
    <p class="action-desc" title="${esc(r.desc)}">${esc(r.desc || "Описание не задано")}</p>
    <div class="action-run">
      ${actionRunButton(r)}
      <button class="btn small icon-only" type="button" data-act="action-details" data-id="${esc(r.id)}" title="Подробнее" aria-label="Подробнее: ${esc(r.name)}">${icon("info")}</button>
      <button class="btn small icon-only" type="button" data-act="action-edit" data-id="${esc(r.id)}" title="Изменить" aria-label="Изменить: ${esc(r.name)}">${icon("pencil")}</button>
    </div>
    ${r.running ? `<div class="action-progress" role="progressbar" aria-label="Выполняется"><span></span></div>` : ""}
    ${actionCmdDisclosure(r.a)}
    <div class="action-last">
      ${icon("clock")}
      ${last
        ? `<span class="last-time">${esc(fmtCompactDateTime(last.ts))}</span>${auditResultBadge(last)}<span class="nowrap">${esc(fmtMs(last.ms))}</span>${last.error ? `<span class="last-error" title="${esc(last.error)}">${esc(last.error)}</span>` : ""}`
        : `<span>ещё не запускалось</span>`}
    </div>
  </article>`;
}

function actionRowHtml(r) {
  const cls = [];
  if (!r.enabled) cls.push("is-off");
  if (r.running) cls.push("is-running");
  const last = r.last;
  const runBtn = r.running
    ? `<button class="btn small primary icon-only" type="button" disabled title="Выполняется…" aria-label="Выполняется">${icon("rotate-cw", "spin")}</button>`
    : `<button class="btn small ${r.dangerous ? "danger" : "primary"} icon-only" type="button" data-act="run" data-id="${esc(r.id)}" title="${esc(!r.enabled ? "Действие выключено" : (r.cliOnly ? "Только для CLI" : "Запустить: " + r.name))}" aria-label="Запустить: ${esc(r.name)}" ${!r.enabled || r.cliOnly ? "disabled" : ""}>${icon(r.dangerous ? "zap" : "play")}</button>`;
  let resultCell = `<span class="muted small">—</span>`;
  if (r.running) resultCell = `<span class="muted small">выполняется…</span>`;
  else if (last) resultCell = `<div class="result-line">${auditResultBadge(last)}<span class="muted small ms">${esc(fmtMs(last.ms))}</span></div>`;
  return `<tr class="${cls.join(" ")}" data-action-row="${esc(r.id)}">
    <td data-label="ID"><span class="id-chip" title="${esc(r.id)}">${esc(r.id)}</span></td>
    <td data-label="Название" class="cell-name"><span class="name-wrap"><strong class="action-row-name">${esc(r.name)}</strong>${r.dangerous ? `<span class="badge bad">опасно</span>` : ""}</span></td>
    <td data-label="Тип"><span class="badge type-badge">${esc(r.type)}</span></td>
    <td data-label="Описание" class="cell-desc"><span class="desc-text" title="${esc(r.desc)}">${esc(r.desc || "—")}</span></td>
    <td data-label="Статус">${r.enabled ? `<span class="badge ok">вкл</span>` : `<span class="badge">выкл</span>`}${r.cliOnly ? ` <span class="badge warn">CLI</span>` : ""}</td>
    <td data-label="Последний запуск" class="cell-last small muted nowrap">${last ? esc(fmtCompactDateTime(last.ts)) : "—"}</td>
    <td data-label="Результат" class="cell-result">${resultCell}</td>
    <td data-label="Управление" class="cell-actions"><div class="row">
      ${runBtn}
      <button class="btn small icon-only" type="button" data-act="action-details" data-id="${esc(r.id)}" title="Подробнее" aria-label="Подробнее: ${esc(r.name)}">${icon("info")}</button>
      <button class="btn small icon-only" type="button" data-act="action-edit" data-id="${esc(r.id)}" title="Изменить" aria-label="Изменить: ${esc(r.name)}">${icon("pencil")}</button>
    </div></td>
  </tr>`;
}

function filteredJournal() {
  const hidden = S.auditHidden || new Set();
  return (S.audit || [])
    .filter(entry => {
      if (!entry) return false;
      if (hidden.has(auditKey(entry))) return false;
      if (S.journalAction !== "all" && entry.id !== S.journalAction) return false;
      if (S.journalResult === "ok" && !entry.ok) return false;
      if (S.journalResult === "error" && entry.ok) return false;
      return true;
    })
    .sort((x, y) => parseTs(y.ts) - parseTs(x.ts));
}

function journalRowHtml(entry) {
  const a = (S.config.actions || {})[entry.id] || {};
  const name = actionDisplayName(entry.id, a);
  const type = a.type || "—";
  const err = entry.error
    ? `<span class="error-text" title="${esc(entry.error)}">${esc(entry.error)}</span>`
    : (entry.stdout ? `<span class="stdout-text" title="${esc(entry.stdout)}">${esc(entry.stdout)}</span>` : `<span class="muted small">—</span>`);
  return `<tr>
    <td data-label="Время" class="small muted nowrap">${esc(fmtDateTime(entry.ts))}</td>
    <td data-label="Действие" class="j-action"><strong>${esc(name)}</strong><br><span class="id-chip">${esc(entry.id)}</span></td>
    <td data-label="Тип"><span class="badge type-badge">${esc(type)}</span></td>
    <td data-label="Результат" class="j-result">${auditResultBadge(entry)}<div class="result-meta"><span>${esc(triggerLabel(entry.trigger))}</span>${entry.value ? `<span class="nowrap" title="${esc(entry.value)}">значение: ${esc(entry.value)}</span>` : ""}</div></td>
    <td data-label="Ошибка / вывод" class="j-error">${err}</td>
    <td data-label="Длительность" class="small nowrap">${esc(fmtMs(entry.ms))}</td>
  </tr>`;
}

function renderButtons() {
  const rows = actionViewState();
  const total = rows.length;
  const visible = filteredActions(rows);
  const types = Array.from(new Set(rows.map(r => r.type))).sort();
  const filtersActive = !!(S.actionQuery.trim() || S.actionType !== "all" || S.actionStatus !== "all");
  const dir = (S.actionSort && S.actionSort.dir) === -1 ? -1 : 1;

  const typeOptions = [`<option value="all">Все типы</option>`].concat(
    types.map(t => `<option value="${esc(t)}" ${S.actionType === t ? "selected" : ""}>${esc(t)}</option>`)
  ).join("");
  const statusOptions = [["all", "Все статусы"], ["on", "Включённые"], ["off", "Выключенные"]]
    .map(([v, label]) => `<option value="${v}" ${S.actionStatus === v ? "selected" : ""}>${label}</option>`).join("");
  const sortKey = (S.actionSort && S.actionSort.key) || "name";
  const sortOptions = [["name", "По названию"], ["id", "По ID"], ["type", "По типу"], ["recent", "По последнему запуску"]]
    .map(([v, label]) => `<option value="${v}" ${sortKey === v ? "selected" : ""}>${label}</option>`).join("");

  const cards = total
    ? rows.map(actionCardHtml).join("")
    : `<div class="card"><div class="empty">${icon("mouse-pointer-click")}<span>Действия не настроены. Добавьте их в конфигурации JSON на вкладке «Настройки».</span></div></div>`;

  const tableRows = visible.length
    ? visible.map(actionRowHtml).join("")
    : `<tr><td colspan="8" class="cell-empty"><div class="empty">${icon("search")}<span>${total ? "Ничего не найдено. Измените запрос или сбросьте фильтры." : "Действия не настроены"}</span>${total && filtersActive ? `<button class="btn small" type="button" data-act="reset-action-filters">${icon("x")}<span>Сбросить фильтры</span></button>` : ""}</div></td></tr>`;

  const allAudit = S.audit || [];
  const allIds = Array.from(new Set(allAudit.map(e => e && e.id).filter(Boolean))).sort();
  const journalActionOptions = [`<option value="all">Все действия</option>`].concat(
    allIds.map(id => `<option value="${esc(id)}" ${S.journalAction === id ? "selected" : ""}>${esc(actionDisplayName(id))}</option>`)
  ).join("");
  const journalResultOptions = [["all", "Все результаты"], ["ok", "Успешные"], ["error", "С ошибкой"]]
    .map(([v, label]) => `<option value="${v}" ${S.journalResult === v ? "selected" : ""}>${label}</option>`).join("");

  const visibleAudit = filteredJournal();
  const clearedCount = allAudit.filter(e => e && S.auditHidden.has(auditKey(e))).length;
  let journalEmpty = "Действия ещё не запускались";
  if (allAudit.length) {
    journalEmpty = clearedCount >= allAudit.length
      ? "Все записи скрыты кнопкой «Очистить» (в хранилище они сохранены)"
      : "Записей по выбранным фильтрам нет";
  }
  const journalRows = visibleAudit.length
    ? visibleAudit.map(journalRowHtml).join("")
    : `<tr><td colspan="6" class="cell-empty"><div class="empty">${icon("clock")}<span>${journalEmpty}</span></div></td></tr>`;

  const journalNote = `В хранилище: ${allAudit.length}` +
    (clearedCount ? ` · скрыто пользователем: ${clearedCount}` : "") +
    ((S.journalAction !== "all" || S.journalResult !== "all") ? ` · по фильтру: ${visibleAudit.length}` : "");

  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Действия</h2>
      <p class="page-sub">Кнопки и действия из конфигурации: запуск вручную, команды, результаты и журнал выполнения.</p>
    </div>
    <div class="page-actions">
      <button class="btn" type="button" data-act="reload-buttons">${icon("rotate-cw")}<span>Обновить</span></button>
    </div>
  </header>

  <section class="section">
    <div class="section-head">
      <h3>${icon("mouse-pointer-click")}<span>Карточки действий</span><span class="badge">${total}</span></h3>
      <span class="section-note">Запуск, команда и последний результат</span>
    </div>
    <div class="action-cards">${cards}</div>
  </section>

  <div class="card flush actions-table-card">
    <div class="card-head">
      <h3>${icon("list")}<span>Все действия</span><span class="badge">${visible.length} из ${total}</span></h3>
    </div>
    <div class="filters-bar">
      <label class="search-wrap">${icon("search")}<input class="search" type="search" id="action-search" placeholder="Поиск по ID или названию…" aria-label="Поиск действий" autocomplete="off" value="${esc(S.actionQuery)}"></label>
      <label class="select-wrap"><span>Тип</span><select id="action-type" aria-label="Фильтр по типу">${typeOptions}</select></label>
      <label class="select-wrap"><span>Статус</span><select id="action-status" aria-label="Фильтр по статусу">${statusOptions}</select></label>
      <label class="select-wrap"><span>Сортировка</span><select id="action-sort" aria-label="Сортировка">${sortOptions}</select></label>
      <button class="btn small icon-only" type="button" data-act="sort-actions" title="Направление: ${dir === 1 ? "по возрастанию" : "по убыванию"}" aria-label="Изменить направление сортировки">${icon("arrow-up-down")}</button>
      ${filtersActive ? `<button class="btn small" type="button" data-act="reset-action-filters">${icon("x")}<span>Сбросить</span></button>` : ""}
    </div>
    <div class="table-wrap actions-table-wrap">
      <table class="actions-table">
        <thead><tr>
          <th class="col-id">ID</th><th class="col-name">Название</th><th class="col-type">Тип</th><th class="col-desc">Описание</th><th class="col-status">Статус</th><th class="col-last">Последний запуск</th><th class="col-result">Результат</th><th class="col-actions">Управление</th>
        </tr></thead>
        <tbody>${tableRows}</tbody>
      </table>
    </div>
  </div>

  <div class="card flush journal-card">
    <div class="card-head">
      <h3>${icon("clock")}<span>Журнал выполнения</span><span class="badge">${visibleAudit.length}</span></h3>
      <div class="row">
        <button class="btn small" type="button" data-act="reload-audit">${icon("refresh-cw")}<span>Обновить</span></button>
        <button class="btn small" type="button" data-act="clear-audit" ${visibleAudit.length ? "" : "disabled"}>${icon("trash-2")}<span>Очистить</span></button>
      </div>
    </div>
    <div class="filters-bar journal-filters">
      <label class="select-wrap"><span>Действие</span><select id="journal-action" aria-label="Фильтр журнала по действию">${journalActionOptions}</select></label>
      <label class="select-wrap"><span>Результат</span><select id="journal-result" aria-label="Фильтр журнала по результату">${journalResultOptions}</select></label>
      <span class="journal-note small muted">${esc(journalNote)}</span>
    </div>
    <div class="table-wrap journal-table-wrap">
      <table class="journal-table">
        <thead><tr><th>Время</th><th>Действие</th><th>Тип</th><th>Результат</th><th>Ошибка / вывод</th><th>Длительность</th></tr></thead>
        <tbody>${journalRows}</tbody>
      </table>
    </div>
  </div>`;
}

/* ------------------------------------------------------- action modal --- */

function actionDetailsHtml(id, a) {
  const btn = actionButtonFor(id);
  const name = actionDisplayName(id, a);
  const enabled = a.enabled !== false;
  const dangerous = isDangerousAction(id, a);
  const running = S.running.has(id);
  const last = auditByAction()[id] || null;
  const blocks = commandBlocksFor(a);
  const type = a.type || "?";
  const desc = describeAction(a);
  let lastHtml = `<span class="muted small">Действие ещё не запускалось</span>`;
  if (last) {
    lastHtml = `<div class="last-result ${last.ok ? "is-ok" : "is-bad"}">
      <div class="last-result-head">
        <strong>${esc(fmtDateTime(last.ts))}</strong>
        <span>${esc(triggerLabel(last.trigger))}</span>
        <span>${esc(fmtMs(last.ms))}</span>
        ${auditResultBadge(last)}
      </div>
      ${last.error ? `<pre class="last-output is-error">${esc(last.error)}</pre>` : ""}
      ${last.stdout ? `<pre class="last-output">${esc(last.stdout)}</pre>` : ""}
      ${last.value ? `<div class="muted small">Значение: <code>${esc(last.value)}</code></div>` : ""}
    </div>`;
  }
  const runBtn = running
    ? `<button class="btn primary" type="button" disabled>${icon("rotate-cw", "spin")}<span>Выполняется…</span></button>`
    : `<button class="btn ${dangerous ? "danger" : "primary"}" type="button" data-act="run" data-id="${esc(id)}" ${!enabled || a.cliOnly ? "disabled" : ""}>${icon(dangerous ? "zap" : "play")}<span>Запустить</span></button>`;
  return `<div class="modal-backdrop" data-act="modal-close"></div>
  <div class="modal-dialog" role="dialog" aria-modal="true" aria-labelledby="action-modal-title">
    <div class="modal-head">
      <div class="modal-title-wrap">
        <span class="action-icon">${icon(actionTypeIcon(type))}</span>
        <div><h3 id="action-modal-title">${esc(name)}</h3><span class="id-chip">${esc(id)}</span></div>
      </div>
      <button class="btn small icon-only" type="button" data-act="modal-close" title="Закрыть" aria-label="Закрыть">${icon("x")}</button>
    </div>
    <div class="modal-body">
      <div class="detail-badges">
        <span class="badge type-badge">${icon(actionTypeIcon(type))}<span>${esc(type)}</span></span>
        ${enabled ? `<span class="badge ok">активно</span>` : `<span class="badge">выключено</span>`}
        ${dangerous ? `<span class="badge bad">${icon("triangle-alert")}<span>опасно</span></span>` : ""}
        ${a.cliOnly ? `<span class="badge warn">только CLI</span>` : ""}
        ${btn ? `<span class="badge accent">кнопка: ${esc(btn.name || btn.id)}</span>` : ""}
      </div>
      <p class="detail-desc">${esc(desc || "Описание не задано")}</p>
      <dl class="kv detail-kv">
        <dt>ID</dt><dd><span class="id-chip">${esc(id)}</span></dd>
        <dt>Тип</dt><dd>${esc(type)}</dd>
        <dt>Статус</dt><dd>${enabled ? "включено" : "выключено"}${a.cliOnly ? " · только CLI" : ""}</dd>
        <dt>Таймаут</dt><dd>${a.timeoutMs ? esc(fmtMs(a.timeoutMs)) : "по умолчанию"}</dd>
        ${btn ? `<dt>Кнопка</dt><dd>${esc(btn.name || btn.id)} <span class="id-chip">${esc(btn.id)}</span>${btn.confirm ? " · с подтверждением" : ""}${btn.color ? " · цвет: " + esc(btn.color) : ""}</dd>` : ""}
        ${a.type === "sequence" ? `<dt>Шагов</dt><dd>${(a.steps || []).length}</dd>` : ""}
      </dl>
      <div class="modal-section">
        <h4 class="modal-section-title">Последний запуск</h4>
        ${lastHtml}
      </div>
      ${blocks.length ? `<div class="modal-section"><h4 class="modal-section-title">Команды</h4>${cmdBlocksHtml(blocks)}</div>` : ""}
      <details class="disclosure">
        <summary>${icon("chevron-down")}<span>JSON действия</span></summary>
        <div class="disclosure-body"><pre class="json">${esc(pretty(a))}</pre></div>
      </details>
    </div>
    <div class="modal-foot">
      ${runBtn}
      <button class="btn" type="button" data-act="action-edit" data-id="${esc(id)}">${icon("pencil")}<span>Изменить</span></button>
      <button class="btn" type="button" data-act="modal-close">Закрыть</button>
    </div>
  </div>`;
}

function actionEditHtml(id, a) {
  const btn = actionButtonFor(id);
  const name = actionDisplayName(id, a);
  const type = a.type || "?";
  const enabled = a.enabled !== false;
  const head = `<div class="modal-head">
    <div class="modal-title-wrap">
      <span class="action-icon">${icon(actionTypeIcon(type))}</span>
      <div><h3 id="action-modal-title">Изменить: ${esc(name)}</h3><span class="id-chip">${esc(id)}</span></div>
    </div>
    <button class="btn small icon-only" type="button" data-act="modal-close" title="Закрыть" aria-label="Закрыть">${icon("x")}</button>
  </div>`;

  if (type === "sequence") {
    return `<div class="modal-backdrop" data-act="modal-close"></div>
    <div class="modal-dialog" role="dialog" aria-modal="true" aria-labelledby="action-modal-title">
      ${head}
      <div class="modal-body">
        <p class="detail-desc">Последовательности шагов редактируются в полной конфигурации JSON, чтобы не потерять параметры шагов.</p>
        <p class="form-hint">Откройте «Настройки» → «Конфигурация JSON» → «Показать редактор» и измените объект <code>actions.${esc(id)}</code>.</p>
      </div>
      <div class="modal-foot">
        <button class="btn primary" type="button" data-act="goto-settings">${icon("settings")}<span>Открыть настройки</span></button>
        <button class="btn" type="button" data-act="action-details" data-id="${esc(id)}">Назад</button>
      </div>
    </div>`;
  }

  let typeFields = "";
  if (type === "shell") {
    const argv = Array.isArray(a.command);
    const value = argv ? JSON.stringify(a.command, null, 2) : String(a.command || "");
    typeFields = `<label class="field field-full"><span>${argv ? "Аргументы команды (JSON-массив)" : "Команда shell"}</span>
      <textarea name="command" rows="${argv ? 4 : 5}" spellcheck="false">${esc(value)}</textarea></label>
      <p class="form-hint">${argv
        ? "Команда запускается напрямую без shell — каждый элемент массива это отдельный аргумент."
        : "Команда выполняется через shell роутера. Шаблоны {{value}} и {{params.x}} подставляются при запуске."}</p>`;
  } else if (type === "http") {
    const method = String(a.method || "GET").toUpperCase();
    const methods = ["GET", "POST", "PUT", "PATCH", "DELETE"].concat(["GET", "POST", "PUT", "PATCH", "DELETE"].indexOf(method) >= 0 ? [] : [method]);
    typeFields = `<div class="form-grid">
      <label class="field"><span>Метод</span><select name="method">${methods.map(m => `<option value="${esc(m)}" ${m === method ? "selected" : ""}>${esc(m)}</option>`).join("")}</select></label>
      <label class="field"><span>URL</span><input type="text" name="url" value="${esc(a.url || "")}" placeholder="http://…" spellcheck="false"></label>
      <label class="field field-full"><span>Заголовки (JSON-объект)</span><textarea name="headers" rows="3" spellcheck="false">${esc(a.headers && Object.keys(a.headers).length ? pretty(a.headers) : "")}</textarea></label>
      <label class="field field-full"><span>Тело запроса (JSON)</span><textarea name="body" rows="4" spellcheck="false">${esc(a.body !== undefined && a.body !== null ? (typeof a.body === "string" ? a.body : pretty(a.body)) : "")}</textarea></label>
    </div>
    <p class="form-hint">Пустые заголовки и тело не отправляются. Шаблоны {{value}} и {{params.x}} поддерживаются в URL и теле.</p>`;
  } else if (type === "ubus") {
    typeFields = `<label class="field"><span>Метод ubus</span><input type="text" name="method" value="${esc(a.method || "")}" spellcheck="false"></label>
      <label class="field"><span>Аргументы (JSON)</span><textarea name="args" rows="4" spellcheck="false">${esc(a.args !== undefined && a.args !== null ? (typeof a.args === "string" ? a.args : pretty(a.args)) : "")}</textarea></label>
      <p class="form-hint">Необязательные аргументы вызова ubus в формате JSON.</p>`;
  } else if (type === "rci") {
    typeFields = `<label class="field"><span>Путь RCI</span><input type="text" name="path" value="${esc(a.path || "")}" spellcheck="false"></label>
      <label class="field"><span>Тело запроса (JSON)</span><textarea name="body" rows="4" spellcheck="false">${esc(a.body !== undefined && a.body !== null ? (typeof a.body === "string" ? a.body : pretty(a.body)) : "")}</textarea></label>`;
  } else {
    typeFields = `<p class="form-hint">Для типа «${esc(type)}» специализированных полей нет — доступны только общие параметры.</p>`;
  }

  let btnFields = "";
  if (btn) {
    const color = btn.color || "accent";
    btnFields = `<div class="form-section">
      <div class="form-section-head">${icon("mouse-pointer-click")}<span>Связанная кнопка</span><span class="id-chip">${esc(btn.id)}</span></div>
      <div class="form-grid">
        <label class="field"><span>Название кнопки</span><input type="text" name="buttonName" value="${esc(btn.name || "")}" maxlength="80"></label>
        <label class="field"><span>Цвет кнопки</span><select name="buttonColor">
          ${["accent", "danger", "success", "muted"].map(c => `<option value="${c}" ${color === c ? "selected" : ""}>${c}</option>`).join("")}
        </select></label>
      </div>
      <label class="check"><input type="checkbox" name="buttonConfirm" ${btn.confirm ? "checked" : ""}><span>Спрашивать подтверждение перед запуском</span></label>
      <p class="form-hint">Кнопка связывает действие с панелью и экспозицией в Matter.</p>
    </div>`;
  }

  return `<div class="modal-backdrop" data-act="modal-close"></div>
  <div class="modal-dialog" role="dialog" aria-modal="true" aria-labelledby="action-modal-title">
    ${head}
    <form data-form="action-edit" data-id="${esc(id)}" data-type="${esc(type)}" data-argv="${Array.isArray(a.command) ? "1" : "0"}" autocomplete="off" novalidate>
      <div class="modal-form-body">
        <div class="form-section">
          <div class="form-section-head">${icon("sliders-horizontal")}<span>Параметры действия</span></div>
          <div class="form-grid">
            <label class="check"><input type="checkbox" name="enabled" ${enabled ? "checked" : ""}><span>Действие включено</span></label>
            <label class="check"><input type="checkbox" name="cliOnly" ${a.cliOnly ? "checked" : ""}><span>Только для CLI</span></label>
            <label class="field field-full"><span>Таймаут, мс (0 — по умолчанию)</span><input type="number" name="timeoutMs" min="0" max="600000" step="100" value="${esc(a.timeoutMs || 0)}"></label>
          </div>
        </div>
        <div class="form-section">
          <div class="form-section-head">${icon(actionTypeIcon(type))}<span>${esc(type)}</span></div>
          ${typeFields}
        </div>
        ${btnFields}
        <div id="action-edit-errors" class="form-errors" hidden></div>
      </div>
      <div class="modal-foot">
        <button class="btn primary" type="submit">${icon("save")}<span>Сохранить</span></button>
        <button class="btn" type="button" data-act="action-details" data-id="${esc(id)}">Отмена</button>
      </div>
    </form>
  </div>`;
}

function renderModal() {
  const box = $("#action-modal");
  if (!box) return;
  if (!S.modal) {
    box.hidden = true;
    box.innerHTML = "";
    document.body.classList.remove("modal-open");
    return;
  }
  const id = S.modal.id;
  const a = ((S.config && S.config.actions) || {})[id];
  if (!a) {
    S.modal = null;
    box.hidden = true;
    box.innerHTML = "";
    document.body.classList.remove("modal-open");
    return;
  }
  box.hidden = false;
  document.body.classList.add("modal-open");
  box.innerHTML = S.modal.mode === "edit" ? actionEditHtml(id, a) : actionDetailsHtml(id, a);
}

function openModal(mode, id) {
  S.modal = { mode, id };
  renderModal();
  setTimeout(() => {
    let target = null;
    if (mode === "edit") {
      target = $("#action-modal .modal-form-body textarea, #action-modal .modal-form-body input[type=text], #action-modal .modal-form-body input[type=number]");
    } else {
      target = $("#action-modal .modal-head [data-act=modal-close]");
    }
    if (target) {
      try { target.focus({ preventScroll: true }); } catch (e) {}
    }
  }, 30);
}

function closeModal() {
  if (!S.modal) return;
  S.modal = null;
  renderModal();
}

function showModalErrors(list) {
  const box = $("#action-edit-errors");
  if (!box) return;
  const items = (list || []).filter(Boolean);
  box.hidden = !items.length;
  box.innerHTML = items.length
    ? `${icon("triangle-alert")}<div><strong>Не удалось сохранить</strong><ul>${items.map(m => `<li>${esc(m)}</li>`).join("")}</ul></div>`
    : "";
  if (items.length && box.scrollIntoView) box.scrollIntoView({ block: "nearest" });
}

function parseJsonField(raw, label, errors) {
  const text = String(raw || "").trim();
  if (!text) return { ok: true, empty: true };
  try {
    return { ok: true, value: JSON.parse(text) };
  } catch (e) {
    errors.push(label + ": некорректный JSON — " + e.message);
    return { ok: false };
  }
}

async function onModalSubmit(ev) {
  const form = ev.target.closest('form[data-form="action-edit"]');
  if (!form) return;
  ev.preventDefault();
  await submitActionEdit(form);
}

async function submitActionEdit(form) {
  const id = form.dataset.id;
  const type = form.dataset.type;
  const orig = ((S.config && S.config.actions) || {})[id];
  if (!orig) { toast("Действие не найдено", "bad"); return; }
  const errors = [];
  const doc = JSON.parse(JSON.stringify(S.config || {}));
  doc.actions = doc.actions || {};
  const a = doc.actions[id];
  const btn = actionButtonFor(id);

  a.enabled = !!(form.elements.enabled && form.elements.enabled.checked);
  if (form.elements.cliOnly && form.elements.cliOnly.checked) a.cliOnly = true; else delete a.cliOnly;
  const timeout = Math.floor(Number(form.elements.timeoutMs && form.elements.timeoutMs.value) || 0);
  if (timeout > 0) a.timeoutMs = timeout; else delete a.timeoutMs;

  if (type === "shell") {
    const raw = String(form.elements.command ? form.elements.command.value : "").trim();
    if (!raw) errors.push("Команда не может быть пустой.");
    if (form.dataset.argv === "1") {
      if (raw) {
        try {
          const arr = JSON.parse(raw);
          if (!Array.isArray(arr) || !arr.length || arr.some(x => typeof x !== "string" || !x.trim())) {
            errors.push("Аргументы команды: нужен JSON-массив непустых строк.");
          } else {
            a.command = arr;
          }
        } catch (e) {
          errors.push("Аргументы команды: некорректный JSON — " + e.message);
        }
      }
    } else if (raw) {
      a.command = raw;
    }
  } else if (type === "http") {
    const method = String(form.elements.method.value || "GET").toUpperCase();
    const url = String(form.elements.url.value || "").trim();
    if (!url) errors.push("URL обязателен.");
    else if (!/^https?:\/\//i.test(url) && !/^\{\{/.test(url)) errors.push("URL должен начинаться с http:// или https://.");
    a.method = method;
    a.url = url;
    const headersRes = parseJsonField(form.elements.headers.value, "Заголовки", errors);
    if (headersRes.ok) {
      if (headersRes.empty) {
        delete a.headers;
      } else if (!headersRes.value || typeof headersRes.value !== "object" || Array.isArray(headersRes.value)) {
        errors.push("Заголовки: нужен JSON-объект вида {\"Header\": \"value\"}.");
      } else {
        const headers = {};
        for (const k of Object.keys(headersRes.value)) headers[k] = String(headersRes.value[k]);
        a.headers = headers;
      }
    }
    const bodyRes = parseJsonField(form.elements.body.value, "Тело запроса", errors);
    if (bodyRes.ok) {
      if (bodyRes.empty) delete a.body; else a.body = bodyRes.value;
    }
  } else if (type === "ubus") {
    const method = String(form.elements.method.value || "").trim();
    if (!method) errors.push("Метод ubus обязателен.");
    a.method = method;
    const argsRes = parseJsonField(form.elements.args.value, "Аргументы", errors);
    if (argsRes.ok) { if (argsRes.empty) delete a.args; else a.args = argsRes.value; }
  } else if (type === "rci") {
    const path = String(form.elements.path.value || "").trim();
    if (!path) errors.push("Путь RCI обязателен.");
    a.path = path;
    const bodyRes = parseJsonField(form.elements.body.value, "Тело запроса", errors);
    if (bodyRes.ok) { if (bodyRes.empty) delete a.body; else a.body = bodyRes.value; }
  }

  if (btn) {
    const idx = (doc.buttons || []).findIndex(b => b && b.id === btn.id);
    if (idx >= 0) {
      const b = doc.buttons[idx];
      const bname = String(form.elements.buttonName.value || "").trim();
      if (!bname) errors.push("Название кнопки не может быть пустым.");
      b.name = bname || b.id;
      b.color = form.elements.buttonColor.value;
      if (form.elements.buttonConfirm.checked) b.confirm = true; else delete b.confirm;
    }
  }

  if (errors.length) {
    showModalErrors(errors);
    return;
  }

  const submit = form.querySelector('button[type="submit"]');
  if (submit) submit.disabled = true;
  try {
    await api("/api/config", { method: "PUT", body: doc });
    const d = await api("/api/config");
    S.config = d.config || {};
    S.configPath = d.configPath || S.configPath;
    S.warnings = d.warnings || [];
    S.modal = { mode: "details", id };
    render();
    renderModal();
    toast("Действие «" + actionDisplayName(id) + "» сохранено", "ok");
  } catch (e) {
    showModalErrors((e.data && e.data.details) || [e.message || "Не удалось сохранить"]);
    toast("Не сохранено: " + e.message, "bad");
    if (submit) submit.disabled = false;
  }
}

/* ------------------------------------------------------- action running --- */

async function loadAudit(notify) {
  try {
    const d = await api("/api/audit");
    S.audit = dedupeAudit(d.audit || []);
    if (notify) {
      toast("Журнал обновлён", "ok");
      render();
    }
    return true;
  } catch (e) {
    if (notify) toast("Не удалось обновить журнал: " + e.message, "bad");
    return false;
  }
}

async function runAction(id) {
  const actions = (S.config && S.config.actions) || {};
  const a = actions[id];
  if (!a) {
    toast("Действие «" + id + "» не найдено в конфигурации", "bad");
    return;
  }
  const name = actionDisplayName(id, a);
  if (a.enabled === false) {
    toast("Действие «" + name + "» выключено", "bad");
    return;
  }
  if (a.cliOnly) {
    toast("Действие «" + name + "» доступно только из CLI", "bad");
    return;
  }
  if (S.running.has(id)) {
    toast("Действие «" + name + "» уже выполняется");
    return;
  }
  if (isDangerousAction(id, a)) {
    const target = describeAction(a);
    const ok = confirm("Выполнить опасное действие «" + name + "»?\n\n" + (target || id) + "\n\nПодтвердите запуск.");
    if (!ok) return;
  }
  S.running.add(id);
  render({ keepFocus: true });
  const started = Date.now();
  try {
    const res = await api("/api/actions/" + encodeURIComponent(id), { method: "POST", body: {} });
    const ms = (res && res.ms) || (Date.now() - started);
    if (res && res.ok) {
      toast("«" + name + "» выполнено за " + fmtMs(ms), "ok");
    } else {
      toast("«" + name + "»: " + friendlyActionError(null, id, res), "bad");
    }
  } catch (e) {
    toast("«" + name + "»: " + friendlyActionError(e, id), "bad");
  } finally {
    S.running.delete(id);
    try {
      const d = await api("/api/audit");
      S.audit = dedupeAudit(d.audit || []);
    } catch (e) {}
    render({ keepFocus: true });
  }
}

/* -------------------------------------------------------------- filters */

function conditionText(c) {
  if (!c) return "—";
  if (c.all && c.all.length) return c.all.map(conditionText).join(" И ");
  if (c.any && c.any.length) return c.any.map(conditionText).join(" ИЛИ ");
  const op = c.op || "eq";
  const value = c.valueFrom ? "{" + c.valueFrom + "}" : fmtValue(c.value);
  const opText = { eq: "=", ne: "≠", gt: ">", gte: "≥", lt: "<", lte: "≤", contains: "содержит", regex: "~", exists: "существует", changed: "изменилось" }[op] || op;
  return (c.topic || "?") + " " + opText + (op === "exists" || op === "changed" ? "" : " " + value);
}

function renderFilters() {
  const filters = S.config.filters || [];
  const list = filters.map(f => {
    const enabled = f.enabled !== false;
    return `<div class="tile">
      <div class="meta">
        <strong>${esc(f.name || f.id)} ${enabled ? "" : `<span class="badge">выкл</span>`}</strong>
        <span>${esc(conditionText(f.when))}</span>
        <span class="small">${f.forMs ? "удержание " + f.forMs + " мс · " : ""}${f.cooldownMs ? "пауза " + f.cooldownMs + " мс · " : ""}шагов: ${(f.do || []).length}</span>
      </div>
      <span class="badge accent">${esc(f.id)}</span>
    </div>`;
  }).join("") || `<div class="empty">Фильтры не настроены</div>`;

  const triggers = (S.triggers || []).map(tr => {
    const steps = (tr.steps || []).map(s => {
      if (s.set) return `<span class="badge">set ${esc(s.set)}</span>`;
      if (s.action) return `<span class="badge ${s.ok ? "ok" : "bad"}">${esc(s.action)}</span>`;
      if (s.http) return `<span class="badge ${s.ok ? "ok" : "bad"}">http ${esc(s.code || "")}</span>`;
      return "";
    }).join(" ");
    return `<div class="tile">
      <div class="meta"><strong>${esc(tr.name || tr.id)}</strong>
        <span>${esc(tr.topic || "")} = ${esc(fmtValue(tr.value))} · ${esc(tr.ts ? new Date(tr.ts).toLocaleString("ru-RU") : "")}</span>
        <span class="small">${steps}</span></div>
      <span class="badge warn">сработал</span>
    </div>`;
  }).join("") || `<div class="empty">Срабатываний ещё не было</div>`;

  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Фильтры</h2>
      <p class="page-sub">Правила реагируют на изменения тем: удержание, пауза, последовательность действий.</p>
    </div>
    <div class="page-actions">
      <button class="btn small" type="button" data-act="reload-state">${icon("rotate-cw")}<span>Обновить</span></button>
    </div>
  </header>
  <div class="grid cols-2">
    <div class="card"><div class="card-head"><h3>${icon("sliders-horizontal")}<span>Правила</span><span class="badge">${filters.length}</span></h3></div><div class="tile-list">${list}</div></div>
    <div class="card"><div class="card-head"><h3>${icon("zap")}<span>Срабатывания</span></h3></div><div class="tile-list">${triggers}</div></div>
  </div>`;
}

/* --------------------------------------------------------------- matter */

function matterStateLabel(raw, enabled) {
  const labels = {
    running: "работает",
    starting: "запускается",
    stopped: "остановлен",
    error: "ошибка",
    disabled: "выключен",
    unknown: "неизвестно"
  };
  if (!raw) return enabled ? labels.unknown : labels.disabled;
  return labels[raw] || raw;
}

function matterPairingInfo() {
  const m = S.matter || {};
  const loaded = !!(S.matter && Object.keys(m).length);
  const st = m.status || {};
  const sidecar = st.sidecar || {};
  const codes = sidecar.pairingCodes || {};
  const enabled = loaded ? m.enabled !== false : true;
  let state = st.state || "";
  if (!loaded) state = "unknown";
  else if (!enabled) state = "disabled";
  else if (!state) state = sidecar.state || "unknown";
  return {
    m, loaded, st, sidecar, codes, enabled, state,
    manual: codes.manualPairingCode || "",
    qr: codes.qrPairingCode || "",
    commissioned: !!sidecar.commissioned
  };
}

function matterStateBadge(info) {
  if (!info.loaded || !info.enabled) return "";
  if (info.state === "running") return "ok";
  if (info.state === "error") return "bad";
  return "warn";
}

function matterQRHtml(info) {
  if (!info.qr) {
    let text = "QR-код появится, когда мост запустится и сгенерирует код сопряжения.";
    if (!info.loaded) text = "Загрузка состояния Matter…";
    else if (!info.enabled) text = "Matter выключен в конфигурации.";
    else if (info.state === "running") text = "Код сопряжения недоступен — откройте окно сопряжения.";
    return `<div class="qr-empty"><div class="empty">${icon("qr-code")}<span>${esc(text)}</span></div></div>`;
  }
  const cached = S.matterQR;
  if (cached && cached.code === info.qr) {
    if (cached.data) {
      return `<div class="qr-wrap"><img alt="Matter QR-код сопряжения" src="${esc(cached.data)}" width="512" height="512"></div>`;
    }
    if (cached.error) {
      return `<div class="qr-empty"><div class="empty">${icon("qr-code")}<span>Не удалось загрузить QR-код. Обновите страницу.</span></div></div>`;
    }
  }
  return `<div class="qr-empty"><div class="empty">${icon("qr-code")}<span>QR-код загружается…</span></div></div>`;
}

function pairingCodeDisplay(code) {
  const raw = String(code || "");
  if (/^\d{11}$/.test(raw)) return raw.slice(0, 4) + "-" + raw.slice(4, 7) + "-" + raw.slice(7);
  return raw;
}

function matterPairingCodeHtml(code) {
  if (!code) return `<div class="pairing-empty muted small">Код сопряжения пока недоступен</div>`;
  return `<div class="pairing-code-row">
    <code class="pairing-code" tabindex="0" title="Ручной код сопряжения">${esc(pairingCodeDisplay(code))}</code>
    <button class="btn small pairing-copy" type="button" data-act="copy-pairing" data-copy="${esc(code)}" title="Скопировать код сопряжения" aria-label="Скопировать код сопряжения">${icon("copy")}<span>Скопировать</span></button>
  </div>`;
}

function ensureMatterQR() {
  const info = matterPairingInfo();
  const code = info.qr;
  if (!code) {
    S.matterQR = null;
    return;
  }
  if (S.matterQR && S.matterQR.code === code && S.matterQR.data) return;
  if (S.matterQR && S.matterQR.loading === code) return;
  S.matterQR = { code: "", loading: code, data: "" };
  (async () => {
    try {
      const headers = { "X-Requested-With": "router-matter" };
      const authToken = storedAuthToken();
      if (authToken) headers["X-Auth-Token"] = authToken;
      const res = await fetch("/api/matter/qr.svg", { credentials: "same-origin", headers });
      if (!res.ok) throw new Error("HTTP " + res.status);
      const svg = await res.text();
      if (!/^\s*<svg[\s>]/i.test(svg)) throw new Error("некорректный SVG");
      const data = "data:image/svg+xml;charset=utf-8," + encodeURIComponent(svg);
      if (S.matterQR && S.matterQR.loading === code) S.matterQR = { code, data };
    } catch (e) {
      if (S.matterQR && S.matterQR.loading === code) S.matterQR = { code, data: "", error: true };
    }
    if (S.tab === "dashboard" || (S.tab === "integrations" && currentSub() === "matter-bridge")) requestRender();
  })();
}

function renderDashboardPairing() {
  const info = matterPairingInfo();
  const stateLabel = !info.loaded ? "проверка…" : matterStateLabel(info.state, info.enabled);
  const badges = `<span class="badge ${matterStateBadge(info)}">Matter: ${esc(stateLabel)}</span>${info.commissioned ? `<span class="badge ok">сопряжён</span>` : ""}`;
  const head = `<div class="dash-pairing-head">
      <div class="dash-pairing-title">
        <span class="dash-pairing-icon">${icon("qr-code")}</span>
        <div>
          <h3>Подключение к Matter</h3>
          <p class="dash-pairing-sub">Apple Home · Google Home · Alexa</p>
        </div>
      </div>
      <div class="dash-pairing-badges">${badges}</div>
    </div>`;
  const actions = primary => `<div class="dash-pairing-actions">
      ${primary || ""}
      <button class="btn small" type="button" data-act="open-matter">${icon("sliders-horizontal")}<span>Настройки моста</span></button>
    </div>`;

  if (info.loaded && !info.enabled) {
    return `<section class="card dash-pairing dash-pairing-simple">
      ${head}
      <p class="dash-pairing-lead">Matter-мост выключен в конфигурации. Включите <code>matter.enabled</code> и перезапустите демон, чтобы появился код сопряжения.</p>
      ${actions("")}
    </section>`;
  }
  if (info.loaded && (info.state === "error" || info.state === "stopped")) {
    const err = info.st.lastError || "";
    const text = info.state === "stopped"
      ? "Matter-мост остановлен." + (err ? " " + err : "")
      : "Matter-мост не запустился: " + (err || "ошибка sidecar");
    return `<section class="card dash-pairing dash-pairing-simple">
      ${head}
      <p class="dash-pairing-lead">${esc(text)}</p>
      ${actions(`<button class="btn small primary" type="button" data-act="matter-restart">${icon("refresh-cw")}<span>Перезапустить мост</span></button>`)}
    </section>`;
  }

  const running = info.loaded && info.enabled && info.state === "running";
  const qr = matterQRHtml(info);
  const code = info.manual
    ? `<code class="pairing-code dash-pairing-code" tabindex="0" title="Ручной код сопряжения">${esc(pairingCodeDisplay(info.manual))}</code>`
    : `<div class="pairing-empty muted small">${!info.loaded ? "Загрузка кода сопряжения…" : (running ? "Код ещё не сформирован — откройте окно сопряжения." : "Код появится, когда мост запустится.")}</div>`;
  const copyBtn = info.manual
    ? `<button class="btn small ghost dash-pairing-copy" type="button" data-act="copy-pairing" data-copy="${esc(info.manual)}" title="Скопировать код сопряжения" aria-label="Скопировать код сопряжения">${icon("copy")}<span>Копировать</span></button>`
    : "";
  const lead = !info.loaded
    ? `Проверяем состояние Matter…`
    : info.state === "starting"
      ? `Matter-мост запускается. Код сопряжения появится автоматически, как только sidecar будет готов.`
      : `Matter-мост ещё не готов. Код сопряжения появится автоматически, когда мост запустится.`;
  const intro = running
    ? `<ol class="dash-pairing-steps">
        <li><span class="dash-pairing-step-n">1</span><span>Откройте приложение <strong>Matter</strong> (Apple Home, Google Home или Alexa)</span></li>
        <li><span class="dash-pairing-step-n">2</span><span>Выберите «Добавить устройство»</span></li>
        <li><span class="dash-pairing-step-n">3</span><span>Отсканируйте QR-код или введите ручной код</span></li>
      </ol>`
    : `<p class="dash-pairing-lead">${lead}</p>`;
  const commissionedNote = info.commissioned
    ? `<p class="dash-pairing-note">${icon("circle-check")}<span>Мост уже сопряжён с Matter. Код пригодится для добавления в другой контроллер (Multi-Admin) или повторного открытия окна сопряжения.</span></p>`
    : "";
  const primary = running
    ? `<button class="btn small primary" type="button" data-act="matter-commission" title="Открыть окно сопряжения и обновить код">${icon("qr-code")}<span>Открыть сопряжение</span></button>`
    : "";
  return `<section class="card dash-pairing">
    <div class="dash-pairing-qr">
      ${qr}
      <div class="dash-pairing-qr-cap">${!info.loaded ? "Загрузка…" : (running && info.qr ? "Наведите камеру приложения Matter" : "QR-код сопряжения")}</div>
    </div>
    ${head}
    <div class="dash-pairing-grid">
      <div class="dash-pairing-copy">
        ${intro}
        <p class="dash-pairing-hint">${icon("info")}<span>Телефон и роутер должны быть в одной сети; нужны IPv6 и mDNS (UDP 5353).</span></p>
        ${commissionedNote}
      </div>
      <div class="dash-pairing-code-panel">
        <div class="dash-pairing-code-head">
          <div class="pairing-label">Ручной код сопряжения</div>
          ${copyBtn}
        </div>
        ${code}
        ${actions(primary)}
      </div>
    </div>
  </section>`;
}

function renderMatter() {
  const m = S.matter || {};
  const cfg = m.config || {};
  const st = m.status || {};
  const info = matterPairingInfo();
  const state = matterStateLabel(info.state, info.enabled);
  const badge = matterStateBadge(info);
  const writeLabel = w => {
    if (!w) return "";
    if (w.action) return w.action;
    if (w.device || w.control) return "реле " + (w.device || "?") + "." + (w.control || "?");
    return "да";
  };
  const endpoints = (S.config.endpoints || []).map(ep => `<tr>
      <td data-label="Название"><span class="topic-name">${esc(ep.name || ep.id)}</span></td>
      <td data-label="Тип"><span class="badge">${esc(ep.type)}</span></td>
      <td data-label="Тема" class="muted small">${esc(ep.topic)}</td>
      <td data-label="Ед." class="muted small">${esc(ep.unit || "")}</td>
      <td data-label="Доступ">${ep.write ? `<span class="badge accent">запись → ${esc(writeLabel(ep.write))}</span>` : `<span class="badge">только чтение</span>`}</td>
    </tr>`).join("") || `<tr><td colspan="5"><div class="empty">Нет привязок</div></td></tr>`;

  const exposedButtons = (S.config.buttons || []).filter(b => b.exposeToMatter);
  const qr = matterQRHtml(info);
  const manual = info.manual
    ? matterPairingCodeHtml(info.manual)
    : `<div class="pairing-empty muted small">${info.state === "running" ? "Код недоступен — откройте окно сопряжения." : "Код появится после запуска моста."}</div>`;

  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Matter · мост</h2>
      <p class="page-sub">Мост отдаёт состояние роутера как стандартные Matter-устройства.</p>
    </div>
    <div class="page-actions">
      <button class="btn" data-act="matter-refresh">${icon("rotate-cw")}<span>Обновить</span></button>
      <button class="btn" data-act="matter-restart">${icon("refresh-cw")}<span>Перезапустить мост</span></button>
      <button class="btn primary" data-act="matter-commission">${icon("qr-code")}<span>Открыть сопряжение</span></button>
    </div>
  </header>

  <div class="grid cols-3">
    <div class="card">
      <div class="card-head"><h3>${icon("activity")}<span>Состояние</span></h3></div>
      <div class="metric"><div class="value">${esc(state)}</div>
        <div class="label"><span class="badge ${badge}">${info.enabled ? "включён" : "выключен"}</span>
          ${st.pid ? `<span class="badge">pid ${st.pid}</span>` : ""}
          ${st.uptimeSec ? `<span class="badge">${esc(duration(st.uptimeSec))}</span>` : ""}</div></div>
      <dl class="kv chart-box">
        <dt>Режим</dt><dd>${esc(m.mode || "—")}</dd>
        <dt>Перезапуски</dt><dd>${esc(fmtValue(st.restarts))}</dd>
        <dt>Ошибка</dt><dd>${esc(st.lastError || "—")}</dd>
        <dt>Порт</dt><dd>${esc(fmtValue(cfg.port))}</dd>
        <dt>Папка sidecar</dt><dd><code>${esc(cfg.sidecarDir || "—")}</code></dd>
      </dl>
    </div>
    <div class="card">
      <div class="card-head"><h3>${icon("qr-code")}<span>Код сопряжения</span>${info.commissioned ? `<span class="badge ok">сопряжён</span>` : ""}</h3></div>
      <div class="matter-pairing">
        ${qr}
        <div class="matter-pairing-code">
          <div class="pairing-label">Ручной код</div>
          ${manual}
        </div>
        <p class="muted small chart-box">Отсканируйте QR в приложении Matter (Apple Home, Google Home, Alexa) или введите код вручную. Телефон и роутер должны быть в одной сети, IPv6 и mDNS (UDP 5353) — доступны.</p>
      </div>
    </div>
    <div class="card">
      <div class="card-head"><h3>${icon("router")}<span>Устройство</span></h3></div>
      <dl class="kv">
        <dt>Имя</dt><dd>${esc(cfg.deviceName || "—")}</dd>
        <dt>Vendor ID</dt><dd><code>0x${Number(cfg.vendorId || 0).toString(16).toUpperCase()}</code></dd>
        <dt>Product ID</dt><dd><code>0x${Number(cfg.productId || 0).toString(16).toUpperCase()}</code></dd>
        <dt>Passcode</dt><dd><code>${esc(cfg.passcode || "—")}</code></dd>
        <dt>Discriminator</dt><dd><code>${esc(cfg.discriminator)}</code></dd>
        <dt>Endpoints</dt><dd>${esc(fmtValue(cfg.endpoints))}</dd>
        <dt>Кнопки</dt><dd>${esc(fmtValue(cfg.buttons))}</dd>
        <dt>Storage</dt><dd><code>${esc(cfg.storagePath || "—")}</code></dd>
      </dl>
    </div>
  </div>

  <div class="card flush">
    <div class="card-head"><h3>${icon("network")}<span>Привязка к темам</span></h3></div>
    <div class="table-wrap"><table><thead><tr><th>Название</th><th>Тип</th><th>Тема</th><th>Ед.</th><th>Доступ</th></tr></thead>
    <tbody>${endpoints}</tbody></table></div>
  </div>

  <div class="card">
    <div class="card-head"><h3>${icon("sparkles")}<span>Как это работает</span></h3></div>
    <p class="muted small">
      Сам демон написан на Go и занимает один бинарник — он собирает данные роутера и отдаёт их по HTTP.
      Matter-часть запускается отдельным процессом (Node.js + Matter SDK) и общается с демоном по токену.
      Такой подход выбран потому, что официальный стек Matter (connectedhomeip) существует только на C++,
      а порт на Go для устройства-моста пока не готов. Демон работает и без Matter: выключите
      <code>matter.enabled</code>, если Node.js на роутере нет.
    </p>
    ${exposedButtons.length ? `<div class="row chart-box">${exposedButtons.map(b => `<span class="badge accent">${esc(b.name || b.id)}</span>`).join("")}</div>` : ""}
  </div>`;
}

/* ------------------------------------------------------------- settings */

function renderSettings() {
  const cfg = S.config || {};
  const web = cfg.web || {};
  const auth = web.auth || {};
  const router = cfg.router || {};
  const matter = cfg.matter || {};
  const warn = (S.warnings || []).map(w => `<span class="badge warn">${icon("triangle-alert")}<span>${esc(w)}</span></span>`).join("");

  return `
  <header class="page-head">
    <div class="page-head-main">
      <h2>Настройки</h2>
      <p class="page-sub">Конфигурация хранится в <code>${esc(S.configPath || "config/config.json")}</code>. Секреты при сохранении не перезаписываются пустыми значениями.</p>
    </div>
    <div class="page-actions">
      <button class="btn" data-act="reload-config">${icon("rotate-cw")}<span>Перечитать</span></button>
    </div>
  </header>
  ${warn ? `<div class="notice">${icon("triangle-alert")}<div class="row">${warn}</div></div>` : ""}

  <div class="card">
    <div class="card-head"><h3>${icon("palette")}<span>Оформление</span></h3></div>
    <div class="theme-choices">${themeChoices()}</div>
    <p class="muted small chart-box">Тема сохраняется в этом браузере. Быстрое переключение — кнопка смены темы (луна, контраст или солнце) в верхней панели.</p>
  </div>

  <div class="grid cols-2">
    <div class="card">
      <div class="card-head"><h3>${icon("key-round")}<span>Смена пароля</span></h3></div>
      <form data-form="password" autocomplete="on">
        <label class="field"><span>Текущий пароль</span>
          <input type="password" name="current" autocomplete="current-password"></label>
        <label class="field"><span>Новый пароль (мин. 8 символов)</span>
          <input type="password" name="next" autocomplete="new-password"></label>
        <label class="field"><span>Повторите новый пароль</span>
          <input type="password" name="repeat" autocomplete="new-password"></label>
        <button class="btn primary" type="submit">${icon("shield-check")}<span>Сменить пароль</span></button>
      </form>
      <p class="muted small chart-box">Режим авторизации: <code>${esc(auth.mode || "password")}</code>.
        API-токен для sidecar: <code>${auth.token ? "задан (скрыт)" : "не задан"}</code>.</p>
    </div>

    <div class="card">
      <div class="card-head"><h3>${icon("sliders-horizontal")}<span>Быстрые параметры</span></h3></div>
      <form data-form="quick" autocomplete="off">
        <label class="field"><span>Уровень логов</span>
          <select name="logLevel">
            ${["error", "warn", "info", "debug"].map(l =>
              `<option value="${l}" ${cfg.logLevel === l ? "selected" : ""}>${l}</option>`).join("")}
          </select></label>
        <label class="field"><span>Интервал опроса, сек</span>
          <input type="number" name="pollIntervalSec" min="1" max="3600" value="${esc(router.pollIntervalSec || 15)}"></label>
        <label class="field"><span>Платформа</span>
          <select name="platform">
            ${["auto", "openwrt", "keenetic", "generic"].map(p =>
              `<option value="${p}" ${router.platform === p ? "selected" : ""}>${p}</option>`).join("")}
          </select></label>
        <label class="field"><span>Собирать список клиентов</span>
          <select name="fetchClients">
            <option value="1" ${router.fetchClients ? "selected" : ""}>да</option>
            <option value="0" ${router.fetchClients ? "" : "selected"}>нет</option>
          </select></label>
        <label class="field"><span>Кнопки/действия из веб-панели</span>
          <select name="actionsEnabled">
            <option value="1" ${web.actionsEnabled ? "selected" : ""}>разрешены</option>
            <option value="0" ${web.actionsEnabled ? "" : "selected"}>запрещены</option>
          </select></label>
        <label class="field"><span>Matter</span>
          <select name="matterEnabled">
            <option value="1" ${matter.enabled ? "selected" : ""}>включён</option>
            <option value="0" ${matter.enabled ? "" : "selected"}>выключен</option>
          </select></label>
        <button class="btn primary" type="submit">${icon("check")}<span>Применить</span></button>
      </form>
    </div>
  </div>

  <div class="card">
    <div class="card-head"><h3>${icon("code-2")}<span>Конфигурация JSON</span></h3>
      <div class="row">
        <button class="btn small" data-act="config-reload-json">${icon("rotate-cw")}<span>Вернуть из файла</span></button>
        <button class="btn primary small" data-act="config-save">${icon("save")}<span>Сохранить</span></button>
      </div>
    </div>
    <p class="muted small">Полный документ. Поля секретов могут оставаться как <code>***</code> — они сохранятся прежними.</p>
    <details class="disclosure">
      <summary>${icon("chevron-down")}<span>Показать редактор</span></summary>
      <div class="disclosure-body">
        <textarea id="config-editor" spellcheck="false" rows="22">${esc(pretty(cfg))}</textarea>
        <div id="config-errors"></div>
      </div>
    </details>
  </div>

  <div class="grid cols-2">
    <div class="card">
      <div class="card-head"><h3>${icon("database")}<span>Сбор данных</span></h3></div>
      <dl class="kv">
        <dt>Платформа</dt><dd>${esc(S.collector.platform || "—")}</dd>
        <dt>Коллектор</dt><dd>${esc(S.collector.name || "—")}</dd>
        <dt>Последний опрос</dt><dd>${esc(ago(S.collector.lastRun))} · ${esc(fmtValue(S.collector.lastMs))} мс</dd>
        <dt>Ошибка</dt><dd>${esc(S.collector.lastError || "—")}</dd>
      </dl>
      <button class="btn small chart-box" data-act="collect">${icon("refresh-cw")}<span>Опросить сейчас</span></button>
    </div>
    <div class="card">
      <div class="card-head"><h3>${icon("sparkles")}<span>Matter</span></h3></div>
      <dl class="kv">
        <dt>Включён</dt><dd>${matter.enabled ? "да" : "нет"}</dd>
        <dt>Режим</dt><dd>${esc(matter.mode || "—")}</dd>
        <dt>Node.js</dt><dd><code>${esc(matter.nodeBin || "node")}</code></dd>
        <dt>Порт</dt><dd>${esc(fmtValue(matter.port))}</dd>
        <dt>Control-порт</dt><dd>${esc(fmtValue(matter.controlPort))}</dd>
      </dl>
    </div>
  </div>`;
}

function themeChoices() {
  if (!window.RMTheme) return "";
  const notes = { dark: "по умолчанию", dim: "мягкий контраст", light: "для яркого света" };
  const current = RMTheme.current();
  return RMTheme.THEMES.map(t => `
    <button type="button" class="theme-choice ${t.id === current ? "active" : ""}" data-theme-choice="${t.id}" aria-pressed="${t.id === current}">
      <span class="theme-swatch ${t.id}"></span>
      <span class="theme-meta"><strong>${esc(t.name)}</strong><span class="theme-note">${notes[t.id] || ""}</span></span>
      ${t.id === current ? `<span class="theme-check">${icon("check")}</span>` : ""}
    </button>`).join("");
}

/* -------------------------------------------------------------- actions */

async function onViewClick(ev) {
  const themeEl = ev.target.closest("[data-theme-choice]");
  if (themeEl && window.RMTheme) {
    RMTheme.apply(themeEl.dataset.themeChoice);
    const theme = RMTheme.find(RMTheme.current());
    render();
    if (theme) toast("Тема: " + theme.name);
    return;
  }
  const subEl = ev.target.closest("[data-sub]");
  if (subEl) {
    ev.preventDefault();
    selectSub(subEl.dataset.sub);
    return;
  }
  const el = ev.target.closest("[data-act]");
  if (!el) return;
  const act = el.dataset.act;

  if (act === "collect") {
    el.disabled = true;
    try { await api("/api/collect", { method: "POST", body: {} }); toast("Опрос запущен", "ok"); }
    catch (e) { toast("Ошибка: " + e.message, "bad"); }
    finally { el.disabled = false; }
    return;
  }

  if (act === "device-new") {
    S.deviceDraft = newDeviceDraft();
    S.deviceErrors = [];
    render();
    $("#view").scrollTop = 0;
    return;
  }
  if (act === "device-edit") { editDeviceDraft(el.dataset.id); return; }
  if (act === "device-del") { await deleteDevice(el.dataset.id); return; }
  if (act === "device-poll") { await pollDevice(el, el.dataset.id); return; }
  if (act === "device-cancel") {
    S.deviceDraft = null;
    S.deviceErrors = [];
    render();
    return;
  }
  if (act === "device-add-sensor") {
    readDeviceForm();
    S.deviceDraft.sensors.push(emptySensor());
    render();
    return;
  }
  if (act === "device-remove-sensor") {
    readDeviceForm();
    const idx = Number(el.dataset.index);
    S.deviceDraft.sensors.splice(idx, 1);
    if (!S.deviceDraft.sensors.length) S.deviceDraft.sensors.push(emptySensor());
    render();
    return;
  }
  if (act === "device-add-control") {
    readDeviceForm();
    S.deviceDraft.controls = S.deviceDraft.controls || [];
    S.deviceDraft.controls.push(emptyControl());
    render();
    return;
  }
  if (act === "device-remove-control") {
    readDeviceForm();
    const idx = Number(el.dataset.index);
    S.deviceDraft.controls = S.deviceDraft.controls || [];
    S.deviceDraft.controls.splice(idx, 1);
    render();
    return;
  }
  if (act === "device-control") {
    await setDeviceControl(el.dataset.id, el.dataset.control, el.dataset.value === "1");
    return;
  }

  if (act === "modal-close") { closeModal(); return; }
  if (act === "action-details") { openModal("details", el.dataset.id); return; }
  if (act === "action-edit") { openModal("edit", el.dataset.id); return; }
  if (act === "goto-settings") {
    closeModal();
    selectTab("settings");
    // The settings view is rendered synchronously, but refresh() may re-render
    // it once the fresh config arrives. Keep opening it briefly so the editor
    // survives those background renders.
    let attempts = 0;
    const timer = setInterval(() => {
      const editor = $("#config-editor");
      if (editor) {
        const details = editor.closest("details");
        if (details) details.open = true;
        if (attempts === 0) {
          const card = editor.closest(".card");
          if (card && card.scrollIntoView) card.scrollIntoView({ block: "start" });
        }
      }
      if (++attempts > 15) clearInterval(timer);
    }, 100);
    return;
  }
  if (act === "copy-cmd") {
    const ok = await copyText(el.dataset.copy || "");
    toast(ok ? "Команда скопирована" : "Не удалось скопировать — выделите текст вручную", ok ? "ok" : "bad");
    return;
  }
  if (act === "reset-action-filters") {
    S.actionQuery = "";
    S.actionType = "all";
    S.actionStatus = "all";
    const input = $("#action-search");
    if (input) input.value = "";
    render({ keepFocus: true });
    return;
  }
  if (act === "sort-actions") {
    S.actionSort = S.actionSort || { key: "name", dir: 1 };
    S.actionSort.dir = S.actionSort.dir === 1 ? -1 : 1;
    render({ keepFocus: true });
    return;
  }

  if (act === "reload-state") { await refresh(false); return; }
  if (act === "reload-audit") { await loadAudit(true); return; }
  if (act === "reload-buttons") {
    el.disabled = true;
    try {
      const [cfg, audit] = await Promise.all([api("/api/config"), api("/api/audit")]);
      S.config = cfg.config || {};
      S.configPath = cfg.configPath || S.configPath;
      S.warnings = cfg.warnings || [];
      S.audit = dedupeAudit(audit.audit || []);
      render({ keepFocus: true });
      toast("Действия и журнал обновлены", "ok");
    } catch (e) {
      toast("Не удалось обновить: " + e.message, "bad");
    } finally { el.disabled = false; }
    return;
  }
  if (act === "clear-audit") {
    const list = filteredJournal();
    if (!list.length) return;
    const hidden = S.auditHidden || (S.auditHidden = new Set());
    for (const entry of list) hidden.add(auditKey(entry));
    render({ keepFocus: true });
    toast("Журнал скрыт в панели (записи в хранилище сохранены)", "ok");
    return;
  }
  if (act === "reload-config") {
    try { const d = await api("/api/config"); S.config = d.config || {}; S.warnings = d.warnings || []; render(); toast("Конфигурация перечитана", "ok"); }
    catch (e) { toast(e.message, "bad"); }
    return;
  }

  if (act === "topic") { selectTopic(el.dataset.topic); return; }
  if (act === "clear-topic") { S.selectedTopic = null; S.series = []; requestRender(true); return; }

  if (act === "run") {
    await runAction(el.dataset.id);
    return;
  }

  if (act === "matter-refresh") {
    try { S.matter = await api("/api/matter"); ensureMatterQR(); render(); } catch (e) { toast(e.message, "bad"); }
    return;
  }
  if (act === "matter-restart") {
    el.disabled = true;
    try { await api("/api/matter/restart", { method: "POST", body: {} }); toast("Мост перезапускается", "ok"); }
    catch (e) { toast(e.message, "bad"); }
    finally { setTimeout(() => { el.disabled = false; }, 1500); }
    setTimeout(async () => {
      try { S.matter = await api("/api/matter"); ensureMatterQR(); render(); } catch (e) {}
    }, 4000);
    return;
  }
  if (act === "matter-commission") {
    el.disabled = true;
    toast("Открываю окно сопряжения…");
    try {
      await api("/api/matter/commission", { method: "POST", body: {} });
      try { S.matter = await api("/api/matter"); ensureMatterQR(); } catch (e) {}
      render({ keepFocus: true });
      const info = matterPairingInfo();
      toast(info.manual ? "Окно сопряжения открыто · код " + info.manual : "Окно сопряжения открыто", "ok");
    } catch (e) {
      toast("Не удалось: " + e.message, "bad");
    } finally { el.disabled = false; }
    return;
  }
  if (act === "copy-pairing") {
    const code = el.dataset.copy || "";
    if (!code) return;
    const ok = await copyText(code);
    toast(ok ? "Код сопряжения скопирован" : "Не удалось скопировать — выделите код вручную", ok ? "ok" : "bad");
    return;
  }
  if (act === "open-matter") {
    selectTab("integrations", "matter-bridge");
    return;
  }

  if (act === "config-reload-json") {
    try {
      const d = await api("/api/config");
      S.config = d.config || {};
      const editor = $("#config-editor");
      if (editor) editor.value = pretty(S.config);
      toast("Загружено из файла", "ok");
    } catch (e) { toast(e.message, "bad"); }
    return;
  }

  if (act === "config-save") {
    const editor = $("#config-editor");
    if (!editor) return;
    let doc;
    try { doc = JSON.parse(editor.value); }
    catch (e) {
      showConfigErrors(["Некорректный JSON: " + e.message]);
      return;
    }
    el.disabled = true;
    try {
      const res = await api("/api/config", { method: "PUT", body: doc });
      toast("Конфигурация сохранена", "ok");
      S.warnings = res.warnings || [];
      const d = await api("/api/config");
      S.config = d.config || {};
      S.configPath = d.configPath || S.configPath;
      render();
    } catch (e) {
      showConfigErrors((e.data && e.data.details) || [e.message]);
      toast("Не сохранено: " + e.message, "bad");
    } finally { el.disabled = false; }
    return;
  }
}

function showConfigErrors(list) {
  const box = $("#config-errors");
  if (!box) return;
  box.innerHTML = list.map(msg => `<div class="error small">${esc(msg)}</div>`).join("");
}

function onViewInput(ev) {
  if (ev.target.id === "topic-search") {
    S.search = ev.target.value;
    requestRender(true);
    return;
  }
  if (ev.target.id === "action-search") {
    S.actionQuery = ev.target.value;
    render({ keepFocus: true });
    return;
  }

  const form = ev.target.closest('form[data-form="device"]');
  if (!form) return;

  if (ev.target.classList.contains("bad")) ev.target.classList.remove("bad");
  if (S.deviceErrors && S.deviceErrors.length) {
    S.deviceErrors = [];
    const box = form.querySelector(".form-errors");
    if (box) box.remove();
  }

  // The card subtitle mirrors the sensor or control name.
  if (/^[sc]\d+\.name$/.test(ev.target.name || "")) {
    const card = ev.target.closest(".sensor-row, .control-row");
    const sub = card && card.querySelector(".sensor-sub");
    if (sub) sub.textContent = ev.target.value.trim() || (ev.target.name.startsWith("c") ? "новое реле" : "новый датчик");
  }

  // JSON and text inputs use different fields; toggle them in place so the
  // user does not lose what is already typed.
  if (ev.target.matches('select[name$=".format"]')) {
    const row = ev.target.closest(".sensor-row, .control-row");
    if (row) {
      const text = ev.target.value === "text";
      row.classList.toggle("is-text", text);
      row.classList.toggle("is-json", !text);
    }
  }

  if (/^c\d+\.readEnabled$/.test(ev.target.name || "")) {
    const row = ev.target.closest(".control-row");
    if (row) row.classList.toggle("is-readable", ev.target.checked);
  }

  // Keep the topic preview under each sensor/control in sync while typing.
  const topicCode = row => {
    if (!row) return;
    const code = row.querySelector(".sensor-topic");
    if (!code) return;
    const idInput = row.querySelector('[name$=".id"]');
    const topicInput = row.querySelector('[name$=".topic"]');
    const id = idInput ? idInput.value.trim() : "";
    const own = topicInput ? topicInput.value.trim() : "";
    code.textContent = own || ("router.ext." + (deviceFormId(form) || "…") + "." + (id || "…"));
  };
  const m = /^[sc]\d+\.(?:id|topic)$/.exec(ev.target.name || "");
  if (m) {
    topicCode(ev.target.closest(".sensor-row, .control-row"));
    return;
  }
  if (ev.target.name === "id") {
    $$(".sensor-row, .control-row", form).forEach(topicCode);
  }
}

function onViewChange(ev) {
  const id = ev.target && ev.target.id;
  if (id === "action-type") {
    S.actionType = ev.target.value || "all";
    render({ keepFocus: true });
    return;
  }
  if (id === "action-status") {
    S.actionStatus = ev.target.value || "all";
    render({ keepFocus: true });
    return;
  }
  if (id === "action-sort") {
    const key = ev.target.value || "name";
    S.actionSort = { key, dir: key === "recent" ? -1 : ((S.actionSort && S.actionSort.dir) || 1) };
    render({ keepFocus: true });
    return;
  }
  if (id === "journal-action") {
    S.journalAction = ev.target.value || "all";
    render({ keepFocus: true });
    return;
  }
  if (id === "journal-result") {
    S.journalResult = ev.target.value || "all";
    render({ keepFocus: true });
    return;
  }
}

function deviceFormId(form) {
  return (fieldValue(form, "id") || "").trim();
}

async function onViewSubmit(ev) {
  const form = ev.target.closest("form[data-form]");
  if (!form) return;
  ev.preventDefault();
  const kind = form.dataset.form;

  if (kind === "password") {
    const current = form.elements.current.value;
    const next = form.elements.next.value;
    const repeat = form.elements.repeat.value;
    if (next.length < 8) { toast("Новый пароль короче 8 символов", "bad"); return; }
    if (next !== repeat) { toast("Пароли не совпадают", "bad"); return; }
    const btn = form.querySelector("button[type=submit]");
    btn.disabled = true;
    try {
      await api("/api/password", { method: "POST", body: { currentPassword: current, newPassword: next } });
      form.reset();
      toast("Пароль изменён", "ok");
    } catch (e) {
      toast("Не удалось: " + e.message, "bad");
    } finally { btn.disabled = false; }
    return;
  }

  if (kind === "device") {
    const btn = form.querySelector("button[type=submit]");
    if (btn) btn.disabled = true;
    try { await saveDevice(); } finally {
      const again = $('form[data-form="device"] button[type=submit]');
      if (again) again.disabled = false;
    }
    return;
  }

  if (kind === "quick") {
    const cfg = JSON.parse(JSON.stringify(S.config || {}));
    cfg.logLevel = form.elements.logLevel.value;
    cfg.router = cfg.router || {};
    cfg.router.pollIntervalSec = Number(form.elements.pollIntervalSec.value) || 15;
    cfg.router.platform = form.elements.platform.value;
    cfg.router.fetchClients = form.elements.fetchClients.value === "1";
    cfg.web = cfg.web || {};
    cfg.web.actionsEnabled = form.elements.actionsEnabled.value === "1";
    cfg.matter = cfg.matter || {};
    cfg.matter.enabled = form.elements.matterEnabled.value === "1";
    const btn = form.querySelector("button[type=submit]");
    btn.disabled = true;
    try {
      await api("/api/config", { method: "PUT", body: cfg });
      const d = await api("/api/config");
      S.config = d.config || {};
      S.warnings = d.warnings || [];
      toast("Параметры применены", "ok");
      render();
    } catch (e) {
      toast("Не сохранено: " + e.message, "bad");
    } finally { btn.disabled = false; }
  }
}

/* ------------------------------------------------------------------ init */

boot();

window.addEventListener("resize", () => {
  if (S.selectedTopic) drawSeries();
});
