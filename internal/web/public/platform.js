"use strict";

/* =========================================================================
   Router Matter — Platform workspace (вкладка «Платформа»)
   -------------------------------------------------------------------------
   Второй классический скрипт после app.js. Использует глобалы app.js
   (S, api, toast, esc, icon, fmtDateTime, fmtValue, bytes, duration, pretty,
   num, ago, $, $$) и экспортирует window.RMPlatform = { render, activate, tick }.
   Строгая CSP: никаких inline style="...", inline <script> и onclick="...".
   Все формы и списки строятся из состояния P; значения форм сохраняются
   в P.form.values на input/change, поэтому перерисовка #view их не теряет.
   ========================================================================= */
(function () {
  const AUTH_KEY = "rm-auth-token";

  const SECTIONS = [
    { id: "overview", label: "Обзор", icon: "layout-dashboard" },
    { id: "devices", label: "Устройства", icon: "plug" },
    { id: "sensors", label: "Сенсоры", icon: "thermometer" },
    { id: "relays", label: "Реле", icon: "zap" },
    { id: "automations", label: "Автоматизации", icon: "sparkles" },
    { id: "http", label: "HTTP Engine", icon: "globe" },
    { id: "network", label: "Сеть", icon: "network" },
    { id: "matter", label: "Matter", icon: "cpu" },
    { id: "diagnostics", label: "Диагностика", icon: "activity" },
    { id: "backups", label: "Бэкапы", icon: "database" },
    { id: "plugins", label: "Плагины", icon: "code-2" },
    { id: "security", label: "Безопасность", icon: "shield-check" },
    { id: "events", label: "События WS", icon: "terminal" },
  ];

  const P = {
    section: "overview",
    data: {},
    loaded: {},
    loading: {},
    errors: {},
    local: {},
    draft: {},
    form: null,
    alert: null,
    busy: false,
    pendingRender: false,
    bound: false,
    embedded: false,
    mounted: false,
    renderTimer: 0,
    ticker: 0,
    actor: null,
    ui: {
      devTab: "devices",
      relayTab: "relays",
      socket: null,
      ws: { status: "closed", info: "", log: [] },
      revealKey: "",
      pluginHistory: null,
      pluginHistoryError: "",
      pluginDetail: null,
    },
  };

  /* --------------------------------------------------------------- utils */

  function p2(n) { return n < 10 ? "0" + n : String(n); }
  function trim(v) { return String(v == null ? "" : v).trim(); }
  function has(v) { return trim(v) !== ""; }
  function toInt(v, def) {
    const s = trim(v);
    if (s === "") return def;
    const n = parseInt(s, 10);
    return isFinite(n) ? n : def;
  }
  function toNum(v) {
    const s = trim(v).replace(",", ".");
    if (s === "") return NaN;
    return Number(s);
  }
  function clockNow() {
    const d = new Date();
    return p2(d.getHours()) + ":" + p2(d.getMinutes()) + ":" + p2(d.getSeconds());
  }
  function fmtTime(ts) {
    if (!ts) return "—";
    const s = fmtDateTime(ts);
    return s || "—";
  }
  function fmtAgo(ts) { return ts ? ago(ts) : "—"; }
  function valText(v) {
    if (v === null || v === undefined) return "—";
    if (typeof v === "boolean") return v ? "true" : "false";
    if (typeof v === "object") {
      try { return JSON.stringify(v); } catch (e) { return String(v); }
    }
    if (v === "") return "—";
    return String(v);
  }
  function clamp(v, min, max) { return Math.min(max, Math.max(min, v)); }

  // parseScalar превращает строку формы в JSON-значение: true/false/null,
  // числа, JSON-объекты/массивы/строки — как JSON; остальное остаётся строкой.
  function parseScalar(raw) {
    const s = trim(raw);
    if (s === "") return undefined;
    if (s === "true") return true;
    if (s === "false") return false;
    if (s === "null") return null;
    if (/^-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?$/.test(s)) return Number(s);
    if (s[0] === "{" || s[0] === "[" || s[0] === '"') {
      try { return JSON.parse(s); } catch (e) { return s; }
    }
    return s;
  }

  function parseKV(text) {
    const out = {};
    String(text == null ? "" : text).split(/\r?\n/).forEach(line => {
      const t = line.trim();
      if (!t || t[0] === "#") return;
      const idx = t.indexOf(":");
      if (idx <= 0) throw new Error("Строка заголовка должна быть в формате «Имя: значение»: " + t);
      const k = t.slice(0, idx).trim();
      if (!k) throw new Error("Пустое имя заголовка: " + t);
      out[k] = t.slice(idx + 1).trim();
    });
    return out;
  }

  function parseEqLines(text) {
    const out = {};
    String(text == null ? "" : text).split(/\r?\n/).forEach(line => {
      const t = line.trim();
      if (!t || t[0] === "#") return;
      const idx = t.indexOf("=");
      if (idx <= 0) throw new Error("Строка должна быть в формате KEY=VALUE: " + t);
      out[t.slice(0, idx).trim()] = t.slice(idx + 1);
    });
    return out;
  }

  function parseDays(raw) {
    const s = trim(raw);
    if (!s) return [];
    const out = [];
    s.split(/[,\s]+/).forEach(part => {
      if (!part) return;
      const n = parseInt(part, 10);
      if (!isFinite(n) || n < 0 || n > 6) throw new Error("Дни недели: числа 0..6 (0 = воскресенье)");
      if (out.indexOf(n) < 0) out.push(n);
    });
    return out;
  }

  function authToken() {
    try { return sessionStorage.getItem(AUTH_KEY) || ""; } catch (e) { return ""; }
  }

  /* ------------------------------------------------------------ fetch/raw */

  function errText(e) {
    if (!e) return "Неизвестная ошибка";
    const data = e.data || {};
    let base = e.message || String(e);
    if (data.error) base = String(data.error);
    if (/failed to fetch|networkerror|load failed/i.test(base)) base = "нет связи с сервером";
    const parts = [];
    let prefix = "";
    if (e.status === 401) prefix = "Требуется вход: ";
    else if (e.status === 403) prefix = "Недостаточно прав: ";
    else if (e.status === 429) prefix = "Слишком много запросов: ";
    else if (e.status === 501) prefix = "Не поддерживается: ";
    else if (e.status === 503) prefix = "Сервис недоступен: ";
    parts.push(prefix + base);
    if (Array.isArray(data.details) && data.details.length) parts.push(data.details.join("; "));
    if (Array.isArray(data.endpoints) && data.endpoints.length) parts.push("Matter endpoints: " + data.endpoints.join(", "));
    if (data.hint) parts.push(String(data.hint));
    if (data.warning) parts.push(String(data.warning));
    return parts.join(" · ");
  }

  async function rawFetch(path, opts) {
    opts = opts || {};
    const method = (opts.method || "GET").toUpperCase();
    const headers = Object.assign({}, opts.headers || {});
    const tok = authToken();
    if (tok && !headers["X-Auth-Token"]) headers["X-Auth-Token"] = tok;
    if (method !== "GET" && !headers["X-Requested-With"]) headers["X-Requested-With"] = "router-matter";
    let res;
    try {
      res = await fetch(path, { method, credentials: "same-origin", headers, body: opts.body });
    } catch (e) {
      const err = new Error("нет связи с сервером");
      err.cause = e;
      throw err;
    }
    if (!res.ok) {
      let data = null;
      const text = await res.text();
      if (text) { try { data = JSON.parse(text); } catch (e) { data = { error: text }; } }
      const err = new Error((data && (data.error || (data.details && data.details.join("; ")))) || ("HTTP " + res.status));
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return res;
  }

  function filenameFromDisposition(cd, fallback) {
    if (!cd) return fallback;
    const m = /filename\*?=(?:UTF-8''|")?([^";]+)/i.exec(cd);
    if (!m) return fallback;
    let name = m[1].replace(/"/g, "").trim();
    try { name = decodeURIComponent(name); } catch (e) {}
    return name || fallback;
  }

  function triggerBlobDownload(blob, name) {
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = name || "download";
    a.rel = "noopener";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => { try { URL.revokeObjectURL(url); } catch (e) {} }, 30000);
  }

  async function downloadFrom(path, fallbackName) {
    const res = await rawFetch(path);
    const blob = await res.blob();
    const name = filenameFromDisposition(res.headers.get("Content-Disposition") || "", fallbackName);
    triggerBlobDownload(blob, name);
    return { name, size: blob.size };
  }

  /* --------------------------------------------------------- html helpers */

  function badge(text, kind) {
    return `<span class="badge${kind ? " " + kind : ""}">${esc(text)}</span>`;
  }

  function statusKind(status) {
    const s = String(status == null ? "" : status).toLowerCase();
    if (["ok", "running", "done", "active", "open", "available", "online", "commissioned", "on", "true"].indexOf(s) >= 0) return "ok";
    if (["degraded", "starting", "queued", "pending", "warn", "unknown", "connecting"].indexOf(s) >= 0) return "warn";
    if (["error", "failed", "bad", "stopped", "closed", "offline", "false"].indexOf(s) >= 0) return "bad";
    return "";
  }

  function statusBadge(status) {
    const s = String(status == null ? "" : status);
    if (!s) return badge("—", "");
    if (s === "disabled" || s === "skipped") return badge(s, "");
    return badge(s, statusKind(s));
  }

  function okBadge(ok, yes, no) {
    return ok ? badge(yes || "да", "ok") : badge(no || "нет", "bad");
  }

  function dot(kind) { return `<span class="pf-dot${kind ? " " + kind : ""}"></span>`; }

  function loadingNote(text) {
    return `<div class="pf-alert">${icon("refresh-cw")}<div>${esc(text || "Загрузка данных…")}</div></div>`;
  }

  function errorNote(text) {
    return `<div class="pf-alert bad">${icon("triangle-alert")}<div>${esc(text)}</div></div>`;
  }

  function note(text) { return `<p class="pf-note">${esc(text)}</p>`; }

  function jsonPre(value, cls) {
    const text = typeof value === "string" ? value : pretty(value);
    return `<pre class="pf-pre${cls ? " " + cls : ""}">${esc(text)}</pre>`;
  }

  function sectionHead(title, sub, actions) {
    return `<header class="page-head">
      <div class="page-head-main">
        <h2>${esc(title)}</h2>
        ${sub ? `<p class="page-sub">${esc(sub)}</p>` : ""}
      </div>
      ${actions ? `<div class="page-actions">${actions}</div>` : ""}
    </header>`;
  }

  function btn(ico, label, action, cls, attrs, disabled) {
    return `<button type="button" class="btn${cls ? " " + cls : ""} small" data-pfa="${esc(action)}"${attrs ? " " + attrs : ""}${disabled ? " disabled" : ""}>${icon(ico)}<span>${esc(label)}</span></button>`;
  }

  function secError(sec) {
    return P.errors[sec] ? errorNote("Не удалось загрузить раздел: " + P.errors[sec]) : "";
  }

  function kvList(rows) {
    const html = rows.filter(r => r && r[1] !== undefined && r[1] !== null && r[1] !== "").map(r =>
      `<dt>${esc(r[0])}</dt><dd>${r[2] ? r[1] : esc(r[1])}</dd>`).join("");
    return html ? `<dl class="kv">${html}</dl>` : "";
  }

  function kpi(value, label, opts) {
    opts = opts || {};
    const tag = opts.nav ? "button" : "div";
    const attrs = opts.nav ? ` type="button" data-pfs="${esc(opts.nav)}"` : "";
    const cls = opts.nav ? "pf-kpi" : "pf-kpi";
    return `<${tag} class="${cls}"${attrs}><span class="pf-kpi-value">${esc(value)}</span><span class="pf-kpi-label">${esc(label)}</span></${tag}>`;
  }

  function emptyNote(text) { return `<div class="empty">${esc(text)}</div>`; }

  /* ------------------------------------------------------------- ws client */

  function wsUrl() {
    const scheme = location.protocol === "https:" ? "wss://" : "ws://";
    const tok = authToken();
    return scheme + location.host + "/api/ws" + (tok ? "?token=" + encodeURIComponent(tok) : "");
  }

  function wsRowHtml(e) {
    return `<div class="pf-log-row ${e.dir}"><span class="pf-log-ts">${esc(e.time)}</span><span class="pf-log-dir">${esc(e.dir)}</span><span class="pf-log-text">${esc(e.text)}</span></div>`;
  }

  function wsLogHtml() {
    if (!P.ui.ws.log.length) return `<div class="pf-note">Журнал пуст. Подключитесь и отправьте команду.</div>`;
    return P.ui.ws.log.map(wsRowHtml).join("");
  }

  function wsPush(dir, text) {
    const entry = { dir, text, time: clockNow() };
    P.ui.ws.log.unshift(entry);
    if (P.ui.ws.log.length > 200) P.ui.ws.log.length = 200;
    if (P.section !== "events" || !isPlatformActive()) return;
    const log = document.getElementById("pf-ws-log");
    if (!log) return;
    const ph = log.querySelector(".pf-note");
    if (ph) ph.remove();
    log.insertAdjacentHTML("afterbegin", wsRowHtml(entry));
    while (log.children.length > 200) log.removeChild(log.lastElementChild);
  }

  function refreshEventsDom() {
    const st = P.ui.ws.status;
    const dotEl = document.getElementById("pf-ws-dot");
    if (dotEl) dotEl.className = "pf-dot " + (st === "open" ? "ok" : st === "connecting" ? "warn" : "bad");
    const label = document.getElementById("pf-ws-status");
    if (label) label.textContent = st === "open" ? "открыто" : st === "connecting" ? "подключение…" : "закрыто";
    const info = document.getElementById("pf-ws-info");
    if (info) info.textContent = P.ui.ws.info || "—";
    const log = document.getElementById("pf-ws-log");
    if (log) log.innerHTML = wsLogHtml();
    const bConnect = document.querySelector('#view [data-pfa="ws-connect"]');
    if (bConnect) bConnect.disabled = st === "open" || st === "connecting";
    const bDisc = document.querySelector('#view [data-pfa="ws-disconnect"]');
    if (bDisc) bDisc.disabled = st === "closed";
    const bSend = document.querySelector('#view [data-pfa="ws-send"]');
    if (bSend) bSend.disabled = st !== "open";
  }

  function wsConnect() {
    if (P.ui.socket && (P.ui.socket.readyState === 0 || P.ui.socket.readyState === 1)) return;
    if (typeof WebSocket === "undefined") {
      P.alert = { text: "Браузер не поддерживает WebSocket", kind: "bad" };
      renderNow();
      return;
    }
    P.alert = null;
    let ws;
    try { ws = new WebSocket(wsUrl()); }
    catch (e) {
      P.ui.ws.status = "closed";
      P.ui.ws.info = "";
      wsPush("sys", "не удалось открыть соединение: " + e.message);
      refreshEventsDom();
      P.alert = { text: "WebSocket: " + e.message, kind: "bad" };
      renderNow();
      return;
    }
    P.ui.socket = ws;
    P.ui.ws.status = "connecting";
    P.ui.ws.info = "";
    wsPush("sys", "подключение к " + wsUrl().replace(/\?token=[^&]*/, "?token=***"));
    refreshEventsDom();
    ws.onopen = function () {
      if (P.ui.socket !== ws) return;
      P.ui.ws.status = "open";
      wsPush("sys", "соединение открыто");
      refreshEventsDom();
    };
    ws.onmessage = function (ev) {
      if (P.ui.socket !== ws) return;
      const text = typeof ev.data === "string" ? ev.data : String(ev.data);
      wsPush("in", text);
      try {
        const msg = JSON.parse(text);
        if (msg && msg.type === "hello") {
          const actor = msg.actor || {};
          const cmds = Array.isArray(msg.commands) ? msg.commands.join(", ") : "";
          P.ui.ws.info = "v" + (msg.version || "?") + " · " + (actor.name || "?") + " (" + (actor.role || "?") + ")" + (cmds ? " · команды: " + cmds : "");
        }
      } catch (e) {}
      refreshEventsDom();
    };
    ws.onerror = function () {
      if (P.ui.socket !== ws) return;
      wsPush("sys", "ошибка соединения WebSocket");
      refreshEventsDom();
    };
    ws.onclose = function (ev) {
      if (P.ui.socket !== ws) return;
      P.ui.socket = null;
      P.ui.ws.status = "closed";
      wsPush("sys", "соединение закрыто" + (ev && ev.code ? " (код " + ev.code + ")" : ""));
      refreshEventsDom();
    };
  }

  function wsDisconnect() {
    const ws = P.ui.socket;
    if (!ws) return;
    try { ws.close(1000, "bye"); } catch (e) {}
  }

  function wsSend() {
    const ws = P.ui.socket;
    if (!ws || ws.readyState !== 1) {
      P.alert = { text: "WebSocket не подключён", kind: "bad" };
      renderNow();
      return;
    }
    const type = trim(P.draft["ws.type"]) || "ping";
    const msg = { type };
    const idRaw = trim(P.draft["ws.id"]);
    if (idRaw) msg.id = /^\d+$/.test(idRaw) ? Number(idRaw) : idRaw;
    if (type === "state") {
      const topic = trim(P.draft["ws.topic"]);
      const limit = trim(P.draft["ws.limit"]);
      if (topic) msg.topic = topic;
      else if (limit) msg.limit = clamp(toInt(limit, 200), 1, 1000);
    } else if (type === "topics") {
      const pattern = trim(P.draft["ws.pattern"]);
      if (pattern) msg.pattern = pattern;
    }
    const text = JSON.stringify(msg);
    try {
      ws.send(text);
      wsPush("out", text);
    } catch (e) {
      P.alert = { text: "Не удалось отправить: " + e.message, kind: "bad" };
      renderNow();
    }
  }

  /* --------------------------------------------------------------- loaders */

  function settle(promise) {
    return promise.then(value => ({ ok: true, value }), error => ({ ok: false, error }));
  }

  async function loadOverview() {
    const data = await api("/api/platform/overview");
    P.data.overview = data;
    if (data && data.actor) P.actor = data.actor;
  }

  async function loadDevices() {
    const [a, b, c] = await Promise.all([
      api("/api/platform/devices"),
      settle(api("/api/platform/rooms")),
      settle(api("/api/platform/templates")),
    ]);
    if (!a) throw new Error("пустой ответ devices");
    P.data.devices = {
      items: a.devices || [],
      rooms: b.ok ? (b.value.rooms || []) : [],
      templates: c.ok ? (c.value.templates || []) : [],
      roomsError: b.ok ? "" : errText(b.error),
      templatesError: c.ok ? "" : errText(c.error),
    };
  }

  async function loadSensors() {
    const data = await api("/api/platform/sensors");
    P.data.sensors = { sensors: data.sensors || [], rooms: data.rooms || [] };
  }

  async function loadRelays() {
    const data = await api("/api/platform/relays");
    P.data.relays = { relays: data.relays || [], groups: data.groups || [] };
  }

  async function loadAutomations() {
    const [a, b] = await Promise.all([
      api("/api/platform/automations"),
      settle(api("/api/platform/automations/runs?limit=50")),
    ]);
    P.data.automations = {
      automations: a.automations || [],
      runs: b.ok ? (b.value.runs || []) : [],
      runsError: b.ok ? "" : errText(b.error),
    };
  }

  async function loadHttp() {
    const [a, b] = await Promise.all([
      api("/api/platform/http/stats"),
      settle(api("/api/platform/http/jobs?limit=50")),
    ]);
    P.data.http = {
      stats: a || {},
      jobs: b.ok ? (b.value.jobs || []) : [],
      queues: b.ok ? (b.value.queues || []) : [],
      jobsError: b.ok ? "" : errText(b.error),
    };
  }

  async function loadNetwork() {
    const data = await api("/api/platform/network/interfaces");
    P.data.network = { interfaces: data.interfaces || [] };
  }

  async function loadMatter() {
    const data = await api("/api/platform/matter/status");
    P.data.matter = data || {};
  }

  async function loadDiagnostics() {
    const results = await Promise.all([
      settle(api("/api/platform/diagnostics/health")),
      settle(api("/api/platform/diagnostics/system")),
      settle(api("/api/platform/diagnostics/logs?limit=200&source=all")),
    ]);
    const temp = await settle(api("/api/state/series?topic=" + encodeURIComponent("router.system.temperature_c")));
    const errs = results.filter(r => !r.ok).map(r => errText(r.error));
    if (errs.length === results.length) throw results[0].error;
    P.data.diagnostics = {
      health: results[0].ok ? results[0].value : null,
      system: results[1].ok ? results[1].value : null,
      logs: results[2].ok ? (results[2].value.logs || []) : [],
      matterLogs: results[2].ok ? (results[2].value.matter || []) : [],
      tempSeries: temp.ok ? (temp.value || null) : null,
      tempSeriesError: temp.ok ? "" : errText(temp.error),
      partialError: errs.join(" · "),
    };
  }

  async function loadBackups() {
    const [ov, data] = await Promise.all([
      settle(api("/api/platform/overview")),
      api("/api/platform/backups"),
    ]);
    if (ov.ok && ov.value && ov.value.actor) P.actor = ov.value.actor;
    const settings = data.settings || null;
    P.data.backups = { backups: data.backups || [], dir: data.dir || "", settings: settings };
    if (settings) {
      P.draft.backupAuto = !!settings.auto;
      P.draft.backupInterval = String(settings.intervalHours || 24);
      P.draft.backupKeep = String(settings.keep || 10);
    }
  }

  async function loadPlugins() {
    const [ov, data] = await Promise.all([
      settle(api("/api/platform/overview")),
      api("/api/platform/plugins"),
    ]);
    if (ov.ok && ov.value && ov.value.actor) P.actor = ov.value.actor;
    P.data.plugins = { plugins: data.plugins || [] };
    if (isAdmin()) {
      const h = await settle(api("/api/platform/plugins/history?limit=50"));
      P.ui.pluginHistory = h.ok ? (h.value.history || []) : null;
      P.ui.pluginHistoryError = h.ok ? "" : errText(h.error);
    } else {
      P.ui.pluginHistory = null;
      P.ui.pluginHistoryError = "";
    }
  }

  async function loadSecurity() {
    const [ov, ev] = await Promise.all([
      settle(api("/api/platform/overview")),
      settle(api("/api/platform/security/events?limit=200")),
    ]);
    if (ov.ok && ov.value && ov.value.actor) P.actor = ov.value.actor;
    let keys = { ok: false };
    if (isAdmin()) keys = await settle(api("/api/platform/api-keys"));
    P.data.security = {
      keys: keys.ok ? (keys.value.apiKeys || []) : null,
      keysError: keys.ok ? "" : (keys.error ? errText(keys.error) : ""),
      keysStatus: keys.ok ? 0 : ((keys.error && keys.error.status) || 0),
      events: ev.ok ? (ev.value.events || []) : [],
      eventsTotal: ev.ok ? (ev.value.total || 0) : 0,
      eventsMax: ev.ok ? (ev.value.maxSize || 0) : 0,
      eventsError: ev.ok ? "" : errText(ev.error),
      overviewError: ov.ok ? "" : errText(ov.error),
    };
  }

  const LOADERS = {
    overview: loadOverview,
    devices: loadDevices,
    sensors: loadSensors,
    relays: loadRelays,
    automations: loadAutomations,
    http: loadHttp,
    network: loadNetwork,
    matter: loadMatter,
    diagnostics: loadDiagnostics,
    backups: loadBackups,
    plugins: loadPlugins,
    security: loadSecurity,
  };

  async function load(section, opts) {
    opts = opts || {};
    const fn = LOADERS[section];
    if (!fn) { P.loaded[section] = true; return; }
    if (P.loading[section]) return;
    P.loading[section] = true;
    try {
      await fn();
      P.errors[section] = "";
      P.loaded[section] = true;
    } catch (e) {
      P.errors[section] = errText(e);
      P.loaded[section] = true;
    } finally {
      P.loading[section] = false;
      if (!opts.noRender && section === P.section) maybeRender();
    }
  }

  function isAdmin() { return !!(P.actor && P.actor.role === "admin"); }

  function isPlatformActive() {
    if (typeof S === "undefined") return false;
    if (P.embedded) {
      if (!P.mounted) return false;
      if (typeof currentKind !== "function" || currentKind() !== "platform") return false;
      const def = typeof currentSubDef === "function" ? currentSubDef() : null;
      if (!def || def.section !== P.section) return false;
      return !!document.getElementById("pf-embed");
    }
    return S.tab === "platform";
  }

  /* ---------------------------------------------------------- render cycle */

  function shouldSkipRender() {
    const view = document.getElementById("view");
    if (!view) return false;
    const active = document.activeElement;
    if (active && active.closest && active.closest("#view") &&
        (active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.tagName === "SELECT")) {
      return true;
    }
    if (view.querySelector("form[data-pf-form]")) return true;
    return false;
  }

  function maybeRender() {
    if (typeof S === "undefined") return;
    if (!isPlatformActive()) return;
    if (shouldSkipRender()) { P.pendingRender = true; return; }
    scheduleRender();
  }

  function scheduleRender() {
    if (P.renderTimer) return;
    P.renderTimer = setTimeout(function () {
      P.renderTimer = 0;
      if (typeof S === "undefined" || !isPlatformActive()) return;
      if (shouldSkipRender()) { P.pendingRender = true; return; }
      renderNow();
    }, 40);
  }

  function captureFocus() {
    const el = document.activeElement;
    if (!el || !el.closest || !el.closest("#view")) return null;
    if (el.tagName !== "INPUT" && el.tagName !== "TEXTAREA" && el.tagName !== "SELECT") return null;
    const out = { name: el.name || "", id: el.id || "" };
    if (!out.name && !out.id) return null;
    try {
      if (typeof el.selectionStart === "number") { out.start = el.selectionStart; out.end = el.selectionEnd; }
    } catch (e) {}
    return out;
  }

  function restoreFocus(state) {
    if (!state) return;
    const view = document.getElementById("view");
    if (!view) return;
    let el = null;
    if (state.name) {
      const list = view.querySelectorAll("input, select, textarea");
      for (let i = 0; i < list.length; i++) {
        if (list[i].name === state.name) { el = list[i]; break; }
      }
    }
    if (!el && state.id) el = document.getElementById(state.id);
    if (!el) return;
    try {
      el.focus({ preventScroll: true });
      if (state.start != null && typeof el.setSelectionRange === "function") {
        try { el.setSelectionRange(state.start, state.end); } catch (e) {}
      }
    } catch (e) {}
  }

  function renderNow() {
    if (typeof S === "undefined") return;
    if (P.embedded) {
      if (!isPlatformActive()) return;
      const host = document.getElementById("pf-embed");
      if (!host) return;
      const view = document.getElementById("view");
      const focus = captureFocus();
      const scrollTop = view ? view.scrollTop : 0;
      host.innerHTML = renderEmbedded();
      if (view) view.scrollTop = scrollTop;
      P.pendingRender = false;
      restoreFocus(focus);
      return;
    }
    if (S.tab !== "platform") return;
    const view = document.getElementById("view");
    if (!view) return;
    const focus = captureFocus();
    const scrollTop = view.scrollTop;
    view.innerHTML = `<div class="page">${renderHTML()}</div>`;
    view.scrollTop = scrollTop;
    P.pendingRender = false;
    restoreFocus(focus);
  }

  function renderEmbedded() {
    return `${P.alert ? renderAlert() : ""}<div id="pf-content">${renderSection(P.section)}</div>`;
  }

  function renderHTML() {
    return `<div class="pf-section">
      ${renderTopbar()}
      ${P.alert ? renderAlert() : ""}
      <div id="pf-content">${renderSection(P.section)}</div>
    </div>`;
  }

  function renderTopbar() {
    const loading = !!P.loading[P.section];
    return `<header class="page-head">
      <div class="page-head-main">
        <p class="page-sub">Единая платформа Router Matter: Matter Core и Bridge, контроллер, устройства, сенсоры и реле, автоматизации, HTTP-движок, сеть, диагностика, бэкапы, плагины и безопасность.</p>
      </div>
      <div class="page-actions">
        <button type="button" class="btn small" data-pfa="reload"${loading ? " disabled" : ""}>${icon("refresh-cw")}<span>${loading ? "Загрузка…" : "Обновить"}</span></button>
      </div>
    </header>
    <nav class="pf-nav" aria-label="Разделы платформы">
      ${SECTIONS.map(s => `<button type="button" class="pf-pill${s.id === P.section ? " active" : ""}" data-pfs="${s.id}"${s.id === P.section ? ' aria-current="page"' : ""}>${icon(s.icon)}<span>${esc(s.label)}</span></button>`).join("")}
    </nav>`;
  }

  function renderAlert() {
    const a = P.alert;
    const ok = a.kind === "ok";
    const cls = ok ? "ok" : (a.kind === "bad" ? "bad" : "");
    return `<div class="pf-alert${cls ? " " + cls : ""}">${icon(ok ? "circle-check" : "triangle-alert")}<div>${esc(a.text)}</div><button type="button" class="icon-btn" data-pfa="alert-close" title="Скрыть">${icon("x")}</button></div>`;
  }

  const SECTION_RENDER = {
    overview: renderOverview,
    devices: renderDevices,
    sensors: renderSensors,
    relays: renderRelays,
    automations: renderAutomations,
    http: renderHttp,
    network: renderNetwork,
    matter: renderMatter,
    diagnostics: renderDiagnostics,
    backups: renderBackups,
    plugins: renderPlugins,
    security: renderSecurity,
    events: renderEvents,
  };

  function renderSection(id) {
    const fn = SECTION_RENDER[id];
    return fn ? fn() : emptyNote("Неизвестный раздел");
  }

  function resetSectionState() {
    P.form = null;
    P.alert = null;
    P.pendingRender = false;
    if (P.renderTimer) { clearTimeout(P.renderTimer); P.renderTimer = 0; }
  }

  function closeEventsSocket() {
    const ws = P.ui.socket;
    P.ui.socket = null;
    P.ui.ws.status = "closed";
    if (ws) { try { ws.close(1000, "bye"); } catch (e) {} }
  }

  function fetchActor() {
    api("/api/platform/overview").then(data => {
      if (data && data.actor) {
        P.actor = data.actor;
        if (P.section === "overview" && P.embedded) P.data.overview = data;
        if (isPlatformActive()) maybeRender();
      }
    }).catch(() => {});
  }

  function setSection(id) {
    if (!SECTION_RENDER[id]) return;
    if (P.embedded) {
      if (window.RMHost && typeof RMHost.openPlatformSection === "function" && RMHost.openPlatformSection(id)) return;
    }
    P.section = id;
    resetSectionState();
    renderNow();
    const view = document.getElementById("view");
    if (view) view.scrollTop = 0;
    if (id === "events") {
      P.loaded.events = true;
      refreshEventsDom();
      if (P.ui.ws.status === "closed" && !P.ui.socket) wsConnect();
      return;
    }
    load(id, { silent: !!P.loaded[id] });
  }

  function activate() {
    P.embedded = false;
    P.mounted = true;
    bind();
    const sec = P.section;
    if (sec === "events") {
      P.loaded.events = true;
      refreshEventsDom();
      if (P.ui.ws.status === "closed" && !P.ui.socket) wsConnect();
      return;
    }
    load(sec, { silent: !!P.loaded[sec] });
  }

  function activateEmbedded(section) {
    if (!SECTION_RENDER[section]) section = SECTION_RENDER[P.section] ? P.section : "overview";
    const changed = P.section !== section;
    const wasMounted = P.mounted;
    P.embedded = true;
    P.mounted = true;
    if (changed) {
      resetSectionState();
      closeEventsSocket();
      P.section = section;
    }
    bind();
    if (!P.actor) fetchActor();
    if (section === "events") {
      P.loaded.events = true;
      refreshEventsDom();
      if (P.ui.ws.status === "closed" && !P.ui.socket) wsConnect();
      return;
    }
    if (changed || !wasMounted || !P.loaded[section]) load(section, { silent: !!P.loaded[section] });
  }

  function deactivate() {
    if (!P.embedded && !P.mounted) return;
    P.mounted = false;
    resetSectionState();
    closeEventsSocket();
  }

  function tick() {
    if (!isPlatformActive()) return;
    if (P.form || P.busy) return;
    const active = document.activeElement;
    if (active && active.closest && active.closest("#view") &&
        (active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.tagName === "SELECT")) return;
    const sec = P.section;
    if (sec === "events" || sec === "network") return;
    load(sec, { silent: true });
  }

  /* -------------------------------------------------------- event plumbing */

  function bind() {
    if (P.bound) return;
    const view = document.getElementById("view");
    if (!view) return;
    P.bound = true;
    view.addEventListener("click", onClick);
    view.addEventListener("input", onInput);
    view.addEventListener("change", onChange);
    view.addEventListener("submit", onSubmit);
    if (!P.ticker) P.ticker = setInterval(tick, 15000);
  }

  async function onClick(ev) {
    const nav = ev.target.closest ? ev.target.closest("[data-pfs]") : null;
    if (nav) {
      ev.preventDefault();
      const target = nav.dataset.pfs;
      if (P.embedded && window.RMHost && typeof RMHost.openPlatformSection === "function" && RMHost.openPlatformSection(target)) return;
      setSection(target);
      return;
    }
    const el = ev.target.closest ? ev.target.closest("[data-pfa]") : null;
    if (!el) return;
    ev.preventDefault();
    if (el.disabled) return;
    const act = el.dataset.pfa;
    try {
      await dispatch(act, el);
    } catch (e) {
      const text = errText(e);
      if (P.form) {
        P.form.busy = false;
        P.form.error = text;
        renderNow();
        return;
      }
      P.alert = { text, kind: "bad" };
      toast(text, "bad");
      renderNow();
    }
  }

  function onInput(ev) {
    const t = ev.target;
    if (!t) return;
    if (t.dataset && t.dataset.pfu) {
      P.draft[t.dataset.pfu] = t.type === "checkbox" ? t.checked : t.value;
      return;
    }
    const form = t.closest ? t.closest("form[data-pf-form]") : null;
    if (form && P.form && t.name) {
      P.form.values[t.name] = t.type === "checkbox" ? t.checked : t.value;
      if (P.form.error) P.form.error = "";
    }
  }

  function onChange(ev) {
    const t = ev.target;
    if (!t) return;
    if (t.dataset && t.dataset.pfi) {
      const f = t.files && t.files[0];
      P.local[t.dataset.pfi] = f ? { file: f, name: f.name, size: f.size } : null;
      if (P.section === "backups") { P.alert = null; renderNow(); }
      return;
    }
    if (t.dataset && t.dataset.pfu) {
      P.draft[t.dataset.pfu] = t.type === "checkbox" ? t.checked : t.value;
      if (t.hasAttribute && t.hasAttribute("data-pf-re")) renderNow();
      return;
    }
    const form = t.closest ? t.closest("form[data-pf-form]") : null;
    if (!form || !P.form) return;
    if (t.name) P.form.values[t.name] = t.type === "checkbox" ? t.checked : t.value;
    if (t.hasAttribute && t.hasAttribute("data-pf-re")) {
      collectForm(form);
      renderNow();
    }
  }

  async function onSubmit(ev) {
    const form = ev.target.closest ? ev.target.closest("form[data-pf-form]") : null;
    if (!form) return;
    ev.preventDefault();
    if (!P.form || P.form.busy || P.busy) return;
    collectForm(form);
    await submitForm();
  }

  /* ----------------------------------------------------------- form helpers */

  function fv(name) {
    if (!P.form || !P.form.values) return "";
    const v = P.form.values[name];
    return v === undefined || v === null ? "" : v;
  }

  function fb(name) {
    if (!P.form || !P.form.values) return false;
    const v = P.form.values[name];
    return v === true || v === "true" || v === 1 || v === "1" || v === "on";
  }

  function collectForm(form) {
    if (!P.form) return;
    const vals = P.form.values;
    form.querySelectorAll("input[name], select[name], textarea[name]").forEach(el => {
      if (el.type === "file") return;
      if (el.type === "checkbox") vals[el.name] = el.checked;
      else vals[el.name] = el.value;
    });
  }

  function inputAttrs(o) {
    o = o || {};
    const parts = [];
    if (o.placeholder) parts.push(`placeholder="${esc(o.placeholder)}"`);
    if (o.min !== undefined && o.min !== null) parts.push(`min="${esc(o.min)}"`);
    if (o.max !== undefined && o.max !== null) parts.push(`max="${esc(o.max)}"`);
    if (o.step !== undefined && o.step !== null) parts.push(`step="${esc(o.step)}"`);
    if (o.disabled) parts.push("disabled");
    if (o.re) parts.push("data-pf-re");
    if (o.autocomplete) parts.push(`autocomplete="${esc(o.autocomplete)}"`);
    return parts.length ? " " + parts.join(" ") : "";
  }

  function inp(name, label, o) {
    o = o || {};
    return `<label class="field${o.span ? " span-2" : ""}"><span>${esc(label)}</span><input type="${o.type || "text"}" name="${esc(name)}" value="${esc(fv(name))}"${inputAttrs(o)}></label>`;
  }

  function sel(name, label, options, o) {
    o = o || {};
    const cur = String(fv(name));
    const opts = options.map(x => {
      const value = typeof x === "string" ? x : x.value;
      const text = typeof x === "string" ? x : (x.label != null ? x.label : x.value);
      return `<option value="${esc(value)}"${String(value) === cur ? " selected" : ""}>${esc(text)}</option>`;
    }).join("");
    return `<label class="field${o.span ? " span-2" : ""}"><span>${esc(label)}</span><select name="${esc(name)}"${o.disabled ? " disabled" : ""}${o.re ? " data-pf-re" : ""}>${opts}</select></label>`;
  }

  function chk(name, label, o) {
    o = o || {};
    return `<label class="pf-check${o.span ? " span-2" : ""}"><input type="checkbox" name="${esc(name)}"${fb(name) ? " checked" : ""}${o.disabled ? " disabled" : ""}><span>${esc(label)}</span></label>`;
  }

  function ta(name, label, o) {
    o = o || {};
    return `<label class="field${o.span ? " span-2" : ""}"><span>${esc(label)}</span><textarea name="${esc(name)}"${o.cls ? ` class="${esc(o.cls)}"` : ""}${o.placeholder ? ` placeholder="${esc(o.placeholder)}"` : ""}${o.rows ? ` rows="${o.rows}"` : ""}${o.re ? " data-pf-re" : ""}>${esc(fv(name))}</textarea></label>`;
  }

  function formCard(fields) {
    const f = P.form;
    if (!f) return "";
    const busy = f.busy || P.busy;
    return `<form class="card pf-form-card" data-pf-form="${esc(f.kind)}" novalidate>
      <div class="card-head">
        <div>
          <h3>${icon("pencil")}<span>${esc(f.title || "Форма")}</span></h3>
          ${f.intro ? `<p class="pf-note">${esc(f.intro)}</p>` : ""}
        </div>
        <button type="button" class="icon-btn" data-pfa="form-cancel" title="Закрыть"${busy ? " disabled" : ""}>${icon("x")}</button>
      </div>
      <div class="pf-form-grid">${fields}</div>
      ${f.error ? `<div class="pf-form-error">${icon("triangle-alert")}<div>${esc(f.error)}</div></div>` : ""}
      <div class="pf-form-foot row">
        <button type="submit" class="btn primary"${busy ? " disabled" : ""}>${icon("save")}<span>${esc(f.submitLabel || (f.id ? "Сохранить" : "Создать"))}</span></button>
        <button type="button" class="btn ghost" data-pfa="form-cancel"${busy ? " disabled" : ""}>${icon("x")}<span>Отмена</span></button>
        ${busy ? `<span class="pf-note">Выполняется…</span>` : ""}
      </div>
    </form>`;
  }

  function openForm(kind, section, o) {
    o = o || {};
    P.alert = null;
    P.form = {
      kind: kind,
      section: section,
      id: o.id || "",
      title: o.title || "",
      intro: o.intro || "",
      submitLabel: o.submitLabel || "",
      values: Object.assign({}, o.values || {}),
      error: "",
      busy: false,
    };
    renderNow();
    const view = document.getElementById("view");
    if (view) {
      const first = view.querySelector('form[data-pf-form] input:not([type="checkbox"]):not([disabled]), form[data-pf-form] select, form[data-pf-form] textarea');
      if (first) { try { first.focus({ preventScroll: true }); } catch (e) {} }
    }
  }

  function formSlot(section) {
    return P.form && P.form.section === section ? renderForm() : "";
  }

  async function submitForm() {
    const f = P.form;
    if (!f || P.busy || P.busy) return;
    f.error = "";
    f.busy = true;
    renderNow();
    let res;
    try {
      res = await submitKind(f);
    } catch (e) {
      if (P.form === f) {
        f.busy = false;
        f.error = errText(e);
        renderNow();
      }
      return;
    }
    if (P.form === f) P.form = null;
    P.busy = false;
    if (res && res.alert) P.alert = res.alert;
    else P.alert = { text: (res && res.message) || "Готово", kind: "ok" };
    toast(P.alert.text, P.alert.kind || "ok");
    renderNow();
    const reload = (res && res.reload) || [f.section];
    const jobs = reload.map(sec => load(sec, { silent: true, noRender: true }));
    if (res && res.overview && reload.indexOf("overview") < 0 && P.section !== "overview") {
      jobs.push(load("overview", { silent: true, noRender: true }));
    }
    await Promise.all(jobs);
    if (P.section === f.section && isPlatformActive()) {
      P.pendingRender = false;
      renderNow();
    }
  }

  async function withBusy(fn) {
    if (P.busy) return;
    P.busy = true;
    try { return await fn(); }
    finally { P.busy = false; }
  }

  /* ------------------------------------------------------------- Overview */

  function navBtn(ico, label, section) {
    return `<button type="button" class="btn small" data-pfs="${esc(section)}">${icon(ico)}<span>${esc(label)}</span></button>`;
  }

  function subsystemSection(id) {
    switch (id) {
      case "platform": return "backups";
      case "security": return "security";
      case "matter-core": case "matter-bridge": case "matter-controller": return "matter";
      case "devices": return "devices";
      case "sensors": return "sensors";
      case "relays": return "relays";
      case "automation": return "automations";
      case "http": return "http";
      case "network": return "network";
      case "diagnostics": return "diagnostics";
      case "backup": return "backups";
      case "plugins": return "plugins";
      default: return "overview";
    }
  }

  function subsystemIcon(id) {
    switch (id) {
      case "platform": return "database";
      case "security": return "shield-check";
      case "matter-core": case "matter-bridge": case "matter-controller": return "sparkles";
      case "devices": return "plug";
      case "sensors": return "thermometer";
      case "relays": return "zap";
      case "automation": return "sparkles";
      case "http": return "globe";
      case "network": return "network";
      case "diagnostics": return "activity";
      case "backup": return "database";
      case "plugins": return "code-2";
      default: return "info";
    }
  }

  function renderOverview() {
    const head = sectionHead("Обзор платформы", "Сводное состояние всех подсистем Router Matter.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.overview;
    if (!d) return `${head}${secError("overview")}${loadingNote()}`;
    const c = d.counts || {};
    const m = d.matter || {};
    const actor = d.actor || {};
    const kpis = `<div class="pf-kpis">
      ${kpi(c.devices != null ? c.devices : "—", "Устройств", { nav: "devices" })}
      ${kpi(c.sensors != null ? c.sensors : "—", "Сенсоров", { nav: "sensors" })}
      ${kpi(c.relays != null ? c.relays : "—", "Реле", { nav: "relays" })}
      ${kpi(c.relayGroups != null ? c.relayGroups : "—", "Групп реле", { nav: "relays" })}
      ${kpi(c.automations != null ? c.automations : "—", "Автоматизаций", { nav: "automations" })}
      ${kpi(c.plugins != null ? c.plugins : "—", "Плагинов", { nav: "plugins" })}
      ${kpi(c.backups != null ? c.backups : "—", "Бэкапов", { nav: "backups" })}
      ${kpi(c.apiKeys != null ? c.apiKeys : "—", "API-ключей", { nav: "security" })}
      ${kpi(c.rooms != null ? c.rooms : "—", "Комнат", { nav: "devices" })}
      ${kpi(c.templates != null ? c.templates : "—", "Шаблонов", { nav: "devices" })}
    </div>`;

    const matterCard = `<div class="card">
      <div class="card-head">
        <h3>${icon("sparkles")}<span>Matter</span>${statusBadge(m.state || (m.enabled ? "unknown" : "disabled"))}</h3>
        <div class="pf-item-actions">${navBtn("sparkles", "Открыть Matter", "matter")}</div>
      </div>
      ${kvList([
        ["Включён", okBadge(!!m.enabled, "да", "нет"), true],
        ["Режим", m.mode || "—"],
        ["Процесс", okBadge(!!m.running, "запущен", "остановлен"), true],
        ["Commissioned", okBadge(!!m.commissioned, "да", "нет"), true],
        ["Узлов контроллера", m.controllerNodes != null ? String(m.controllerNodes) : "—"],
        ["Endpoints / Buttons / Actions / Filters", [c.endpoints, c.buttons, c.actions, c.filters].map(x => x != null ? x : "—").join(" / ")],
      ])}
    </div>`;

    const subs = Array.isArray(d.subsystems) ? d.subsystems : [];
    const subsCard = `<div class="card">
      <div class="card-head"><h3>${icon("cpu")}<span>Подсистемы (${subs.length})</span></h3></div>
      <div class="pf-list">${subs.map(s => `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${icon(subsystemIcon(s.id))}<span>${esc(s.name || s.id)}</span>${statusBadge(s.status)}</div>
          <div class="pf-item-actions">${navBtn("arrow-up", "Перейти", subsystemSection(s.id))}</div>
        </div>
        ${s.detail ? `<div class="pf-item-meta">${esc(s.detail)}</div>` : ""}
      </div>`).join("")}</div>
    </div>`;

    const sessionCard = `<div class="card">
      <div class="card-head"><h3>${icon("info")}<span>Сессия и хранилище</span></h3></div>
      ${kvList([
        ["Версия", d.version || "—"],
        ["Аптайм", duration(d.uptimeSec)],
        ["Время сервера", fmtTime(d.time)],
        ["Пользователь", (actor.name || "—") + " · роль " + (actor.role || "—") + (actor.via ? " · " + actor.via : "")],
        ["config.json", d.configPath || "—"],
        ["platform.json", d.platformPath || "—"],
      ])}
    </div>`;

    const warns = Array.isArray(d.warnings) ? d.warnings : [];
    const warnCard = warns.length ? `<div class="card">
      <div class="card-head"><h3>${icon("triangle-alert")}<span>Предупреждения (${warns.length})</span></h3></div>
      <div class="pf-list">${warns.map(w => `<div class="pf-alert">${icon("triangle-alert")}<div>${esc(w)}</div></div>`).join("")}</div>
    </div>` : "";

    return `${head}${secError("overview")}${kpis}
      <div class="pf-split">
        <div class="pf-list">${matterCard}${subsCard}</div>
        <div class="pf-list">${sessionCard}${warnCard}</div>
      </div>`;
  }

  /* -------------------------------------------------------------- Devices */

  function sampleDeviceJson() {
    return JSON.stringify({
      id: "",
      name: "Новое устройство",
      url: "http://192.168.1.50/api/state",
      method: "GET",
      intervalSec: 30,
      timeoutSec: 5,
      enabled: true,
      sensors: [
        { id: "temperature", name: "Температура", type: "temperature", unit: "celsius", format: "json", path: "temperature", fractionDigits: 1 },
      ],
      controls: [],
    }, null, 2);
  }

  function deviceJsonFields() {
    return `${ta("json", "JSON устройства (формат config.Device)", { span: true, cls: "pf-json", rows: 18 })}` +
      `<p class="pf-note span-2">id должен соответствовать [a-zA-Z0-9._-]; url — абсолютный http:// или https://. Сервер проверит конфигурацию (config.Validate) и вернёт список ошибок в details. Сенсоры типа number публикуются в Matter по unit (температура, %, давление, lux, мощность, напряжение, ток, частота, энергия, поток); без unit или с неподдерживаемой единицей — в skipped.</p>`;
  }

  function deviceMetaFields() {
    const d = P.data.devices || {};
    const rooms = (d.rooms || []).map(it => it.room || {}).filter(r => r.id);
    const roomOpts = [{ value: "", label: "— без комнаты —" }].concat(rooms.map(r => ({ value: r.id, label: (r.name || r.id) + " (" + r.id + ")" })));
    return `${sel("roomId", "Комната", roomOpts)}` +
      inp("driver", "Драйвер", { placeholder: "например, http-json" }) +
      inp("template", "Шаблон", { placeholder: "id шаблона" }) +
      inp("tags", "Теги (через запятую)", { span: true, placeholder: "кухня, климат" }) +
      ta("notes", "Заметки", { span: true, rows: 3 }) +
      chk("favorite", "Избранное", { span: true });
  }

  function roomFields() {
    return `${inp("id", "ID комнаты", { disabled: !!P.form.id, placeholder: "kitchen (пусто — сгенерировать)" })}` +
      inp("name", "Название", { placeholder: "Кухня" }) +
      inp("icon", "Иконка", { placeholder: "например, utensils" }) +
      ta("notes", "Заметки", { span: true, rows: 3 });
  }

  function tplFields() {
    return `${inp("id", "ID шаблона", { disabled: !!P.form.id, placeholder: "my-template (пусто — сгенерировать)" })}` +
      inp("name", "Название", { placeholder: "Мой шаблон" }) +
      ta("description", "Описание", { span: true, rows: 2 }) +
      inp("vendor", "Производитель", { placeholder: "Generic" }) +
      inp("model", "Модель", { placeholder: "HTTP JSON" }) +
      ta("definition", "Определение (config.Device, JSON)", { span: true, cls: "pf-json", rows: 16 }) +
      `<p class="pf-note span-2">Встроенные шаблоны (builtin-*) доступны только для чтения; для изменения создайте пользовательскую копию.</p>`;
  }

  function tplDeviceFields() {
    return `${inp("id", "ID устройства", { placeholder: "пусто — id из шаблона или dev_*" })}` +
      inp("name", "Название", { placeholder: "пусто — из шаблона" }) +
      inp("url", "URL опроса", { span: true, placeholder: "http://192.168.1.50/api/state" }) +
      sel("method", "HTTP-метод", [{ value: "", label: "как в шаблоне" }, { value: "GET", label: "GET" }, { value: "POST", label: "POST" }]) +
      inp("intervalSec", "Интервал, с (≥ 5)", { type: "number", min: 5, placeholder: "как в шаблоне" }) +
      inp("timeoutSec", "Таймаут, с (1..120)", { type: "number", min: 1, max: 120, placeholder: "как в шаблоне" }) +
      chk("enabled", "Включено", { span: true });
  }

  function sensorFields() {
    return `${inp("scale", "Масштаб (scale)", { type: "number", step: "any" })}${inp("offset", "Смещение (offset)", { type: "number", step: "any" })}${inp("min", "Минимум (min)", { type: "number", step: "any", placeholder: "пусто — не менять" })}${inp("max", "Максимум (max)", { type: "number", step: "any", placeholder: "пусто — не менять" })}${inp("fractionDigits", "Дробных знаков (0..10)", { type: "number", min: 0, max: 10 })}${inp("unit", "Единица измерения", { placeholder: "celsius" })}${inp("name", "Название сенсора", { span: true })}
      <p class="pf-note span-2">scale, offset и fractionDigits передаются всегда; min/max — только если заполнены (очистить min/max через форму нельзя, сервер не поддерживает null). Пустые unit/name очищают поле. Для type=number единица unit обязательна для публикации в Matter: °C/°F/K, %, hPa/kPa/Pa/bar/psi/..., lux, W/kW/mW/MW, V/mV/kV, A/mA/kA, Hz/kHz, Wh/kWh/mWh/MWh, m3/h, l/min, l/s, m3/s, gpm, gph.</p>`;
  }

  function renderDevices() {
    const head = sectionHead("Устройства, комнаты и шаблоны", "Device Manager: настроенные устройства, комнаты и переиспользуемые шаблоны устройств.",
      (canOperate() ? btn("plus", "Новое устройство", "device-new", "primary") : "") + btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.devices;
    if (!d) return `${head}${secError("devices")}${loadingNote()}`;
    const tabs = `<div class="pf-subnav">
      <button type="button" class="pf-pill sm${P.ui.devTab === "devices" ? " active" : ""}" data-pfa="pf-tab" data-key="devTab" data-val="devices">${icon("plug")}<span>Устройства (${(d.items || []).length})</span></button>
      <button type="button" class="pf-pill sm${P.ui.devTab === "rooms" ? " active" : ""}" data-pfa="pf-tab" data-key="devTab" data-val="rooms">${icon("layout-dashboard")}<span>Комнаты (${(d.rooms || []).length})</span></button>
      <button type="button" class="pf-pill sm${P.ui.devTab === "templates" ? " active" : ""}" data-pfa="pf-tab" data-key="devTab" data-val="templates">${icon("memory-stick")}<span>Шаблоны (${(d.templates || []).length})</span></button>
    </div>`;
    let body;
    if (P.ui.devTab === "rooms") body = renderRoomsTab(d);
    else if (P.ui.devTab === "templates") body = renderTemplatesTab(d);
    else body = renderDevicesTab(d);
    return `${head}${formSlot("devices")}${tabs}${secError("devices")}${body}`;
  }

  function renderDevicesTab(d) {
    const items = d.items || [];
    if (!items.length) return emptyNote("Устройства не настроены. Создайте устройство вручную (JSON) или из шаблона.");
    const roomsById = {};
    (d.rooms || []).forEach(r => { if (r && r.room) roomsById[r.room.id] = r.room; });
    return `<div class="pf-list">${items.map(it => {
      const dev = it.device || {};
      const meta = it.meta || {};
      const st = it.status || {};
      const room = meta.roomId ? roomsById[meta.roomId] : null;
      const enabled = dev.enabled !== false;
      const healthy = !st.lastError;
      const sensors = Array.isArray(dev.sensors) ? dev.sensors.length : 0;
      const controls = Array.isArray(dev.controls) ? dev.controls.length : 0;
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">
            ${dot(enabled ? (healthy ? "ok" : "bad") : "")}
            <span>${esc(dev.name || dev.id || "—")}</span>
            <span class="pf-item-sub">${esc(dev.id || "")}</span>
            ${enabled ? "" : badge("disabled", "")}
            ${st.lastError ? badge("ошибка опроса", "bad") : (st.lastRun ? badge("опрос ок", "ok") : "")}
            ${meta.favorite ? badge("избранное", "accent") : ""}
          </div>
          ${canOperate() ? `<div class="pf-item-actions">
            ${btn("pencil", "Изменить", "device-edit", "ghost", `data-id="${esc(dev.id)}"`)}
            ${btn("settings", "Метаданные", "device-meta", "ghost", `data-id="${esc(dev.id)}"`)}
            ${btn("trash-2", "Удалить", "device-del", "danger", `data-id="${esc(dev.id)}"`)}
          </div>` : ""}
        </div>
        <div class="pf-item-meta pf-wrap-any">
          URL: ${esc(dev.url || "—")} · метод ${esc(dev.method || "GET")} · интервал ${esc(dev.intervalSec || 60)} с · таймаут ${esc(dev.timeoutSec || 5)} с · сенсоров: ${sensors} · контролов: ${controls}${room ? " · комната: " + esc(room.name || room.id) : (meta.roomId ? " · комната: " + esc(meta.roomId) : "")}${meta.template ? " · шаблон: " + esc(meta.template) : ""}${meta.driver ? " · драйвер: " + esc(meta.driver) : ""}
        </div>
        ${Array.isArray(meta.tags) && meta.tags.length ? `<div class="pf-item-meta">Теги: ${meta.tags.map(t => badge(t, "")).join(" ")}</div>` : ""}
        ${meta.notes ? `<div class="pf-item-meta">Заметки: ${esc(meta.notes)}</div>` : ""}
        <div class="pf-item-meta">Последний опрос: ${st.lastRun ? esc(fmtTime(st.lastRun)) + " (" + esc(fmtAgo(st.lastRun)) + ")" : "—"}${st.lastMs ? " · " + esc(st.lastMs) + " мс" : ""}${st.lastError ? " · ошибка: " + esc(st.lastError) : ""}</div>
      </div>`;
    }).join("")}</div>`;
  }

  function renderRoomsTab(d) {
    const top = `<div class="row between"><span class="pf-note">Комнаты хранятся в data/platform.json и используются для группировки устройств и сенсоров.</span>${canOperate() ? btn("plus", "Новая комната", "room-new", "primary") : ""}</div>`;
    if (d.roomsError) return `${top}${errorNote("Комнаты: " + d.roomsError)}`;
    const rooms = d.rooms || [];
    if (!rooms.length) return `${top}${emptyNote("Комнат пока нет.")}`;
    const list = rooms.map(it => {
      const room = it.room || {};
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${icon("layout-dashboard")}<span>${esc(room.name || room.id)}</span><span class="pf-item-sub">${esc(room.id)}</span>${badge("устройств: " + (it.devices || 0), "")}</div>
          ${canOperate() ? `<div class="pf-item-actions">
            ${btn("pencil", "Изменить", "room-edit", "ghost", `data-id="${esc(room.id)}"`)}
            ${btn("trash-2", "Удалить", "room-del", "danger", `data-id="${esc(room.id)}"`)}
          </div>` : ""}
        </div>
        ${room.notes ? `<div class="pf-item-meta">${esc(room.notes)}</div>` : ""}
        <div class="pf-item-meta">${room.icon ? "Иконка: " + esc(room.icon) + " · " : ""}создана ${esc(fmtTime(room.createdAt))}${room.updatedAt ? " · изменена " + esc(fmtTime(room.updatedAt)) : ""}</div>
      </div>`;
    }).join("");
    return `${top}<div class="pf-list">${list}</div>`;
  }

  function renderTemplatesTab(d) {
    const top = `<div class="row between"><span class="pf-note">Встроенные шаблоны (builtin-*) доступны только для чтения; из любого шаблона можно создать устройство.</span>${canOperate() ? btn("plus", "Новый шаблон", "tpl-new", "primary") : ""}</div>`;
    if (d.templatesError) return `${top}${errorNote("Шаблоны: " + d.templatesError)}`;
    const list = (d.templates || []).map(it => {
      const tpl = it.template || {};
      const builtin = !!it.builtin;
      const def = tpl.definition || {};
      const sensors = Array.isArray(def.sensors) ? def.sensors.length : 0;
      const controls = Array.isArray(def.controls) ? def.controls.length : 0;
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${icon("memory-stick")}<span>${esc(tpl.name || tpl.id)}</span><span class="pf-item-sub">${esc(tpl.id)}</span>${builtin ? badge("встроенный", "accent") : badge("пользовательский", "")}</div>
          ${canOperate() ? `<div class="pf-item-actions">
            ${btn("plus", "Создать устройство", "tpl-use", "primary", `data-id="${esc(tpl.id)}"`)}
            ${builtin ? "" : btn("pencil", "Изменить", "tpl-edit", "ghost", `data-id="${esc(tpl.id)}"`)}
            ${builtin ? "" : btn("trash-2", "Удалить", "tpl-del", "danger", `data-id="${esc(tpl.id)}"`)}
          </div>` : ""}
        </div>
        ${tpl.description ? `<div class="pf-item-meta">${esc(tpl.description)}</div>` : ""}
        <div class="pf-item-meta">${tpl.vendor ? "Производитель: " + esc(tpl.vendor) + " · " : ""}${tpl.model ? "Модель: " + esc(tpl.model) + " · " : ""}сенсоров: ${sensors} · контролов: ${controls}${def.url ? " · URL по умолчанию: " + esc(def.url) : ""}</div>
      </div>`;
    }).join("");
    return `${top}<div class="pf-list">${list || emptyNote("Шаблонов нет.")}</div>`;
  }

  /* -------------------------------------------------------------- Sensors */

  function renderHistoryCard() {
    const h = P.local.hist;
    const r = h.result || {};
    const st = r.stats || {};
    const avg = st.avg != null && isFinite(Number(st.avg)) ? Number(st.avg).toFixed(3) : "—";
    const rows = kvList([
      ["Topic", r.topic || h.topic || "—"],
      ["Точек всего", r.total != null ? String(r.total) : "—"],
      ["Возвращено", r.returned != null ? String(r.returned) : "—"],
      ["Прорежено", r.downsampled ? "да" : "нет"],
      ["Интервал", (r.from ? fmtTime(r.from) : "—") + " — " + (r.to ? fmtTime(r.to) : "—")],
      ["min / max / avg", valText(st.min) + " / " + valText(st.max) + " / " + avg],
      ["first / last", valText(st.first) + " / " + valText(st.last)],
    ]);
    const samples = Array.isArray(r.samples) ? r.samples.slice().reverse() : [];
    const tableRows = samples.slice(0, 100).map(s => `<tr><td>${esc(fmtTime(s.ts))}</td><td>${esc(valText(s.value))}</td></tr>`).join("");
    const table = samples.length
      ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Время</th><th>Значение</th></tr></thead><tbody>${tableRows}</tbody></table></div>`
      : `<div class="empty">Точек истории нет.</div>`;
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("activity")}<span>История: ${esc(h.device)}.${esc(h.sensor)}</span></h3>
        <button type="button" class="icon-btn" data-pfa="hist-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${rows}
      ${table}
      ${samples.length > 100 ? `<p class="pf-note">Показаны последние 100 из ${samples.length} точек (новые сверху).</p>` : ""}
    </div>`;
  }

  function renderSensors() {
    const head = sectionHead("Сенсоры", "Sensor Engine: текущие значения, калибровка (scale/offset/min/max/дробные) и история из state store.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.sensors;
    if (!d) return `${head}${secError("sensors")}${loadingNote()}`;
    const items = (d.sensors || []).map(row => {
      const s = row.sensor || {};
      const valueText = s.known ? (s.value === undefined || s.value === null ? "—" : fmtValue(s.value)) : "нет данных";
      const unit = s.unit ? " " + s.unit : "";
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${dot(s.known ? "ok" : "warn")}<span>${esc(s.name || s.sensor)}</span><span class="pf-item-sub">${esc(s.device)}.${esc(s.sensor)}</span>${badge(s.type || "—", "")}${row.room ? badge("комната: " + row.room, "") : ""}</div>
          <div class="pf-item-actions">
            ${canOperate() ? btn("sliders-horizontal", "Калибровка", "sensor-edit", "ghost", `data-device="${esc(s.device)}" data-sensor="${esc(s.sensor)}"`) : ""}
            ${btn("activity", "История", "sensor-history", "ghost", `data-device="${esc(s.device)}" data-sensor="${esc(s.sensor)}"`)}
          </div>
        </div>
        <div class="pf-item-meta pf-wrap-any">
          Значение: <strong>${esc(valueText)}${esc(unit)}</strong> · topic <code>${esc(s.topic || "")}</code>
          · scale ${esc(s.scale)} · offset ${esc(s.offset)} · min ${s.min != null ? esc(s.min) : "—"} · max ${s.max != null ? esc(s.max) : "—"} · дробных ${s.fractionDigits != null ? esc(s.fractionDigits) : "—"}
          ${s.ts ? " · обновлён " + esc(fmtTime(s.ts)) + " (" + esc(fmtAgo(s.ts)) + ")" : ""}
        </div>
      </div>`;
    }).join("");
    return `${head}${formSlot("sensors")}${secError("sensors")}${P.local.hist ? renderHistoryCard() : ""}<div class="pf-list">${items || emptyNote("Сенсоров нет. Добавьте sensors в устройства.")}</div>`;
  }

  /* --------------------------------------------------------------- Relays */

  function renderRelayGroupsTab(d) {
    const top = `<div class="row between"><span class="pf-note">Группа переключает несколько контролов вместе; инверсия использует последнее известное состояние каждого реле.</span>${canOperate() ? btn("plus", "Новая группа", "rgroup-new", "primary") : ""}</div>`;
    const groups = d.groups || [];
    const list = groups.map(g => `<div class="pf-item">
      <div class="pf-item-head">
        <div class="pf-item-title">${icon("zap")}<span>${esc(g.name || g.id)}</span><span class="pf-item-sub">${esc(g.id)}</span>${badge("участников: " + ((g.members || []).length), "")}</div>
        ${canOperate() ? `<div class="pf-item-actions">
          ${btn("circle-check", "Вкл", "rgroup-switch", "ghost", `data-id="${esc(g.id)}" data-val="on"`)}
          ${btn("x", "Выкл", "rgroup-switch", "ghost", `data-id="${esc(g.id)}" data-val="off"`)}
          ${btn("rotate-cw", "Инверсия", "rgroup-switch", "primary", `data-id="${esc(g.id)}" data-val="toggle"`)}
          ${btn("pencil", "Изменить", "rgroup-edit", "ghost", `data-id="${esc(g.id)}"`)}
          ${btn("trash-2", "Удалить", "rgroup-del", "danger", `data-id="${esc(g.id)}"`)}
        </div>` : ""}
      </div>
      <div class="pf-item-meta pf-wrap-any">${(g.members || []).map(m => `<code>${esc(m.device)}.${esc(m.control)}</code>`).join(" ") || "нет участников"}</div>
    </div>`).join("");
    return `${top}<div class="pf-list">${list || emptyNote("Групп реле пока нет.")}</div>`;
  }

  function renderGroupResult() {
    const r = P.local.rgroupResult || {};
    const rows = (r.results || []).map(m => `<tr><td>${esc(m.device)}.${esc(m.control)}</td><td>${okBadge(m.ok)}</td><td>${esc(valText(m.value))}</td><td>${esc(m.error || "")}</td></tr>`).join("");
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("zap")}<span>Результат группы ${esc(r.groupId || "")}</span>${okBadge(r.ok, "успешно", "с ошибками")}${badge("значение: " + valText(r.value), "")}</h3>
        <button type="button" class="icon-btn" data-pfa="rgroup-result-close" title="Закрыть">${icon("x")}</button>
      </div>
      <div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Контрол</th><th>OK</th><th>Значение</th><th>Ошибка</th></tr></thead><tbody>${rows || ""}</tbody></table></div>
    </div>`;
  }

  function renderRelays() {
    const head = sectionHead("Реле и группы", "Relay Engine: переключение контролов устройств и групп реле.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.relays;
    if (!d) return `${head}${secError("relays")}${loadingNote()}`;
    const tabs = `<div class="pf-subnav">
      <button type="button" class="pf-pill sm${P.ui.relayTab === "relays" ? " active" : ""}" data-pfa="pf-tab" data-key="relayTab" data-val="relays">${icon("zap")}<span>Реле (${(d.relays || []).length})</span></button>
      <button type="button" class="pf-pill sm${P.ui.relayTab === "groups" ? " active" : ""}" data-pfa="pf-tab" data-key="relayTab" data-val="groups">${icon("list")}<span>Группы (${(d.groups || []).length})</span></button>
    </div>`;
    let body;
    if (P.ui.relayTab === "groups") body = renderRelayGroupsTab(d);
    else {
      const rows = (d.relays || []).map(r => `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${dot(r.known ? (r.on ? "ok" : "") : "warn")}<span>${esc(r.name || r.control)}</span><span class="pf-item-sub">${esc(r.device)}.${esc(r.control)}</span>${badge(r.on ? "включено" : "выключено", r.on ? "ok" : "")}${r.readback ? badge("readback", "") : ""}${r.known ? "" : badge("нет данных", "warn")}</div>
          <div class="pf-item-actions">
            ${canOperate() ? btn("circle-check", "Вкл", "relay-set", "ghost", `data-device="${esc(r.device)}" data-control="${esc(r.control)}" data-on="1"`) : ""}
            ${canOperate() ? btn("x", "Выкл", "relay-set", "ghost", `data-device="${esc(r.device)}" data-control="${esc(r.control)}" data-on="0"`) : ""}
            ${canOperate() ? btn("rotate-cw", "Переключить", "relay-toggle", "primary", `data-device="${esc(r.device)}" data-control="${esc(r.control)}"`) : ""}
          </div>
        </div>
        <div class="pf-item-meta pf-wrap-any">topic <code>${esc(r.topic || "")}</code> · значение: ${esc(valText(r.value))} · тип ${esc(r.type || "—")} · устройство ${esc(r.deviceName || r.device)}${r.roomId ? " · комната " + esc(r.roomId) : ""}</div>
      </div>`).join("");
      body = `<div class="pf-list">${rows || emptyNote("Контролы не найдены. Добавьте controls в устройства.")}</div>`;
    }
    return `${head}${formSlot("relays")}${tabs}${secError("relays")}${P.local.rgroupResult ? renderGroupResult() : ""}${body}`;
  }

  /* ---------------------------------------------------------- Automations */

  function triggerSummary(tr) {
    if (!tr) return "";
    if (tr.type === "schedule") {
      let s = tr.everySec ? "каждые " + tr.everySec + " с" : "в " + (tr.at || "?");
      if (Array.isArray(tr.days) && tr.days.length) s += " (дни: " + tr.days.join(",") + ")";
      return s;
    }
    if (tr.type === "state") {
      const c = tr.condition || {};
      if ((Array.isArray(c.all) && c.all.length) || (Array.isArray(c.any) && c.any.length)) return "state: составное условие";
      return "state: " + (c.topic || "?") + " " + (c.op || "eq") + " " + valText(c.value);
    }
    return tr.type || "?";
  }

  function stepSummary(st) {
    if (!st) return "";
    if (st.http) return "http " + (st.http.method || "GET") + " " + (st.http.url || "");
    if (st.set) return "set " + (st.set.topic || "") + " = " + (st.set.valueFrom ? "из " + st.set.valueFrom : valText(st.set.value));
    if (st.action) return "action " + st.action;
    return "?";
  }

  function runStepSummary(s) {
    if (!s) return "";
    const target = s.topic || s.action || "";
    return (s.kind || "") + (target ? " " + target : "") + " " + (s.ok ? "ok" : "ошибка") + (s.error ? ": " + s.error : "");
  }

  function renderRunRecord(r, title, closeAct) {
    const steps = (r.steps || []).map(s => `<tr><td>${esc(s.kind || "")}</td><td>${esc(s.action || "—")}</td><td>${esc(s.topic || "—")}</td><td>${okBadge(s.ok)}</td><td>${esc(s.code != null ? s.code : "—")}</td><td>${esc(s.ms != null ? s.ms + " мс" : "—")}</td><td>${esc(s.error || "")}</td></tr>`).join("");
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("play")}<span>${esc(title || "Выполнение")}</span>${okBadge(r.ok, "успешно", "ошибка")}${badge("trigger: " + (r.trigger || "—"), "")}</h3>
        ${closeAct ? `<button type="button" class="icon-btn" data-pfa="${esc(closeAct)}" title="Закрыть">${icon("x")}</button>` : ""}
      </div>
      ${kvList([
        ["Автоматизация", (r.name ? r.name + " (" + r.automationId + ")" : (r.automationId || "—"))],
        ["Время", r.ts ? fmtTime(r.ts) + " (" + fmtAgo(r.ts) + ")" : "—"],
        ["Длительность", r.ms != null ? r.ms + " мс" : "—"],
        ["Триггер", r.topic ? r.topic + " = " + valText(r.value) : (r.trigger || "—")],
        ["Ошибка", r.error || "—"],
      ])}
      ${steps ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Шаг</th><th>Action</th><th>Topic</th><th>OK</th><th>Код</th><th>Время</th><th>Ошибка</th></tr></thead><tbody>${steps}</tbody></table></div>` : note("Шаги не выполнялись.")}
    </div>`;
  }

  function renderRunsCard(d) {
    if (d.runsError) return errorNote("Журнал запусков: " + d.runsError);
    const runs = (d.runs || []).slice(0, 30);
    const rows = runs.map(r => `<tr>
      <td>${esc(fmtTime(r.ts))}</td>
      <td>${esc(r.name || r.automationId || "—")}</td>
      <td>${esc(r.trigger || "—")}</td>
      <td>${okBadge(r.ok)}</td>
      <td>${esc(r.ms != null ? r.ms + " мс" : "—")}</td>
      <td class="pf-wrap-any">${esc(r.error || (r.steps || []).map(runStepSummary).join("; ") || "—")}</td>
    </tr>`).join("");
    return `<div class="card">
      <div class="card-head"><h3>${icon("clock")}<span>Журнал запусков (${runs.length})</span></h3></div>
      ${runs.length ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Когда</th><th>Автоматизация</th><th>Триггер</th><th>OK</th><th>Время</th><th>Детали</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("Запусков ещё не было.")}
    </div>`;
  }

  function renderAutomations() {
    const head = sectionHead("Автоматизации", "Automation Engine: правила state/schedule → шаги action/http/set, ручной запуск и журнал выполнений.",
      (canOperate() ? btn("plus", "Новая автоматизация", "auto-new", "primary") : "") + btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.automations;
    if (!d) return `${head}${secError("automations")}${loadingNote()}`;
    const list = (d.automations || []).map(a => `<div class="pf-item">
      <div class="pf-item-head">
        <div class="pf-item-title">${icon("sparkles")}<span>${esc(a.name || a.id)}</span><span class="pf-item-sub">${esc(a.id)}</span>${a.enabled ? badge("включена", "ok") : badge("выключена", "")}${a.lastRun ? (a.lastOk ? badge("последний запуск ок", "ok") : badge("последний запуск с ошибкой", "bad")) : ""}</div>
        ${canOperate() ? `<div class="pf-item-actions">
          ${btn("play", "Запустить", "auto-run", "primary", `data-id="${esc(a.id)}"`)}
          ${btn("pencil", "Изменить", "auto-edit", "ghost", `data-id="${esc(a.id)}"`)}
          ${btn("trash-2", "Удалить", "auto-del", "danger", `data-id="${esc(a.id)}"`)}
        </div>` : ""}
      </div>
      <div class="pf-item-meta pf-wrap-any">Триггеры: ${(a.triggers || []).map(t => `<code>${esc(triggerSummary(t))}</code>`).join(", ") || "—"}</div>
      <div class="pf-item-meta pf-wrap-any">Шаги: ${(a.do || []).map(s => `<code>${esc(stepSummary(s))}</code>`).join(", ") || "—"}</div>
      <div class="pf-item-meta pf-wrap-any">Запусков: ${a.runCount || 0}${a.lastRun ? " · последний: " + esc(fmtTime(a.lastRun)) + " (" + esc(fmtAgo(a.lastRun)) + ")" : ""}${a.forMs ? " · forMs: " + esc(a.forMs) : ""}${a.cooldownMs ? " · cooldownMs: " + esc(a.cooldownMs) : ""}${a.lastError ? " · ошибка: " + esc(a.lastError) : ""}${a.description ? " · " + esc(a.description) : ""}</div>
    </div>`).join("");
    const last = P.local.lastRun ? renderRunRecord(P.local.lastRun, "Последний ручной запуск", "auto-run-close") : "";
    return `${head}${formSlot("automations")}${secError("automations")}${last}
      <div class="card">
        <div class="card-head"><h3>${icon("sparkles")}<span>Автоматизации (${(d.automations || []).length})</span></h3></div>
        <div class="pf-list">${list || emptyNote("Автоматизаций пока нет.")}</div>
      </div>
      ${renderRunsCard(d)}`;
  }

  function autoTriggerRow(i) {
    const type = fv("tr." + i + ".type") || "state";
    const headRow = `<div class="pf-item-head">
        <div class="pf-item-title">${icon("sparkles")}<span>Триггер ${i + 1}</span></div>
        <div class="pf-item-actions"><button type="button" class="btn ghost small" data-pfa="auto-tr-del" data-index="${i}">${icon("trash-2")}<span>Удалить триггер</span></button></div>
      </div>`;
    const typeField = sel("tr." + i + ".type", "Тип триггера", [
      { value: "state", label: "state — условие на topic" },
      { value: "schedule", label: "schedule — расписание" },
    ], { re: true });
    let inner;
    if (type === "schedule") {
      inner = `<div class="pf-form-grid">
        ${inp("tr." + i + ".everySec", "Каждые N секунд (≤ 604800)", { type: "number", min: 1, max: 604800 })}
        ${inp("tr." + i + ".at", "Или ежедневно в HH:MM", { placeholder: "07:30" })}
        ${inp("tr." + i + ".days", "Дни недели (0..6 через запятую; 0 = воскресенье)", { span: true, placeholder: "1,2,3,4,5" })}
      </div>`;
    } else {
      inner = `<div class="pf-form-grid">
        ${inp("tr." + i + ".raw", "Составное условие (JSON, необязательно)", { span: true, placeholder: '{"all":[{"topic":"...","op":"eq","value":1}]}' })}
        ${inp("tr." + i + ".topic", "Topic", { placeholder: "router.ext.device.sensor" })}
        ${sel("tr." + i + ".op", "Оператор", ["eq", "ne", "gt", "gte", "lt", "lte", "contains", "regex", "exists", "changed"])}
        ${inp("tr." + i + ".value", "Значение (JSON-литерал или строка)", { span: true, placeholder: "true / 21.5 / текст" })}
      </div>
      <p class="pf-note">Если заполнено «составное условие» (all / any), поля topic/op/value игнорируются.</p>`;
    }
    return `<div class="pf-item span-2">${headRow}<div class="pf-form-grid">${typeField}</div>${inner}</div>`;
  }

  function autoStepRow(i) {
    const type = fv("st." + i + ".type") || "action";
    const headRow = `<div class="pf-item-head">
        <div class="pf-item-title">${icon("terminal")}<span>Шаг ${i + 1}</span></div>
        <div class="pf-item-actions"><button type="button" class="btn ghost small" data-pfa="auto-st-del" data-index="${i}">${icon("trash-2")}<span>Удалить шаг</span></button></div>
      </div>`;
    const typeField = sel("st." + i + ".type", "Тип шага", [
      { value: "action", label: "action — внешнее действие из config.actions" },
      { value: "http", label: "http — HTTP-запрос" },
      { value: "set", label: "set — записать значение в state" },
    ], { re: true });
    let inner;
    if (type === "http") {
      inner = `<div class="pf-form-grid">
        ${sel("st." + i + ".http.method", "Метод", ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"])}
        ${inp("st." + i + ".http.url", "URL", { placeholder: "http://192.168.1.10/relay/on" })}
        ${ta("st." + i + ".http.headers", "Заголовки (Имя: значение, построчно)", { span: true, rows: 2, placeholder: "Content-Type: application/json" })}
        ${ta("st." + i + ".http.body", "Тело (JSON или строка)", { span: true, rows: 3, placeholder: '{"on":true}' })}
        ${inp("st." + i + ".http.timeoutMs", "Таймаут, мс", { type: "number", min: 100, max: 120000 })}
      </div>`;
    } else if (type === "set") {
      inner = `<div class="pf-form-grid">
        ${inp("st." + i + ".set.topic", "Topic", { placeholder: "router.ext.demo.state" })}
        ${inp("st." + i + ".set.valueFrom", "Или valueFrom (topic-источник)", { placeholder: "router.ext.dev.sensor" })}
        ${inp("st." + i + ".set.value", "Значение (JSON-литерал или строка)", { span: true, placeholder: "true / 1 / текст" })}
      </div>`;
    } else {
      inner = `<div class="pf-form-grid">
        ${inp("st." + i + ".action", "Имя action из config.actions", { placeholder: "notify" })}
        ${ta("st." + i + ".params", "Параметры (key=value построчно)", { span: true, rows: 2, placeholder: "text=Привет" })}
      </div>`;
    }
    return `<div class="pf-item span-2">${headRow}<div class="pf-form-grid">${typeField}</div>${inner}</div>`;
  }

  function autoFormFields() {
    const trCount = toInt(fv("trCount"), 0);
    const stCount = toInt(fv("stCount"), 0);
    const trs = [];
    for (let i = 0; i < trCount; i++) trs.push(autoTriggerRow(i));
    const sts = [];
    for (let i = 0; i < stCount; i++) sts.push(autoStepRow(i));
    return `${inp("id", "ID автоматизации", { disabled: !!P.form.id, placeholder: "auto1 (пусто — сгенерировать)" })}
      ${inp("name", "Название", { placeholder: "Например, Свет по датчику" })}
      ${ta("description", "Описание", { span: true, rows: 2 })}
      ${inp("forMs", "forMs — условие должно держаться, мс", { type: "number", min: 0, placeholder: "0" })}
      ${inp("cooldownMs", "cooldownMs — пауза между запусками, мс", { type: "number", min: 0, placeholder: "0" })}
      ${chk("enabled", "Включена", { span: true })}
      <div class="span-2"><hr class="pf-sep"></div>
      <div class="span-2 pf-item-title">${icon("sparkles")}<span>Триггеры (${trCount})</span></div>
      ${trs.join("")}
      <div class="span-2"><button type="button" class="btn small" data-pfa="auto-tr-add">${icon("plus")}<span>Добавить триггер</span></button></div>
      <div class="span-2"><hr class="pf-sep"></div>
      <div class="span-2 pf-item-title">${icon("list")}<span>Шаги (${stCount})</span></div>
      ${sts.join("")}
      <div class="span-2"><button type="button" class="btn small" data-pfa="auto-st-add">${icon("plus")}<span>Добавить шаг</span></button></div>
      <p class="pf-note span-2">Шаги: action — имя из config.actions; http — запрос (тело JSON или строка); set — запись в state (значение — JSON-литерал true/false/число/объект или строка). Расписание: ровно одно из everySec (≤ 604800) или at (HH:MM).</p>`;
  }

  function autoFormValues(a) {
    a = a || {};
    const v = {
      id: a.id || "",
      name: a.name || "",
      description: a.description || "",
      enabled: a.enabled !== false,
      forMs: a.forMs ? String(a.forMs) : "",
      cooldownMs: a.cooldownMs ? String(a.cooldownMs) : "",
      trCount: "0",
      stCount: "0",
    };
    const trs = Array.isArray(a.triggers) ? a.triggers : [];
    trs.forEach((tr, i) => {
      if (tr && tr.type === "schedule") {
        v["tr." + i + ".type"] = "schedule";
        v["tr." + i + ".everySec"] = tr.everySec ? String(tr.everySec) : "";
        v["tr." + i + ".at"] = tr.at || "";
        v["tr." + i + ".days"] = Array.isArray(tr.days) ? tr.days.join(",") : "";
      } else {
        v["tr." + i + ".type"] = "state";
        v["tr." + i + ".op"] = "eq";
        const c = (tr && tr.condition) || {};
        if ((Array.isArray(c.all) && c.all.length) || (Array.isArray(c.any) && c.any.length)) {
          v["tr." + i + ".raw"] = JSON.stringify(c, null, 2);
        } else {
          v["tr." + i + ".topic"] = c.topic || "";
          v["tr." + i + ".op"] = c.op || "eq";
          v["tr." + i + ".value"] = c.value === undefined ? "" : (typeof c.value === "string" ? c.value : JSON.stringify(c.value));
        }
      }
    });
    v.trCount = String(trs.length);
    const steps = Array.isArray(a.do) ? a.do : [];
    steps.forEach((st, i) => {
      st = st || {};
      if (st.http) {
        v["st." + i + ".type"] = "http";
        v["st." + i + ".http.method"] = st.http.method || "GET";
        v["st." + i + ".http.url"] = st.http.url || "";
        v["st." + i + ".http.headers"] = st.http.headers
          ? Object.keys(st.http.headers).map(k => k + ": " + st.http.headers[k]).join("\n") : "";
        v["st." + i + ".http.body"] = st.http.body === undefined || st.http.body === null
          ? "" : (typeof st.http.body === "string" ? st.http.body : JSON.stringify(st.http.body));
        v["st." + i + ".http.timeoutMs"] = st.http.timeoutMs ? String(st.http.timeoutMs) : "";
      } else if (st.set) {
        v["st." + i + ".type"] = "set";
        v["st." + i + ".set.topic"] = st.set.topic || "";
        v["st." + i + ".set.valueFrom"] = st.set.valueFrom || "";
        v["st." + i + ".set.value"] = st.set.value === undefined ? "" : (typeof st.set.value === "string" ? st.set.value : JSON.stringify(st.set.value));
      } else {
        v["st." + i + ".type"] = "action";
        v["st." + i + ".action"] = st.action || "";
        v["st." + i + ".params"] = st.params
          ? Object.keys(st.params).map(k => k + "=" + st.params[k]).join("\n") : "";
      }
    });
    v.stCount = String(steps.length);
    return v;
  }

  function buildAutomation() {
    const v = P.form.values;
    const out = {
      id: trim(v.id),
      name: trim(v.name),
      description: trim(v.description),
      enabled: !!v.enabled,
      triggers: [],
      do: [],
    };
    if (has(v.forMs)) out.forMs = Math.max(0, toInt(v.forMs, 0));
    if (has(v.cooldownMs)) out.cooldownMs = Math.max(0, toInt(v.cooldownMs, 0));
    const trCount = toInt(v.trCount, 0);
    for (let i = 0; i < trCount; i++) {
      const type = v["tr." + i + ".type"] || "state";
      if (type === "schedule") {
        const tr = { type: "schedule" };
        if (has(v["tr." + i + ".everySec"])) tr.everySec = toInt(v["tr." + i + ".everySec"], 0);
        if (has(v["tr." + i + ".at"])) tr.at = trim(v["tr." + i + ".at"]);
        const days = parseDays(v["tr." + i + ".days"]);
        if (days.length) tr.days = days;
        out.triggers.push(tr);
      } else {
        const raw = trim(v["tr." + i + ".raw"]);
        if (raw) {
          let cond;
          try { cond = JSON.parse(raw); } catch (e) { throw new Error("Триггер " + (i + 1) + ": составное условие — некорректный JSON: " + e.message); }
          if (!cond || typeof cond !== "object" || Array.isArray(cond)) throw new Error("Триггер " + (i + 1) + ": условие должно быть JSON-объектом");
          out.triggers.push({ type: "state", condition: cond });
        } else {
          const cond = { topic: trim(v["tr." + i + ".topic"]), op: v["tr." + i + ".op"] || "eq" };
          const rawVal = v["tr." + i + ".value"];
          if (has(rawVal)) {
            const parsed = parseScalar(rawVal);
            if (parsed !== undefined) cond.value = parsed;
          }
          out.triggers.push({ type: "state", condition: cond });
        }
      }
    }
    const stCount = toInt(v.stCount, 0);
    for (let i = 0; i < stCount; i++) {
      const type = v["st." + i + ".type"] || "action";
      if (type === "http") {
        const http = { method: v["st." + i + ".http.method"] || "GET", url: trim(v["st." + i + ".http.url"]) };
        if (has(v["st." + i + ".http.headers"])) http.headers = parseKV(v["st." + i + ".http.headers"]);
        const bodyRaw = v["st." + i + ".http.body"];
        if (trim(bodyRaw) !== "") {
          try { http.body = JSON.parse(trim(bodyRaw)); } catch (e) { http.body = bodyRaw; }
        }
        if (has(v["st." + i + ".http.timeoutMs"])) http.timeoutMs = toInt(v["st." + i + ".http.timeoutMs"], 0);
        out.do.push({ http: http });
      } else if (type === "set") {
        const set = { topic: trim(v["st." + i + ".set.topic"]) };
        if (has(v["st." + i + ".set.valueFrom"])) set.valueFrom = trim(v["st." + i + ".set.valueFrom"]);
        const rawVal = v["st." + i + ".set.value"];
        if (has(rawVal)) {
          const parsed = parseScalar(rawVal);
          if (parsed !== undefined) set.value = parsed;
        }
        out.do.push({ set: set });
      } else {
        const step = { action: trim(v["st." + i + ".action"]) };
        if (has(v["st." + i + ".params"])) step.params = parseEqLines(v["st." + i + ".params"]);
        out.do.push(step);
      }
    }
    if (!out.description) delete out.description;
    if (!out.id) delete out.id;
    return out;
  }

  function removeBuilderRow(prefix, countKey, index) {
    const vals = P.form.values;
    const count = toInt(vals[countKey], 0);
    if (index < 0 || index >= count) return;
    const rows = [];
    for (let i = 0; i < count; i++) {
      const row = {};
      const head = prefix + "." + i + ".";
      Object.keys(vals).forEach(k => {
        if (k.indexOf(head) === 0) row[k.slice(head.length)] = vals[k];
      });
      rows.push(row);
    }
    rows.splice(index, 1);
    const pre = prefix + ".";
    Object.keys(vals).forEach(k => { if (k.indexOf(pre) === 0) delete vals[k]; });
    rows.forEach((row, i) => {
      Object.keys(row).forEach(k => { vals[prefix + "." + i + "." + k] = row[k]; });
    });
    vals[countKey] = String(rows.length);
  }

  /* ---------------------------------------------------------- HTTP Engine */

  function renderHttpResponseCard(res, title, closeAct) {
    if (!res) return "";
    const r = res || {};
    const headerLines = r.headers && Object.keys(r.headers).length
      ? Object.keys(r.headers).map(k => k + ": " + r.headers[k]).join("\n") : "";
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("globe")}<span>${esc(title || "Ответ")}</span>${r.status ? badge("HTTP " + r.status, r.ok ? "ok" : "warn") : ""}${r.ok ? badge("ok", "ok") : (r.error ? badge("ошибка", "bad") : "")}</h3>
        ${closeAct ? `<button type="button" class="icon-btn" data-pfa="${esc(closeAct)}" title="Закрыть">${icon("x")}</button>` : ""}
      </div>
      ${kvList([
        ["Длительность", (r.durationMs != null ? r.durationMs + " мс" : "—") + (r.attempts ? " · попыток: " + r.attempts : "")],
        ["Ошибка", r.error || ""],
      ])}
      ${headerLines ? `<div><p class="pf-note">Заголовки ответа</p>${jsonPre(headerLines, "wrap")}</div>` : ""}
      ${r.json !== undefined && r.json !== null ? `<div><p class="pf-note">JSON</p>${jsonPre(r.json)}</div>` : ""}
      ${r.body ? `<div><p class="pf-note">Тело</p>${jsonPre(r.body, "wrap")}</div>` : ""}
    </div>`;
  }

  function renderHttpJobCard(job, title, closeAct) {
    if (!job) return "";
    const req = job.request || {};
    const res = job.response || null;
    const body = res ? `<div class="pf-form-grid">
        <div><p class="pf-note">Ответ</p>${kvList([
          ["HTTP статус", res.status ? String(res.status) : "—"],
          ["OK", res.ok ? "да" : "нет"],
          ["Длительность", (res.durationMs != null ? res.durationMs + " мс" : "—") + (res.attempts ? " · попыток: " + res.attempts : "")],
          ["Ошибка", res.error || ""],
        ])}</div>
      </div>
      ${res.json !== undefined && res.json !== null ? jsonPre(res.json) : (res.body ? jsonPre(res.body, "wrap") : "")}` : note("Ответа ещё нет.");
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("list")}<span>${esc(title || "Задание")} ${esc(job.id || "")}</span>${statusBadge(job.status)}</h3>
        ${closeAct ? `<button type="button" class="icon-btn" data-pfa="${esc(closeAct)}" title="Закрыть">${icon("x")}</button>` : ""}
      </div>
      ${kvList([
        ["Очередь", job.queue || "default"],
        ["Запрос", (req.method || "GET") + " " + (req.url || "")],
        ["Создано", fmtTime(job.createdAt)],
        ["Старт", job.startedAt ? fmtTime(job.startedAt) : "—"],
        ["Завершено", job.finishedAt ? fmtTime(job.finishedAt) : "—"],
        ["Ошибка", job.error || ""],
      ])}
      ${body}
    </div>`;
  }

  function httpFormFields() {
    const authType = fv("authType") || "";
    let authFields = "";
    if (authType === "basic") {
      authFields = inp("authUser", "Логин (basic)") + inp("authPass", "Пароль (basic)", { type: "password", autocomplete: "off" });
    } else if (authType === "bearer") {
      authFields = inp("authToken", "Токен (bearer)", { span: true, type: "password", autocomplete: "off" });
    } else if (authType === "header") {
      authFields = inp("authHeader", "Имя заголовка") + inp("authValue", "Значение заголовка", { type: "password", autocomplete: "off" });
    }
    return `${sel("method", "Метод", ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"])}
      ${inp("url", "URL", { span: true, placeholder: "https://example.com/api/status" })}
      ${ta("headers", "Заголовки (Имя: значение построчно)", { span: true, rows: 2, placeholder: "Accept: application/json" })}
      ${ta("body", "Тело запроса", { span: true, rows: 3, placeholder: '{"hello":"world"}' })}
      ${chk("bodyJson", "Тело — JSON (иначе отправить строкой)")}
      ${inp("contentType", "Content-Type (необязательно)", { placeholder: "application/json" })}
      ${inp("timeoutMs", "Таймаут, мс", { type: "number", min: 1, placeholder: "15000" })}
      ${inp("retries", "Повторов", { type: "number", min: 0, max: 10, placeholder: "0" })}
      ${inp("retryDelayMs", "Пауза перед повтором, мс", { type: "number", min: 0, placeholder: "200" })}
      ${inp("maxBodyBytes", "Лимит тела ответа, байт", { type: "number", min: 1, placeholder: "1048576" })}
      ${sel("followRedirects", "Редиректы", [
        { value: "", label: "по умолчанию (следовать)" },
        { value: "true", label: "следовать" },
        { value: "false", label: "не следовать" },
      ])}
      ${chk("insecureSkipVerify", "Не проверять TLS-сертификат (insecureSkipVerify)")}
      ${sel("authType", "Авторизация", [
        { value: "", label: "без авторизации" },
        { value: "basic", label: "basic" },
        { value: "bearer", label: "bearer" },
        { value: "header", label: "header" },
      ], { re: true })}
      ${authFields}
      <div class="span-2"><hr class="pf-sep"></div>
      ${chk("enqueue", "Поставить в очередь (асинхронное задание)")}
      ${inp("queue", "Имя очереди (если в очередь)", { placeholder: "default" })}
      ${inp("workers", "Воркеры очереди (если нужно поднять)", { type: "number", min: 1, max: 64, placeholder: "не менять" })}`;
  }

  function httpFormDefault() {
    return {
      method: "GET", url: "", headers: "", body: "", bodyJson: true, contentType: "",
      timeoutMs: "", retries: "", retryDelayMs: "", maxBodyBytes: "", followRedirects: "",
      insecureSkipVerify: false, authType: "", authUser: "", authPass: "", authToken: "",
      authHeader: "", authValue: "", enqueue: false, queue: "default", workers: "",
    };
  }

  function buildHttpRequest(v) {
    const req = { method: v.method || "GET", url: trim(v.url) };
    if (!req.url) throw new Error("URL обязателен");
    if (has(v.headers)) req.headers = parseKV(v.headers);
    if (trim(v.body) !== "") {
      if (v.bodyJson) {
        try { req.body = JSON.parse(v.body); }
        catch (e) { throw new Error("Тело не является корректным JSON: " + e.message); }
      } else {
        req.body = v.body;
      }
    }
    if (has(v.contentType)) req.contentType = trim(v.contentType);
    if (has(v.timeoutMs)) {
      const t = toInt(v.timeoutMs, 0);
      if (t <= 0) throw new Error("timeoutMs должен быть положительным числом");
      req.timeoutMs = t;
    }
    if (has(v.retries)) req.retries = Math.max(0, toInt(v.retries, 0));
    if (has(v.retryDelayMs)) req.retryDelayMs = Math.max(0, toInt(v.retryDelayMs, 0));
    if (has(v.maxBodyBytes)) req.maxBodyBytes = Math.max(1, toInt(v.maxBodyBytes, 1));
    const fr = trim(v.followRedirects);
    if (fr === "true") req.followRedirects = true;
    else if (fr === "false") req.followRedirects = false;
    if (v.insecureSkipVerify) req.insecureSkipVerify = true;
    const at = v.authType || "";
    if (at === "basic") req.auth = { type: "basic", username: v.authUser || "", password: v.authPass || "" };
    else if (at === "bearer") req.auth = { type: "bearer", token: v.authToken || "" };
    else if (at === "header") req.auth = { type: "header", header: trim(v.authHeader), value: v.authValue || "" };
    return req;
  }

  function renderHttp() {
    const head = sectionHead("HTTP Engine", "HTTP-клиент платформы: статистика, очереди, асинхронные задания и разовые запросы с auth/повторами/редиректами.",
      (canOperate() ? btn("plus", "Новый запрос", "http-new", "primary") : "") + btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.http;
    if (!d) return `${head}${secError("http")}${loadingNote()}`;
    const st = d.stats || {};
    const reqCount = Number(st.requests) || 0;
    const avg = reqCount > 0 ? (Number(st.totalMs || 0) / reqCount).toFixed(1) + " мс" : "—";
    const kpis = `<div class="pf-kpis">
      ${kpi(reqCount, "Запросов")}
      ${kpi(st.failures || 0, "Ошибок")}
      ${kpi(st.retries || 0, "Повторов")}
      ${kpi(st.inFlight || 0, "В полёте")}
      ${kpi(avg, "Среднее время")}
      ${kpi(st.jobCount || 0, "Заданий")}
      ${kpi((d.queues || []).length, "Очередей")}
    </div>`;
    const hosts = st.byHost && typeof st.byHost === "object" ? Object.keys(st.byHost) : [];
    const hostRows = hosts.map(host => {
      const h = st.byHost[host] || {};
      return `<tr><td>${esc(host)}</td><td>${esc(h.requests || 0)}</td><td>${esc(h.failures || 0)}</td><td>${esc(h.retries || 0)}</td><td>${esc(h.inFlight || 0)}</td><td>${esc(h.totalMs || 0)}</td><td>${esc(h.lastError || "")}</td></tr>`;
    }).join("");
    const queues = d.queues || [];
    const qRows = queues.map(q => `<tr><td>${esc(q.name || "?")}</td><td>${esc(q.depth || 0)}</td><td>${esc(q.active || 0)}</td><td>${esc(q.workers || 0)}</td><td>${esc(q.completed || 0)}</td><td>${esc(q.failed || 0)}</td></tr>`).join("");
    const jobs = (d.jobs || []).map(j => {
      const req = j.request || {};
      const res = j.response || {};
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${statusBadge(j.status || "queued")}<span>${esc((req.method || "GET") + " " + (req.url || ""))}</span>${j.queue ? badge("очередь: " + j.queue, "") : ""}</div>
          <div class="pf-item-actions">
            ${btn("search", "Детали", "job-detail", "ghost", `data-id="${esc(j.id)}"`)}
            ${btn("refresh-cw", "Проверить", "job-check", "ghost", `data-id="${esc(j.id)}"`)}
          </div>
        </div>
        <div class="pf-item-meta pf-wrap-any">id ${esc(j.id || "")} · создано ${esc(fmtTime(j.createdAt))}${j.startedAt ? " · старт " + esc(fmtTime(j.startedAt)) : ""}${j.finishedAt ? " · завершено " + esc(fmtTime(j.finishedAt)) : ""}${res.status ? " · HTTP " + esc(res.status) : ""}${j.error ? " · ошибка: " + esc(j.error) : ""}${res.error ? " · ошибка ответа: " + esc(res.error) : ""}</div>
      </div>`;
    }).join("");
    return `${head}${formSlot("http")}${secError("http")}${kpis}
      ${P.local.httpResult ? renderHttpResponseCard(P.local.httpResult, "Результат запроса", "http-result-close") : ""}
      ${P.local.httpJob ? renderHttpJobCard(P.local.httpJob, "Задание создано", "http-job-close") : ""}
      ${P.local.jobDetail ? renderHttpJobCard(P.local.jobDetail, "Задание", "job-detail-close") : ""}
      <div class="pf-list">
        <div class="card">
          <div class="card-head"><h3>${icon("globe")}<span>По хостам (${hosts.length})</span></h3></div>
          ${hostRows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Хост</th><th>Запросов</th><th>Ошибок</th><th>Повторов</th><th>В полёте</th><th>Σ мс</th><th>Последняя ошибка</th></tr></thead><tbody>${hostRows}</tbody></table></div>` : emptyNote("Запросов ещё не было.")}
        </div>
        <div class="card">
          <div class="card-head"><h3>${icon("list")}<span>Очереди (${queues.length})</span></h3></div>
          ${qRows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Очередь</th><th>Ожидают</th><th>Активны</th><th>Воркеры</th><th>Выполнено</th><th>Ошибок</th></tr></thead><tbody>${qRows}</tbody></table></div>` : emptyNote("Очередей нет. Включите «в очередь» в форме запроса или укажите queue в POST /api/platform/http/jobs.")}
        </div>
        <div class="card">
          <div class="card-head"><h3>${icon("clock")}<span>Задания (${(d.jobs || []).length})</span></h3></div>
          ${d.jobsError ? errorNote("Задания: " + d.jobsError) : ""}
          <div class="pf-list">${jobs || emptyNote("Заданий пока нет.")}</div>
        </div>
      </div>`;
  }

  /* ------------------------------------------------------------- Network */

  function renderCommandOutput(title, o, key) {
    const r = o || {};
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("terminal")}<span>${esc(title)}</span>${r.available ? badge("доступно", "ok") : badge("недоступно", "warn")}</h3>
        <button type="button" class="icon-btn" data-pfa="net-close" data-key="${esc(key)}" title="Закрыть">${icon("x")}</button>
      </div>
      ${r.command ? `<p class="pf-note pf-mono">${esc(r.command)}</p>` : ""}
      ${r.error ? errorNote(r.error) : ""}
      ${r.raw ? jsonPre(r.raw, "wrap") : (r.available && !r.error ? note("Пустой вывод команды.") : "")}
    </div>`;
  }

  function renderDnsCard(dns) {
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("globe")}<span>DNS</span>${dns.source ? badge(dns.source, "") : ""}</h3>
        <button type="button" class="icon-btn" data-pfa="net-close" data-key="dns" title="Закрыть">${icon("x")}</button>
      </div>
      ${dns.error ? errorNote(dns.error) : ""}
      ${kvList([
        ["Серверы", (dns.servers || []).join(", ") || "—"],
        ["Search", (dns.search || []).join(", ") || "—"],
      ])}
      ${dns.raw ? jsonPre(dns.raw, "wrap") : ""}
    </div>`;
  }

  function renderPingCard(p) {
    const r = p || {};
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("activity")}<span>Ping: ${esc(r.host || "?")}</span>${r.ok ? badge("успешно", "ok") : badge("неудачно", "bad")}${badge((r.durationMs != null ? r.durationMs + " мс" : "—"), "")}</h3>
        <button type="button" class="icon-btn" data-pfa="net-ping-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${r.command ? `<p class="pf-note pf-mono">${esc(r.command)}</p>` : ""}
      ${r.error ? errorNote(r.error) : ""}
      ${r.raw ? jsonPre(r.raw, "wrap") : ""}
    </div>`;
  }

  function netPingFields() {
    return `${inp("host", "Хост или IP", { span: true, placeholder: "192.168.1.1 или openwrt.org" })}
      ${inp("count", "Число пакетов (1..10)", { type: "number", min: 1, max: 10, placeholder: "4" })}
      ${inp("timeoutSec", "Таймаут, с (1..30)", { type: "number", min: 1, max: 30, placeholder: "5" })}`;
  }

  function renderNetwork() {
    const head = sectionHead("Сеть", "Network Manager: интерфейсы хоста, маршруты, соседи, DNS и ping. Недоступность системных утилит показывается честно.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.network;
    if (!d) return `${head}${secError("network")}${loadingNote()}`;
    const ifaces = (d.interfaces || []).map(i => `<div class="pf-item">
      <div class="pf-item-head">
        <div class="pf-item-title">${dot(i.up ? "ok" : "")}<span>${esc(i.name || "?")}</span><span class="pf-item-sub">#${esc(i.index)}</span>${i.up ? badge("up", "ok") : badge("down", "")}${i.loopback ? badge("loopback", "") : ""}</div>
      </div>
      <div class="pf-item-meta pf-wrap-any">MTU ${esc(i.mtu)}${i.hardwareAddr ? " · MAC " + esc(i.hardwareAddr) : ""} · адреса: ${(i.addrs || []).map(a => `<code>${esc(a)}</code>`).join(" ") || "—"}${Array.isArray(i.flags) && i.flags.length ? " · флаги: " + esc(i.flags.join(", ")) : ""}</div>
    </div>`).join("");
    const net = P.local.net || {};
    return `${head}${formSlot("network")}${secError("network")}
      <div class="card">
        <div class="card-head"><h3>${icon("network")}<span>Интерфейсы (${(d.interfaces || []).length})</span></h3></div>
        <div class="pf-list">${ifaces || emptyNote("Интерфейсы не найдены.")}</div>
      </div>
      <div class="card">
        <div class="card-head"><h3>${icon("terminal")}<span>Системные запросы</span></h3></div>
        <div class="pf-item-actions">
          ${btn("list", "Маршруты", "net-routes", "ghost")}
          ${btn("users", "Соседи (ARP/ND)", "net-neighbors", "ghost")}
          ${btn("globe", "DNS", "net-dns", "ghost")}
          ${btn("activity", "Ping", "net-ping-new", "primary")}
        </div>
        <p class="pf-note">Запросы выполняются на хосте Router Matter через системные утилиты; если утилита недоступна, ответ содержит available:false и текст ошибки.</p>
      </div>
      ${net.routes ? renderCommandOutput("Маршруты (ip route)", net.routes, "routes") : ""}
      ${net.neighbors ? renderCommandOutput("Соседи (ip neigh)", net.neighbors, "neighbors") : ""}
      ${net.dns ? renderDnsCard(net.dns) : ""}
      ${P.local.netPing ? renderPingCard(P.local.netPing) : ""}`;
  }

  /* --------------------------------------------------------------- Matter */

  function ctrlDiscoverFields() {
    return `${inp("timeoutMs", "Таймаут поиска, мс (1000..300000)", { type: "number", min: 1000, max: 300000, placeholder: "15000" })}
      ${inp("vendorId", "vendorId (1..65535, необяз.)", { type: "number", min: 1, max: 65535 })}${inp("productId", "productId (1..65535, необяз.)", { type: "number", min: 1, max: 65535 })}${inp("discriminator", "discriminator (0..4095, необяз.)", { type: "number", min: 0, max: 4095 })}` +
      `<p class="pf-note span-2">Поиск выполняется через ServerNode.peers (Matter-контроллер sidecar). BLE и Thread-обнаружение не поддерживаются.</p>`;
  }

  function ctrlCommissionFields() {
    return `${inp("pairingCode", "Pairing code (строка, приоритетнее passcode)", { span: true, placeholder: "например, 34970112332" })}
      ${inp("passcode", "Или passcode (1..99999998)", { type: "number", min: 1, max: 99999998 })}${inp("discriminator", "discriminator (0..4095)", { type: "number", min: 0, max: 4095 })}${inp("vendorId", "vendorId (1..65535, необяз.)", { type: "number", min: 1, max: 65535 })}${inp("productId", "productId (1..65535, необяз.)", { type: "number", min: 1, max: 65535 })}${inp("timeoutMs", "Таймаут, мс (5000..300000)", { type: "number", min: 5000, max: 300000, placeholder: "90000" })}` +
      `<p class="pf-note span-2">Узел должен быть предварительно найден (discover). Используется commissioning через контроллер sidecar.</p>`;
  }

  function ctrlDecommissionFields() {
    return `${inp("id", "ID узла (nodeId)", { span: true, placeholder: "node id из списка узлов" })}${inp("timeoutMs", "Таймаут, мс (5000..300000)", { type: "number", min: 5000, max: 300000, placeholder: "45000" })}${chk("force", "force — удалить локально, даже если удалённый decommission не удался")}`;
  }

  function renderCtrlResultCard() {
    const c = P.local.ctrlResult;
    if (!c) return "";
    const r = c.data || {};
    const nodes = Array.isArray(r.nodes) ? r.nodes : null;
    const nodeRows = nodes ? nodes.map(n => `<tr><td>${esc(n.id || "")}</td><td>${esc(n.name || "")}</td><td>${okBadge(!!n.online, "online", "offline")}</td><td>${okBadge(!!n.commissioned, "да", "нет")}</td><td>${esc(n.peerAddress || "")}</td><td>${esc(n.vendorId != null ? n.vendorId : "")}</td><td>${esc(n.productId != null ? n.productId : "")}</td></tr>`).join("") : "";
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("cpu")}<span>${esc(c.title || "Результат контроллера")}</span>${r.ok ? badge("ok", "ok") : badge("ошибка", "bad")}${r.count != null ? badge("найдено: " + r.count, "") : ""}</h3>
        <button type="button" class="icon-btn" data-pfa="ctrl-result-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${nodes ? (nodes.length ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>ID</th><th>Имя</th><th>Online</th><th>Commissioned</th><th>Peer</th><th>Vendor</th><th>Product</th></tr></thead><tbody>${nodeRows}</tbody></table></div>` : emptyNote("Узлы не найдены.")) : ""}
      ${r.warning ? note(r.warning) : ""}
      ${jsonPre(r)}
    </div>`;
  }

  function renderCtrlNodesCard() {
    const c = P.local.ctrlNodes;
    if (!c) return "";
    const nodes = Array.isArray(c.nodes) ? c.nodes : [];
    const rows = nodes.map(n => `<tr><td>${esc(n.id || "")}</td><td>${esc(n.name || "")}</td><td>${okBadge(!!n.online, "online", "offline")}</td><td>${okBadge(!!n.commissioned, "да", "нет")}</td><td>${esc(n.peerAddress || "")}</td><td>${esc(n.vendorId != null ? n.vendorId : "")}</td><td>${esc(n.productId != null ? n.productId : "")}</td></tr>`).join("");
    return `<div class="card">
      <div class="card-head"><h3>${icon("list")}<span>Узлы контроллера (${nodes.length})</span>${c.ok === false ? badge("ошибка", "bad") : ""}</h3></div>
      ${nodes.length ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>ID</th><th>Имя</th><th>Online</th><th>Commissioned</th><th>Peer</th><th>Vendor</th><th>Product</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("Узлы не найдены. Запустите поиск (discover) или проверьте sidecar.")}
      ${jsonPre(c)}
    </div>`;
  }

  function renderMatter() {
    const head = sectionHead("Matter · контроллер", "Matter Core, Bridge и Controller: конфигурация, состояние sidecar, опубликованные endpoints/buttons и контроллер узлов.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const m = P.data.matter;
    if (!m) return `${head}${secError("matter")}${loadingNote()}`;
    const cfg = m.config || {};
    const st = m.status || {};
    const sc = st.sidecar || {};
    const ctrl = sc.controller || {};
    const cfgCard = `<div class="card">
      <div class="card-head"><h3>${icon("settings")}<span>Конфигурация</span>${m.enabled ? badge("enabled", "ok") : badge("disabled", "")}${badge("mode: " + (m.mode || "—"), "")}</h3></div>
      ${kvList([
        ["deviceName", cfg.deviceName || "—"],
        ["vendorId / productId", (cfg.vendorId != null ? cfg.vendorId : "—") + " / " + (cfg.productId != null ? cfg.productId : "—")],
        ["passcode / discriminator", (cfg.passcode != null ? cfg.passcode : "—") + " / " + (cfg.discriminator != null ? cfg.discriminator : "—")],
        ["port / controlPort", (cfg.port != null ? cfg.port : "—") + " / " + (cfg.controlPort != null ? cfg.controlPort : "—")],
        ["storagePath", cfg.storagePath || "—"],
        ["sidecarDir", cfg.sidecarDir || "—"],
        ["endpoints / buttons (config)", (cfg.endpoints != null ? cfg.endpoints : 0) + " / " + (cfg.buttons != null ? cfg.buttons : 0)],
      ])}
    </div>`;
    const scState = sc.state || st.state || (st.running ? "running" : "stopped");
    const codes = sc.pairingCodes || {};
    const skipped = Array.isArray(sc.skipped) ? sc.skipped : [];
    const epDetails = Array.isArray(sc.endpointDetails) ? sc.endpointDetails : [];
    const btnDetails = Array.isArray(sc.buttonDetails) ? sc.buttonDetails : [];
    const statusCard = `<div class="card">
      <div class="card-head"><h3>${icon("cpu")}<span>Состояние sidecar</span>${statusBadge(scState)}${st.running ? badge("процесс запущен", "ok") : badge("процесс остановлен", "bad")}</h3></div>
      ${kvList([
        ["PID", st.pid != null ? String(st.pid) : "—"],
        ["Рестартов", st.restarts != null ? String(st.restarts) : "—"],
        ["Аптайм процесса", st.uptimeSec != null ? duration(st.uptimeSec) : "—"],
        ["Ошибка", st.lastError || ""],
        ["Matter версия", sc.matterVersion || "—"],
        ["Обновлено", sc.updatedAt ? fmtTime(sc.updatedAt) + " (" + fmtAgo(sc.updatedAt) + ")" : "—"],
        ["Bridge commissioned", okBadge(!!sc.commissioned, "да", "нет"), true],
        ["Manual pairing code", codes.manualPairingCode ? `<code>${esc(codes.manualPairingCode)}</code>` : "—", true],
        ["QR pairing code", codes.qrPairingCode ? `<code>${esc(codes.qrPairingCode)}</code>` : "—", true],
        ["Endpoints опубликовано", sc.endpoints != null ? String(sc.endpoints) : "—"],
        ["Buttons опубликовано", sc.buttons != null ? String(sc.buttons) : "—"],
        ["Контроллер: узлов / commissioned", (ctrl.nodes != null ? ctrl.nodes : "—") + " / " + (Array.isArray(ctrl.commissioned) ? ctrl.commissioned.length : (ctrl.commissioned != null ? ctrl.commissioned : "—"))],
      ])}
      ${skipped.length ? `<div><p class="pf-note">Пропущенные endpoints (${skipped.length})</p><div class="pf-list">${skipped.map(s => `<div class="pf-alert">${icon("triangle-alert")}<div>${esc(typeof s === "string" ? s : JSON.stringify(s))}</div></div>`).join("")}</div></div>` : ""}
      ${epDetails.length ? `<div><p class="pf-note">Endpoint details</p><div class="table-wrap"><table class="pf-table-small"><thead><tr><th>ID</th><th>Type</th><th>Number</th><th>Reachable</th><th>Initialized</th><th>Behaviors</th></tr></thead><tbody>${epDetails.map(e => `<tr><td>${esc(e.id || "")}</td><td>${esc(e.type || "")}</td><td>${esc(e.number != null ? e.number : "")}</td><td>${okBadge(!!e.reachable, "да", "нет")}</td><td>${okBadge(!!e.initialized, "да", "нет")}</td><td>${esc(Array.isArray(e.behaviors) ? e.behaviors.join(", ") : (e.behaviors || ""))}</td></tr>`).join("")}</tbody></table></div></div>` : ""}
      ${btnDetails.length ? `<div><p class="pf-note">Button details</p><div class="table-wrap"><table class="pf-table-small"><thead><tr><th>ID</th><th>Имя</th><th>Number</th><th>Initialized</th></tr></thead><tbody>${btnDetails.map(e => `<tr><td>${esc(e.id || "")}</td><td>${esc(e.name || "")}</td><td>${esc(e.number != null ? e.number : "")}</td><td>${okBadge(!!e.initialized, "да", "нет")}</td></tr>`).join("")}</tbody></table></div></div>` : ""}
      <p class="pf-note">Ограничения: number-сенсоры публикуются по единице измерения (°C/°F/K, %, давление, lux, мощность, напряжение, ток, частота, энергия, поток); без unit или с неподдерживаемой единицей endpoint попадает в список пропущенных. Контроллер работает только с узлами через ServerNode.peers (без BLE/Thread).</p>
    </div>`;
    const controllerCard = `<div class="card">
      <div class="card-head"><h3>${icon("cpu")}<span>Matter Controller</span>${m.enabled ? badge("sidecar mode", "ok") : badge("выключен", "")}</h3></div>
      <div class="pf-item-actions">
        ${btn("list", "Узлы контроллера", "ctrl-nodes", "ghost")}
        ${canOperate() ? btn("search", "Поиск узлов (discover)", "ctrl-discover-new", "primary") : ""}
        ${canOperate() ? btn("plus", "Подключить (commission)", "ctrl-commission-new", "ghost") : ""}
        ${canOperate() ? btn("trash-2", "Отключить (decommission)", "ctrl-decommission-new", "danger") : ""}
      </div>
      <p class="pf-note">Операции контроллера проксируются в sidecar (127.0.0.1:controlPort). Если sidecar не запущен — вернётся 503; ошибки sidecar — 502.</p>
      ${P.local.ctrlError ? errorNote(P.local.ctrlError) : ""}
    </div>`;
    return `${head}${formSlot("matter")}${secError("matter")}
      <div class="pf-split">${cfgCard}${statusCard}</div>
      ${controllerCard}
      ${P.local.ctrlError ? "" : ""}
      ${renderCtrlNodesCard()}
      ${renderCtrlResultCard()}`;
  }

  /* ---------------------------------------------------------- Diagnostics */

  function pTopicValue(topic) {
    if (typeof S === "undefined" || !S.topics) return undefined;
    const entry = S.topics[topic];
    return entry ? entry.value : undefined;
  }

  function pNumber(v) {
    if (v === null || v === undefined || v === "") return null;
    const n = Number(v);
    return isFinite(n) ? n : null;
  }

  function tempChartSvg(series) {
    const samples = series && Array.isArray(series.samples) ? series.samples : [];
    const pts = samples.map(s => ({ ts: Number(s.ts), v: Number(s.value) })).filter(p => isFinite(p.ts) && isFinite(p.v));
    if (pts.length < 2) return "";
    let min = pts[0].v, max = pts[0].v;
    pts.forEach(p => { if (p.v < min) min = p.v; if (p.v > max) max = p.v; });
    const span = (max - min) || 1;
    const W = 100, top = 3, bottom = 29;
    const line = pts.map((p, i) => {
      const x = (i / (pts.length - 1)) * W;
      const y = bottom - ((p.v - min) / span) * (bottom - top);
      return (i ? "L" : "M") + x.toFixed(2) + " " + y.toFixed(2);
    }).join(" ");
    const area = line + " L" + W + " " + bottom + " L0 " + bottom + " Z";
    const first = pts[0], last = pts[pts.length - 1];
    return `<div class="pf-chart-wrap">
      <svg class="pf-chart" viewBox="0 0 100 32" preserveAspectRatio="none" role="img" aria-label="История температуры CPU">
        <path class="pf-chart-area" d="${area}"></path>
        <path class="pf-chart-line" d="${line}" vector-effect="non-scaling-stroke"></path>
      </svg>
      <div class="pf-chart-scale">
        <span>${esc(fmtTime(first.ts))}</span>
        <span>${esc(num(min, 1))}–${esc(num(max, 1))} °C</span>
        <span>${esc(fmtTime(last.ts))}</span>
      </div>
    </div>`;
  }

  function renderTemperatureCard() {
    const d = P.data.diagnostics || {};
    const cpu = pNumber(pTopicValue("router.system.temperature_c"));
    const body = pNumber(pTopicValue("router.system.temperature_body_c"));
    const voltV = pNumber(pTopicValue("router.system.voltage_v"));
    const voltMv = pNumber(pTopicValue("router.system.voltage_mv"));
    const volt = voltV != null ? voltV : (voltMv != null ? voltMv / 1000 : null);
    const overheat = cpu != null && cpu >= 75;
    const tile = (label, value, unit, cls) => `<div class="pf-kpi"><span class="pf-kpi-value${cls ? " " + cls : ""}">${value == null ? "нет данных" : esc(num(value, 1)) + (unit ? " " + esc(unit) : "")}</span><span class="pf-kpi-label">${esc(label)}</span></div>`;
    const series = d.tempSeries || null;
    const stats = series && series.stats ? series.stats : null;
    const chart = tempChartSvg(series);
    const count = stats && stats.count != null ? stats.count : (series && series.total != null ? series.total : null);
    const statsLine = stats
      ? `min ${esc(num(stats.min, 1))} °C · max ${esc(num(stats.max, 1))} °C · последнее ${esc(num(stats.last, 1))} °C${count != null ? " · точек " + esc(String(count)) : ""}`
      : "";
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("thermometer")}<span>Температура и питание</span>${overheat ? badge("перегрев", "bad") : (cpu != null ? badge("норма", "ok") : badge("нет данных", ""))}</h3>
      </div>
      <div class="pf-kpis">
        ${tile("Температура CPU", cpu, "°C", overheat ? "pf-overheat" : "")}
        ${tile("Температура корпуса", body, "°C", "")}
        ${tile("Напряжение питания", volt, "В", "")}
      </div>
      ${d.tempSeriesError ? errorNote("История температуры: " + d.tempSeriesError) : ""}
      ${chart || `<div class="pf-chart-wrap pf-chart-empty"><span class="pf-note">${statsLine ? esc(statsLine) : "История температуры пока не накоплена."}</span></div>`}
      ${chart && statsLine ? `<p class="pf-note">${esc(statsLine)}</p>` : ""}
      <p class="pf-note">Значения берутся из router.system.temperature_c, router.system.temperature_body_c и router.system.voltage_v (или voltage_mv). Перегрев фиксируется при 75 °C и выше.</p>
    </div>`;
  }

  function renderSelfTestCard() {
    const r = P.local.selfTest;
    if (!r) return "";
    const checks = Array.isArray(r.checks) ? r.checks : [];
    const rows = checks.map(c => `<tr><td>${esc(c.name || "")}</td><td>${okBadge(!!c.ok)}</td><td>${esc(c.detail || "")}</td><td>${esc(c.ms != null ? c.ms + " мс" : "—")}</td></tr>`).join("");
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("shield-check")}<span>Самопроверка (selftest)</span>${r.ok ? badge("ok", "ok") : badge("есть ошибки", "bad")}${badge("заняло " + (r.ms != null ? r.ms : "—") + " мс", "")}</h3>
        <button type="button" class="icon-btn" data-pfa="diag-selftest-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${rows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Проверка</th><th>OK</th><th>Детали</th><th>Время</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("Проверок нет.")}
      <p class="pf-note">Время: ${esc(fmtTime(r.ts))}</p>
    </div>`;
  }

  function renderDiagnostics() {
    const head = sectionHead("Диагностика", "Health, система, журналы приложения и sidecar, самопроверка и выгрузка отчёта.",
      (canOperate() ? btn("shield-check", "Самопроверка", "diag-selftest", "primary") : "") + btn("arrow-down", "Скачать отчёт", "diag-report", "ghost") + btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.diagnostics;
    if (!d) return `${head}${secError("diagnostics")}${loadingNote()}`;
    const h = d.health;
    const sys = d.system;
    let healthCard = "";
    if (h) {
      const checks = Array.isArray(h.checks) ? h.checks : [];
      const rows = checks.map(c => `<tr><td>${esc(c.name || "")}</td><td>${okBadge(!!c.ok)}</td><td>${esc(c.detail || "")}</td><td>${esc(c.ms != null ? c.ms + " мс" : "—")}</td></tr>`).join("");
      const warns = Array.isArray(h.warnings) ? h.warnings : [];
      healthCard = `<div class="card">
        <div class="card-head"><h3>${icon("activity")}<span>Health</span>${statusBadge(h.status || (h.ok ? "ok" : "error"))}${badge("v" + (h.version || "?"), "")}${badge("аптайм " + duration(h.uptimeSec), "")}</h3></div>
        ${warns.length ? `<div class="pf-list">${warns.map(w => `<div class="pf-alert">${icon("triangle-alert")}<div>${esc(w)}</div></div>`).join("")}</div>` : ""}
        ${rows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Проверка</th><th>OK</th><th>Детали</th><th>Время</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("Проверок нет.")}
        <p class="pf-note">Снимок: ${esc(fmtTime(h.ts))}</p>
      </div>`;
    }
    let sysCard = "";
    if (sys) {
      const mem = sys.memory || {};
      const disk = sys.disk || null;
      sysCard = `<div class="card">
        <div class="card-head"><h3>${icon("cpu")}<span>Система</span>${badge(sys.os + "/" + sys.arch, "")}${badge("CPU: " + sys.numCpu, "")}</h3></div>
        ${kvList([
          ["Hostname", sys.hostname || "—"],
          ["Go", sys.goVersion || "—"],
          ["PID / версия", (sys.pid != null ? sys.pid : "—") + " / " + (sys.version || "—")],
          ["Запущен", sys.startedAt ? sys.startedAt : "—"],
          ["Аптайм", duration(sys.uptimeSec)],
          ["LoadAvg", Array.isArray(sys.loadAvg) && sys.loadAvg.length ? sys.loadAvg.map(x => Number(x).toFixed(2)).join(", ") : "—"],
          ["config.json", sys.configPath || "—"],
          ["platform.json", sys.platformPath || "—"],
          ["backupDir", sys.backupDir || "—"],
        ])}
        <div class="pf-kpis">
          ${kpi(bytes(mem.allocBytes), "Память alloc")}
          ${kpi(bytes(mem.heapBytes), "Heap")}
          ${kpi(bytes(mem.sysBytes), "Sys")}
          ${kpi(mem.numGC != null ? mem.numGC : "—", "GC циклов")}
          ${kpi(mem.goroutines != null ? mem.goroutines : "—", "Горутин")}
          ${disk ? kpi(bytes(disk.freeBytes) + " / " + bytes(disk.totalBytes), "Диск: свободно / всего (" + Number(disk.usedPercent || 0).toFixed(1) + "%)") : ""}
        </div>
        ${disk ? `<p class="pf-note">Диск: ${esc(disk.path || "")}</p>` : ""}
      </div>`;
    }
    const logs = Array.isArray(d.logs) ? d.logs : [];
    const logRows = logs.map(e => `<div class="pf-log-row"><span class="pf-log-ts">${esc(clockOf(e.ts))}</span><span class="pf-log-dir">${esc(e.level || "info")}</span><span class="pf-log-text">${esc((e.scope ? "[" + e.scope + "] " : "") + (e.message || ""))}</span></div>`).join("");
    const mlogs = Array.isArray(d.matterLogs) ? d.matterLogs : [];
    const logsCard = `<div class="pf-split">
      <div class="card">
        <div class="card-head"><h3>${icon("terminal")}<span>Журнал приложения (${logs.length})</span></h3></div>
        <div class="pf-log">${logRows || `<div class="pf-note">Записей нет.</div>`}</div>
      </div>
      <div class="card">
        <div class="card-head"><h3>${icon("terminal")}<span>Журнал sidecar (${mlogs.length})</span></h3></div>
        <div class="pf-log">${mlogs.length ? mlogs.map(line => `<div class="pf-log-row sys"><span class="pf-log-ts">—</span><span class="pf-log-dir">mat</span><span class="pf-log-text">${esc(line)}</span></div>`).join("") : `<div class="pf-note">Записей нет.</div>`}</div>
      </div>
    </div>`;
    return `${head}${secError("diagnostics")}${d.partialError ? errorNote("Часть данных недоступна: " + d.partialError) : ""}
      ${renderSelfTestCard()}
      ${healthCard}
      ${renderTemperatureCard()}
      ${sysCard}
      ${logsCard}`;
  }

  function clockOf(ts) {
    if (!ts) return "—";
    const d = new Date(Number(ts));
    if (isNaN(d.getTime())) return "—";
    return p2(d.getHours()) + ":" + p2(d.getMinutes()) + ":" + p2(d.getSeconds());
  }

  /* -------------------------------------------------------------- Backups */

  function renderBackupResult() {
    const r = P.local.backupResult;
    if (!r) return "";
    const files = Array.isArray(r.files) ? r.files.join(", ") : "";
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("database")}<span>Восстановление из ${esc(r.name || "?")}</span>${badge("ok", "ok")}${badge("версия " + (r.appVersion || "?"), "")}</h3>
        <button type="button" class="icon-btn" data-pfa="backup-result-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${kvList([
        ["Восстановлено", fmtTime(r.restoredAt)],
        ["Файлы", files || "—"],
        ["configPath", r.configPath || "—"],
        ["platformPath", r.platformPath || "—"],
        ["platformRestored", r.platformRestored ? "да" : "нет"],
        ["historyRestored", r.historyRestored ? "да" : "нет"],
        ["automationRestored", r.automationRestored ? "да" : "нет"],
        ["matterRestored", r.matterRestored ? "да (" + (r.matterFiles || 0) + " файл.)" : "нет"],
        ["matterStoragePath", r.matterStoragePath || "—"],
      ])}
    </div>`;
  }

  function renderBackups() {
    const admin = isAdmin();
    const head = sectionHead("Бэкапы", "Backup Manager: архивы tar.gz с manifest.json (SHA-256): config, platform, история, автоматизация и Matter storage; создание, импорт (≤ 16 MiB), скачивание, восстановление, удаление и расписание.",
      (admin ? btn("plus", "Создать бэкап", "backup-create", "primary") : "") + btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.backups;
    if (!d) return `${head}${secError("backups")}${loadingNote()}`;
    const st = d.settings || { auto: false, intervalHours: 24, keep: 10 };
    const items = d.backups || [];
    const list = items.map(b => {
      const files = Array.isArray(b.files) ? b.files : [];
      const fileRows = files.map(f => `<tr><td>${esc(f.name || "")}</td><td>${esc(bytes(f.size || 0))}</td><td class="pf-mono">${esc(String(f.sha256 || "").slice(0, 16))}…</td></tr>`).join("");
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${icon("database")}<span>${esc(b.name || "?")}</span>${b.valid === false ? badge("невалидный", "bad") : badge("валидный", "ok")}${b.imported ? badge("импортирован", "") : ""}${b.error ? badge("ошибка", "bad") : ""}</div>
          <div class="pf-item-actions">
            ${admin ? btn("arrow-down", "Скачать", "backup-download", "ghost", `data-name="${esc(b.name)}"`) : ""}
            ${admin ? btn("rotate-cw", "Восстановить", "backup-restore", "ghost", `data-name="${esc(b.name)}"`) : ""}
            ${admin ? btn("trash-2", "Удалить", "backup-del", "danger", `data-name="${esc(b.name)}"`) : ""}
          </div>
        </div>
        <div class="pf-item-meta">${esc(bytes(b.size || 0))} · создан ${esc(fmtTime(b.createdAt))} (${esc(fmtAgo(b.createdAt))}) · версия ${esc(b.appVersion || "—")}${b.error ? " · ошибка: " + esc(b.error) : ""}</div>
        ${fileRows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Файл в архиве</th><th>Размер</th><th>SHA-256</th></tr></thead><tbody>${fileRows}</tbody></table></div>` : ""}
      </div>`;
    }).join("");
    const sAuto = P.draft.backupAuto !== undefined ? !!P.draft.backupAuto : !!st.auto;
    const sInterval = P.draft.backupInterval !== undefined ? P.draft.backupInterval : String(st.intervalHours || 24);
    const sKeep = P.draft.backupKeep !== undefined ? P.draft.backupKeep : String(st.keep || 10);
    const settingsCard = `<div class="card">
      <div class="card-head"><h3>${icon("clock")}<span>Расписание резервных копий</span>${st.auto ? badge("авто включено", "ok") : badge("авто выключено", "")}</h3></div>
      ${kvList([
        ["Последний автозапуск", st.lastAutoAt ? fmtTime(st.lastAutoAt) : "—"],
        ["Результат", st.lastAutoAt ? (st.lastOk ? "успешно" : "ошибка") : "—"],
        ["Ошибка", (st.lastAutoAt && !st.lastOk && st.lastError) ? st.lastError : "—"],
        ["Следующий запуск", st.nextAutoAt ? fmtTime(st.nextAutoAt) : "—"],
      ])}
      <div class="pf-form-grid">
        <label class="field"><span>Автоматические бэкапы</span><input type="checkbox" data-pfu="backupAuto" ${sAuto ? "checked" : ""}${admin ? "" : " disabled"}></label>
        <label class="field"><span>Интервал, часов (1..720)</span><input type="number" min="1" max="720" data-pfu="backupInterval" value="${esc(String(sInterval))}"${admin ? "" : " disabled"}></label>
        <label class="field"><span>Хранить последних (1..100)</span><input type="number" min="1" max="100" data-pfu="backupKeep" value="${esc(String(sKeep))}"${admin ? "" : " disabled"}></label>
      </div>
      ${admin ? `<div class="pf-item-actions">${btn("save", "Сохранить расписание", "backup-settings", "primary")}</div>` : ""}
      <p class="pf-note">Автобэкап запускается в фоне по интервалу от последней попытки. При ротации удаляются самые старые автоматические архивы backup-*.tar.gz сверх лимита; ручные и импортированные архивы не затрагиваются.</p>
    </div>`;
    const file = P.local.backupFile;
    const importCard = admin ? `<div class="card">
      <div class="card-head"><h3>${icon("arrow-up")}<span>Импорт архива</span></h3></div>
      <div class="pf-form-grid">
        <label class="field"><span>Файл архива (.tar.gz, ≤ 16 MiB)</span><input type="file" accept=".gz,.tgz,.tar.gz,application/gzip" data-pfi="backupFile"></label>
        <label class="field"><span>Имя в хранилище (необязательно)</span><input type="text" data-pfu="backupName" value="${esc(P.draft["backupName"] || "")}" placeholder="imported-….tar.gz"></label>
      </div>
      <div class="pf-item-actions">
        ${btn("arrow-up", "Импортировать", "backup-import", "primary", "", !file)}
        ${file ? `<span class="pf-note">Выбран: ${esc(file.name)} (${esc(bytes(file.size))})</span>` : `<span class="pf-note">Файл не выбран</span>`}
      </div>
      <p class="pf-note">Архив проверяется по manifest.json: config/config.json и platform/platform.json, а в версии 2 — history.jsonl, automation-runs.jsonl, automation-state.json и файлы Matter storage (без matter.lock/matter.pid), с проверкой SHA-256. Максимум 16 MiB.</p>
    </div>` : note("Импорт, скачивание, восстановление, удаление и расписание бэкапов доступны только роли admin. Текущая роль: " + ((P.actor && P.actor.role) || "неизвестна") + ".");
    return `${head}${secError("backups")}${renderBackupResult()}
      ${settingsCard}
      <div class="card">
        <div class="card-head"><h3>${icon("database")}<span>Архивы (${items.length})</span></h3>${d.dir ? badge(d.dir, "") : ""}</div>
        <div class="pf-list">${list || emptyNote("Бэкапов пока нет.")}</div>
      </div>
      ${importCard}`;
  }

  /* ------------------------------------------------------------- Plugins */

  function canOperate() {
    return !!(P.actor && (P.actor.role === "admin" || P.actor.role === "operator"));
  }

  function clip(text, max) {
    const s = String(text == null ? "" : text);
    return s.length > max ? s.slice(0, max) + "…" : s;
  }

  function dv(key, def) {
    const v = P.draft[key];
    if (v === undefined || v === null) return def === undefined ? "" : def;
    return v;
  }

  function parseTags(raw) {
    const out = [];
    String(raw == null ? "" : raw).split(/[,\n]+/).forEach(part => {
      const s = part.trim();
      if (s && out.indexOf(s) < 0) out.push(s);
    });
    return out;
  }

  function intInRange(raw, label, min, max) {
    const s = trim(raw);
    const n = Number(s);
    if (s === "" || !isFinite(n) || Math.floor(n) !== n || n < min || n > max) {
      throw new Error(label + ": целое число " + min + ".." + max);
    }
    return n;
  }

  function netLocal() {
    if (!P.local.net) P.local.net = {};
    return P.local.net;
  }

  function findDeviceItem(id) {
    const d = P.data.devices || {};
    const items = d.items || [];
    for (let i = 0; i < items.length; i++) {
      if (items[i] && items[i].device && items[i].device.id === id) return items[i];
    }
    return null;
  }

  function findTemplate(id) {
    const d = P.data.devices || {};
    const list = d.templates || [];
    for (let i = 0; i < list.length; i++) {
      if (list[i] && list[i].template && list[i].template.id === id) return list[i];
    }
    return null;
  }

  async function reloadSections(list) {
    const jobs = (list || []).map(sec => load(sec, { silent: true, noRender: true }));
    await Promise.all(jobs);
    renderNow();
  }

  function pluginInvokeResultCard() {
    if (!isAdmin()) return "";
    const box = P.local.invokeResult;
    if (!box) return "";
    const inv = box.invocation || {};
    const hasOutput = inv.output !== undefined && inv.output !== null;
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("play")}<span>Результат вызова: ${esc(box.pluginId || inv.pluginId || "")}</span>${okBadge(!!inv.ok, "успешно", "ошибка")}${badge("exit " + (inv.exitCode != null ? inv.exitCode : "—"), "")}${badge((inv.ms != null ? inv.ms : "—") + " мс", "")}</h3>
        <button type="button" class="icon-btn" data-pfa="plugin-invoke-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${kvList([
        ["ID вызова", inv.id || "—"],
        ["Плагин", inv.pluginId || box.pluginId || "—"],
        ["Время", inv.ts ? fmtTime(inv.ts) + " (" + fmtAgo(inv.ts) + ")" : "—"],
        ["Ошибка", inv.error || "—"],
      ])}
      ${hasOutput ? `<div><p class="pf-note">JSON-вывод (stdout)</p>${jsonPre(inv.output)}</div>` : ""}
      ${inv.stdout ? `<div><p class="pf-note">stdout</p>${jsonPre(inv.stdout, "wrap")}</div>` : ""}
      ${inv.stderr ? `<div><p class="pf-note">stderr</p>${jsonPre(inv.stderr, "wrap")}</div>` : ""}
    </div>`;
  }

  function renderPluginDetailCard() {
    if (!isAdmin()) return "";
    const d = P.ui.pluginDetail;
    if (!d) return "";
    const p = d.plugin || {};
    return `<div class="card">
      <div class="card-head">
        <h3>${icon("code-2")}<span>Плагин: ${esc(p.name || p.id || "")}</span>${badge(p.id || "", "")}${p.enabled ? badge("включён", "ok") : badge("выключен", "")}</h3>
        <button type="button" class="icon-btn" data-pfa="plugin-detail-close" title="Закрыть">${icon("x")}</button>
      </div>
      ${jsonPre(d)}
    </div>`;
  }

  function renderPluginHistoryCard() {
    if (!isAdmin()) return "";
    if (P.ui.pluginHistory === null && !P.ui.pluginHistoryError) return "";
    const head = `<div class="card-head">
        <h3>${icon("clock")}<span>История вызовов плагинов${Array.isArray(P.ui.pluginHistory) ? " (" + P.ui.pluginHistory.length + ")" : ""}</span></h3>
        <div class="pf-item-actions">${btn("refresh-cw", "Обновить", "plugin-history", "ghost")}</div>
      </div>`;
    if (P.ui.pluginHistoryError) return `<div class="card">${head}${errorNote(P.ui.pluginHistoryError)}</div>`;
    const items = Array.isArray(P.ui.pluginHistory) ? P.ui.pluginHistory : [];
    const rows = items.map(inv => {
      const result = inv.error || (inv.output !== undefined && inv.output !== null ? JSON.stringify(inv.output) : "") || inv.stdout || "";
      return `<tr>
        <td>${esc(fmtTime(inv.ts))}</td>
        <td>${esc(inv.pluginId || "—")}</td>
        <td>${okBadge(!!inv.ok)}</td>
        <td>${esc(inv.exitCode != null ? inv.exitCode : "—")}</td>
        <td>${esc(inv.ms != null ? inv.ms + " мс" : "—")}</td>
        <td class="pf-wrap-any">${esc(clip(result, 240))}</td>
      </tr>`;
    }).join("");
    return `<div class="card">${head}
      ${items.length ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Когда</th><th>Плагин</th><th>OK</th><th>Exit</th><th>Время</th><th>Результат / ошибка</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("Вызовов плагинов ещё не было.")}
    </div>`;
  }

  function renderPlugins() {
    const admin = isAdmin();
    const head = sectionHead("Плагины", "Plugin System: внешние процессы (JSON stdin/stdout), таймаут и лимит вывода 64 KiB, история вызовов и маскировка env для не-admin.", "");
    const d = P.data.plugins;
    if (!d) return `${head}${secError("plugins")}${loadingNote()}`;
    const items = d.plugins || [];
    const list = items.map(it => {
      const p = it.plugin || {};
      const st = it.stats || {};
      const cmdText = Array.isArray(p.command) ? p.command.join(" ") : String(p.command || "");
      const envKeys = p.env && typeof p.env === "object" ? Object.keys(p.env) : [];
      return `<div class="pf-item">
        <div class="pf-item-head">
          <div class="pf-item-title">${icon("code-2")}<span>${esc(p.name || p.id)}</span><span class="pf-item-sub">${esc(p.id || "")}</span>${p.enabled ? badge("включён", "ok") : badge("выключен", "")}${st.failures ? badge("ошибок: " + st.failures, "bad") : ""}</div>
          <div class="pf-item-actions">
            ${admin ? btn("play", "Вызвать", "plugin-invoke", "primary", `data-id="${esc(p.id)}"`, !p.enabled) : ""}
            ${admin ? btn("search", "Детали", "plugin-detail", "ghost", `data-id="${esc(p.id)}"`) : ""}
            ${admin ? btn("pencil", "Изменить", "plugin-edit", "ghost", `data-id="${esc(p.id)}"`) : ""}
            ${admin ? btn("trash-2", "Удалить", "plugin-del", "danger", `data-id="${esc(p.id)}"`) : ""}
          </div>
        </div>
        ${p.description ? `<div class="pf-item-meta">${esc(p.description)}</div>` : ""}
        <div class="pf-item-meta pf-wrap-any">Команда: <code>${esc(clip(cmdText, 300))}</code> · таймаут ${esc(p.timeoutMs || "—")} мс${p.workDir ? " · workDir " + esc(p.workDir) : ""}${envKeys.length ? " · env: " + envKeys.map(k => `<code>${esc(k)}</code>`).join(" ") : ""}</div>
        <div class="pf-item-meta">Вызовов: ${esc(st.invocations || 0)}${st.lastRun ? " · последний: " + esc(fmtTime(st.lastRun)) + " (" + esc(fmtAgo(st.lastRun)) + ")" : ""}${st.lastRun ? (st.lastOK ? " · ок" : " · с ошибкой") : ""}${st.lastError ? " · ошибка: " + esc(st.lastError) : ""}${st.lastMs ? " · " + esc(st.lastMs) + " мс" : ""}</div>
      </div>`;
    }).join("");
    const maskNote = admin
      ? note("Плагин — внешний процесс: получает JSON-payload в stdin, печатает JSON в stdout. Таймаут 100..120000 мс, вывод ограничен 64 KiB. Значения env видны в «Деталях».")
      : note("Переменные окружения (env) скрыты как *** для ролей ниже admin. Создание, изменение, удаление, детали, история вызовов и запуск плагинов доступны только роли admin.");
    return `${head}${formSlot("plugins")}${secError("plugins")}${maskNote}
      ${pluginInvokeResultCard()}
      ${renderPluginDetailCard()}
      <div class="card">
        <div class="card-head"><h3>${icon("code-2")}<span>Плагины (${items.length})</span></h3>${admin ? btn("plus", "Новый плагин", "plugin-new", "primary") : ""}</div>
        <div class="pf-list">${list || emptyNote("Плагинов пока нет.")}</div>
      </div>
      ${renderPluginHistoryCard()}`;
  }

  function pluginFields() {
    return `${inp("id", "ID плагина", { disabled: !!P.form.id, placeholder: "my-plugin (пусто — сгенерировать)" })}
      ${inp("name", "Название", { placeholder: "Мой плагин" })}
      ${ta("description", "Описание", { span: true, rows: 2 })}
      ${ta("command", "Команда (строка или JSON-массив строк)", { span: true, rows: 2, placeholder: "node my-plugin.js  или  [\"node\",\"my-plugin.js\"]" })}
      ${ta("env", "Переменные окружения (KEY=VALUE построчно)", { span: true, rows: 3, placeholder: "KEY=VALUE" })}
      ${inp("timeoutMs", "Таймаут, мс (100..120000; пусто — 10000)", { type: "number", min: 100, max: 120000 })}
      ${inp("workDir", "Рабочая директория (workDir)", { span: true, placeholder: "необязательно; должна существовать на хосте" })}
      ${chk("enabled", "Включён", { span: true })}
      <p class="pf-note span-2">Строка команды выполняется через shell; JSON-массив — напрямую (exec). Пустой env очищает переменные. Вывод процесса ограничен 64 KiB.</p>`;
  }

  function pluginInvokeFields() {
    return `${ta("payload", "Payload (JSON, передаётся в stdin)", { span: true, cls: "pf-json", rows: 8, placeholder: '{"hello":"world"}' })}
      ${inp("timeoutMs", "Таймаут, мс (100..120000, необязательно)", { type: "number", min: 100, max: 120000, placeholder: "по умолчанию 30 с" })}`;
  }

  /* ------------------------------------------------------------ Security */

  function apikeyFields() {
    return `${inp("name", "Название ключа", { span: true, placeholder: "например, openwrt-hook" })}
      ${sel("role", "Роль", [
        { value: "viewer", label: "viewer — только чтение" },
        { value: "operator", label: "operator — управление" },
        { value: "admin", label: "admin — полный доступ" },
      ])}
      ${inp("expiresDays", "Срок действия, дней (необязательно)", { type: "number", min: 1, placeholder: "например, 90" })}
      <p class="pf-note span-2">Ключ показывается один раз после создания; в platform.json хранится только SHA-256. Передавайте его в заголовке X-API-Key или Authorization: Bearer rmk_... (либо ?api_key=).</p>`;
  }

  function renderSecurity() {
    const admin = isAdmin();
    const head = sectionHead("Безопасность", "Security Manager: текущая сессия, API-ключи с ролями и журнал событий безопасности.",
      btn("refresh-cw", "Обновить", "reload", "ghost"));
    const d = P.data.security;
    if (!d) return `${head}${secError("security")}${loadingNote()}`;
    const actor = P.actor || {};
    const sessionCard = `<div class="card">
      <div class="card-head"><h3>${icon("shield-check")}<span>Текущая сессия</span>${badge(actor.role || "—", actor.role === "admin" ? "ok" : "")}</h3></div>
      ${kvList([
        ["Пользователь", actor.name || "—"],
        ["Роль", actor.role || "—"],
        ["Способ входа", actor.via || "—"],
      ])}
      <p class="pf-note">Роли: viewer — только GET; operator — управление устройствами, реле, автоматизациями, HTTP, сетью, диагностикой и контроллером Matter; admin — всё, включая API-ключи, плагины, бэкапы и restore.</p>
    </div>`;
    let keysCard;
    if (!admin || d.keys === null) {
      keysCard = `<div class="card">
        <div class="card-head"><h3>${icon("key-round")}<span>API-ключи</span>${badge("только admin", "")}</h3></div>
        ${note("Список API-ключей доступен только роли admin. " + (!admin || d.keysStatus === 403 ? "Текущая роль: " + (actor.role || "?") + "." : (d.keysError || "")))}
      </div>`;
    } else {
      const keys = d.keys || [];
      const reveal = admin ? P.ui.revealKey : null;
      const revealCard = reveal
        ? `<div class="pf-alert ok">${icon("key-round")}<div><strong>Новый API-ключ (показывается один раз):</strong> <code class="pf-key">${esc(reveal)}</code></div><div class="pf-item-actions">${btn("copy", "Копировать", "key-copy", "ghost")}${btn("x", "Скрыть", "key-reveal-close", "ghost")}</div></div>`
        : "";
      const rows = keys.map(k => `<tr>
        <td>${esc(k.name || "")}<div class="pf-item-meta pf-mono">${esc(k.id || "")}</div></td>
        <td><code>${esc(k.prefix || "")}…</code></td>
        <td>${badge(k.role || "—", k.role === "admin" ? "accent" : "")}</td>
        <td>${esc(fmtTime(k.createdAt))}</td>
        <td>${k.expiresAt ? esc(fmtTime(k.expiresAt)) : "—"}</td>
        <td>${k.lastUsedAt ? esc(fmtTime(k.lastUsedAt)) : "—"}</td>
        <td>${k.revoked ? badge("отозван", "bad") : badge("активен", "ok")}</td>
        <td>${admin && !k.revoked ? `<button type="button" class="btn small danger" data-pfa="key-revoke" data-id="${esc(k.id)}">${icon("trash-2")}<span>Отозвать</span></button>` : ""}</td>
      </tr>`).join("");
      keysCard = `<div class="card">
        <div class="card-head"><h3>${icon("key-round")}<span>API-ключи (${keys.length})</span></h3>${admin ? btn("plus", "Новый ключ", "apikey-new", "primary") : ""}</div>
        ${d.keysError ? errorNote("API-ключи: " + d.keysError) : ""}
        ${revealCard}
        ${keys.length ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Ключ</th><th>Префикс</th><th>Роль</th><th>Создан</th><th>Истекает</th><th>Последнее использование</th><th>Статус</th><th></th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyNote("API-ключей пока нет.")}
      </div>`;
    }
    const events = d.events || [];
    const evRows = events.map(e => `<tr>
      <td>${esc(fmtTime(e.ts))}</td>
      <td>${esc(e.kind || "")}</td>
      <td>${esc(e.actor || "—")}</td>
      <td>${esc(e.remote || "—")}</td>
      <td>${okBadge(!!e.ok)}</td>
      <td class="pf-wrap-any">${esc(e.detail || "")}</td>
    </tr>`).join("");
    const eventsCard = `<div class="card">
      <div class="card-head"><h3>${icon("list")}<span>Журнал событий безопасности (${events.length}${d.eventsTotal ? " из " + d.eventsTotal : ""})</span>${d.eventsMax ? badge("лимит " + d.eventsMax, "") : ""}</h3></div>
      ${d.eventsError ? errorNote("Журнал: " + d.eventsError) : ""}
      ${evRows ? `<div class="table-wrap"><table class="pf-table-small"><thead><tr><th>Время</th><th>Событие</th><th>Пользователь</th><th>IP</th><th>OK</th><th>Детали</th></tr></thead><tbody>${evRows}</tbody></table></div>` : emptyNote("Событий пока нет.")}
    </div>`;
    return `${head}${formSlot("security")}${secError("security")}${sessionCard}${keysCard}${eventsCard}`;
  }

  /* ------------------------------------------------------- Events (WS) */

  function renderEvents() {
    const head = sectionHead("События WebSocket", "Канал /api/ws: команды ping/state/topics, приветствие hello и поток событий state/log/audit/platform.", "");
    const st = P.ui.ws || { status: "closed", info: "", log: [] };
    const statusCls = st.status === "open" ? "ok" : st.status === "connecting" ? "warn" : "bad";
    const statusText = st.status === "open" ? "открыто" : st.status === "connecting" ? "подключение…" : "закрыто";
    const type = trim(dv("ws.type", "ping")) || "ping";
    let fields = `<label class="field"><span>Команда</span><select name="ws.type" data-pfu="ws.type" data-pf-re>
      ${["ping", "state", "topics"].map(x => `<option value="${x}"${type === x ? " selected" : ""}>${x}</option>`).join("")}
    </select></label>`;
    if (type === "state") {
      fields += `<label class="field"><span>topic (один topic; пусто — снимок)</span><input type="text" name="ws.topic" data-pfu="ws.topic" value="${esc(dv("ws.topic", ""))}" placeholder="router.ext.dev.sensor"></label>
        <label class="field"><span>limit (для снимка, 1..1000)</span><input type="number" name="ws.limit" data-pfu="ws.limit" min="1" max="1000" value="${esc(dv("ws.limit", ""))}" placeholder="200"></label>`;
    } else if (type === "topics") {
      fields += `<label class="field span-2"><span>pattern (необязательно)</span><input type="text" name="ws.pattern" data-pfu="ws.pattern" value="${esc(dv("ws.pattern", ""))}" placeholder="router.*"></label>`;
    }
    fields += `<label class="field"><span>id запроса (необязательно)</span><input type="text" name="ws.id" data-pfu="ws.id" value="${esc(dv("ws.id", ""))}" placeholder="например, 1"></label>`;
    const connectDisabled = st.status === "open" || st.status === "connecting";
    return `${head}
      <div class="card">
        <div class="card-head">
          <h3>${icon("plug")}<span>Соединение</span><span id="pf-ws-dot" class="pf-dot ${statusCls}"></span><span id="pf-ws-status">${esc(statusText)}</span><span id="pf-ws-info" class="pf-item-sub">${esc(st.info || "—")}</span></h3>
          <div class="pf-item-actions">
            <button type="button" class="btn small primary" data-pfa="ws-connect"${connectDisabled ? " disabled" : ""}>${icon("plug")}<span>Подключиться</span></button>
            <button type="button" class="btn small" data-pfa="ws-disconnect"${st.status === "closed" ? " disabled" : ""}>${icon("x")}<span>Отключиться</span></button>
            <button type="button" class="btn small ghost" data-pfa="ws-clear">${icon("trash-2")}<span>Очистить лог</span></button>
          </div>
        </div>
        <p class="pf-note">В token-режиме токен подставляется в URL как ?token=... (в логе маскируется). В password-режиме используется cookie rm_session. Сервер шлёт hello, pong/state/topics с тем же id и события state/log/audit/platform.</p>
        <div class="pf-form-grid">${fields}
          <div class="span-2"><button type="button" class="btn small primary" data-pfa="ws-send"${st.status === "open" ? "" : " disabled"}>${icon("arrow-up")}<span>Отправить</span></button></div>
        </div>
      </div>
      <div class="card">
        <div class="card-head"><h3>${icon("terminal")}<span>Лог WebSocket</span></h3></div>
        <div class="pf-log" id="pf-ws-log">${wsLogHtml()}</div>
      </div>`;
  }

  /* ------------------------------------------------------- form renderer */

  function rgroupFields() {
    return `${inp("id", "ID группы", { disabled: !!P.form.id, placeholder: "living-room (пусто — сгенерировать)" })}
      ${inp("name", "Название", { placeholder: "Гостиная — свет" })}
      ${ta("members", "Участники: по одному на строку, «device control»", { span: true, rows: 6, placeholder: "kitchen_relay.switch" })}
      <p class="pf-note span-2">Каждая непустая строка — «device control» через пробел. Устройство и контрол должны существовать в config.json; сервер проверит группу.</p>`;
  }

  function renderForm() {
    const f = P.form;
    if (!f) return "";
    let fields = "";
    switch (f.kind) {
      case "device-new":
      case "device-edit": fields = deviceJsonFields(); break;
      case "device-meta": fields = deviceMetaFields(); break;
      case "room-new":
      case "room-edit": fields = roomFields(); break;
      case "tpl-new":
      case "tpl-edit": fields = tplFields(); break;
      case "tpl-device": fields = tplDeviceFields(); break;
      case "sensor-edit": fields = sensorFields(); break;
      case "rgroup-new":
      case "rgroup-edit": fields = rgroupFields(); break;
      case "auto-new":
      case "auto-edit": fields = autoFormFields(); break;
      case "http-request": fields = httpFormFields(); break;
      case "net-ping": fields = netPingFields(); break;
      case "ctrl-discover": fields = ctrlDiscoverFields(); break;
      case "ctrl-commission": fields = ctrlCommissionFields(); break;
      case "ctrl-decommission": fields = ctrlDecommissionFields(); break;
      case "plugin-new":
      case "plugin-edit": fields = pluginFields(); break;
      case "plugin-invoke": fields = pluginInvokeFields(); break;
      case "apikey-new": fields = apikeyFields(); break;
      default: fields = `<p class="pf-note span-2">Неизвестный тип формы: ${esc(f.kind || "")}</p>`;
    }
    return formCard(fields);
  }

  function render() {
    return renderHTML();
  }

  /* ---------------------------------------------------------- form submit */

  async function submitKind(f) {
    const v = f.values || {};
    switch (f.kind) {
      case "device-new":
      case "device-edit": {
        const raw = trim(v.json);
        if (!raw) throw new Error("JSON устройства обязателен");
        let dev;
        try { dev = JSON.parse(raw); } catch (e) { throw new Error("Некорректный JSON: " + e.message); }
        if (!dev || typeof dev !== "object" || Array.isArray(dev)) throw new Error("JSON должен быть объектом config.Device");
        if (f.kind === "device-edit") {
          if (!dev.id) dev.id = f.id;
          if (dev.id !== f.id) throw new Error("id устройства менять нельзя: " + f.id + " → " + dev.id);
          const res = await api("/api/platform/devices/" + encodeURIComponent(f.id), { method: "PUT", body: dev });
          return { message: "Устройство сохранено: " + ((res.device && res.device.id) || f.id), reload: ["devices", "overview"] };
        }
        const res = await api("/api/platform/devices", { method: "POST", body: dev });
        return { message: "Устройство создано: " + ((res.device && res.device.id) || ""), reload: ["devices", "overview"] };
      }
      case "device-meta": {
        const body = {
          roomId: trim(v.roomId),
          driver: trim(v.driver),
          template: trim(v.template),
          notes: String(v.notes == null ? "" : v.notes),
          tags: parseTags(v.tags),
          favorite: !!v.favorite,
        };
        await api("/api/platform/devices/" + encodeURIComponent(f.id) + "/meta", { method: "PATCH", body });
        return { message: "Метаданные сохранены", reload: ["devices"] };
      }
      case "room-new":
      case "room-edit": {
        const name = trim(v.name);
        if (!name) throw new Error("Название комнаты обязательно");
        const body = { name, icon: trim(v.icon), notes: String(v.notes == null ? "" : v.notes) };
        if (f.kind === "room-new") {
          if (has(v.id)) body.id = trim(v.id);
          const res = await api("/api/platform/rooms", { method: "POST", body });
          return { message: "Комната создана: " + ((res.room && res.room.id) || ""), reload: ["devices", "overview"] };
        }
        await api("/api/platform/rooms/" + encodeURIComponent(f.id), { method: "PUT", body });
        return { message: "Комната сохранена", reload: ["devices"] };
      }
      case "tpl-new":
      case "tpl-edit": {
        const name = trim(v.name);
        if (!name) throw new Error("Название шаблона обязательно");
        const raw = trim(v.definition);
        if (!raw) throw new Error("Определение шаблона (JSON) обязательно");
        let def;
        try { def = JSON.parse(raw); } catch (e) { throw new Error("definition: некорректный JSON: " + e.message); }
        if (!def || typeof def !== "object" || Array.isArray(def)) throw new Error("definition должен быть объектом config.Device");
        const body = { name, description: trim(v.description), vendor: trim(v.vendor), model: trim(v.model), definition: def };
        if (f.kind === "tpl-new") {
          if (has(v.id)) body.id = trim(v.id);
          const res = await api("/api/platform/templates", { method: "POST", body });
          return { message: "Шаблон создан: " + ((res.template && res.template.id) || ""), reload: ["devices", "overview"] };
        }
        const res = await api("/api/platform/templates/" + encodeURIComponent(f.id), { method: "PUT", body });
        return { message: "Шаблон сохранён: " + ((res.template && res.template.id) || f.id), reload: ["devices"] };
      }
      case "tpl-device": {
        const body = { enabled: !!v.enabled };
        if (has(v.id)) body.id = trim(v.id);
        if (has(v.name)) body.name = trim(v.name);
        if (has(v.url)) body.url = trim(v.url);
        if (has(v.method)) body.method = trim(v.method);
        if (has(v.intervalSec)) body.intervalSec = intInRange(v.intervalSec, "intervalSec", 5, 86400);
        if (has(v.timeoutSec)) body.timeoutSec = intInRange(v.timeoutSec, "timeoutSec", 1, 120);
        const res = await api("/api/platform/templates/" + encodeURIComponent(f.id) + "/devices", { method: "POST", body });
        return { message: "Устройство создано: " + ((res.device && res.device.id) || ""), reload: ["devices", "overview"] };
      }
      case "sensor-edit": {
        const device = f.device || "";
        const sensor = f.sensor || "";
        if (!device || !sensor) throw new Error("Не указан сенсор");
        const scale = toNum(v.scale);
        if (!isFinite(scale)) throw new Error("scale должен быть числом");
        const offset = toNum(v.offset);
        if (!isFinite(offset)) throw new Error("offset должен быть числом");
        const fdRaw = trim(v.fractionDigits);
        const fractionDigits = fdRaw === "" ? 0 : Number(fdRaw);
        if (!isFinite(fractionDigits) || Math.floor(fractionDigits) !== fractionDigits || fractionDigits < 0 || fractionDigits > 10) {
          throw new Error("fractionDigits: целое число 0..10");
        }
        const patch = { scale, offset, fractionDigits, unit: trim(v.unit), name: trim(v.name) };
        if (has(v.min)) {
          const min = toNum(v.min);
          if (!isFinite(min)) throw new Error("min должен быть числом");
          patch.min = min;
        }
        if (has(v.max)) {
          const max = toNum(v.max);
          if (!isFinite(max)) throw new Error("max должен быть числом");
          patch.max = max;
        }
        await api("/api/platform/sensors/" + encodeURIComponent(device) + "/" + encodeURIComponent(sensor), { method: "PATCH", body: patch });
        return { message: "Калибровка сохранена: " + device + "." + sensor, reload: ["sensors"] };
      }
      case "rgroup-new":
      case "rgroup-edit": {
        const name = trim(v.name);
        if (!name) throw new Error("Название группы обязательно");
        const members = [];
        String(v.members == null ? "" : v.members).split(/\r?\n/).forEach((line, idx) => {
          const t = line.trim();
          if (!t) return;
          const parts = t.split(/\s+/);
          if (parts.length !== 2) throw new Error("Строка " + (idx + 1) + ": нужен формат «device control»");
          members.push({ device: parts[0], control: parts[1] });
        });
        if (!members.length) throw new Error("Добавьте хотя бы одного участника (device control)");
        const body = { name, members };
        if (f.kind === "rgroup-new") {
          if (has(v.id)) body.id = trim(v.id);
          const res = await api("/api/platform/relay-groups", { method: "POST", body });
          return { message: "Группа создана: " + ((res.group && res.group.id) || ""), reload: ["relays"] };
        }
        await api("/api/platform/relay-groups/" + encodeURIComponent(f.id), { method: "PUT", body });
        return { message: "Группа сохранена", reload: ["relays"] };
      }
      case "auto-new":
      case "auto-edit": {
        const a = buildAutomation();
        if (f.kind === "auto-new") {
          const res = await api("/api/platform/automations", { method: "POST", body: a });
          return { message: "Автоматизация создана: " + ((res.automation && res.automation.id) || ""), reload: ["automations", "overview"] };
        }
        a.id = f.id;
        const res = await api("/api/platform/automations/" + encodeURIComponent(f.id), { method: "PUT", body: a });
        return { message: "Автоматизация сохранена: " + ((res.automation && res.automation.id) || f.id), reload: ["automations"] };
      }
      case "http-request": {
        const req = buildHttpRequest(v);
        if (v.enqueue) {
          const body = { request: req };
          if (has(v.queue)) body.queue = trim(v.queue);
          if (has(v.workers)) body.workers = intInRange(v.workers, "workers", 1, 64);
          const job = await api("/api/platform/http/jobs", { method: "POST", body });
          P.local.httpJob = job;
          return { message: "Задание поставлено в очередь: " + (job.id || ""), reload: ["http"] };
        }
        const res = await api("/api/platform/http/request", { method: "POST", body: req });
        P.local.httpResult = res;
        const ok = !!res.ok;
        const text = ok
          ? "Запрос выполнен: HTTP " + (res.status || "—")
          : "Запрос завершился с ошибкой: " + (res.error || (res.status ? "HTTP " + res.status : "нет ответа"));
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["http"] };
      }
      case "net-ping": {
        const host = trim(v.host);
        if (!host) throw new Error("Хост обязателен");
        const params = ["host=" + encodeURIComponent(host)];
        if (has(v.count)) params.push("count=" + intInRange(v.count, "count", 1, 10));
        if (has(v.timeoutSec)) params.push("timeoutSec=" + intInRange(v.timeoutSec, "timeoutSec", 1, 30));
        const res = await api("/api/platform/network/ping?" + params.join("&"));
        P.local.netPing = res;
        const ok = !!res.ok;
        const text = ok
          ? "Ping успешен: " + (res.host || host) + (res.durationMs != null ? " (" + res.durationMs + " мс)" : "")
          : "Ping не удался: " + (res.host || host) + (res.error ? " — " + res.error : "");
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["network"] };
      }
      case "ctrl-discover": {
        const body = {};
        if (has(v.timeoutMs)) body.timeoutMs = intInRange(v.timeoutMs, "timeoutMs", 1000, 300000);
        if (has(v.vendorId)) body.vendorId = intInRange(v.vendorId, "vendorId", 1, 65535);
        if (has(v.productId)) body.productId = intInRange(v.productId, "productId", 1, 65535);
        if (has(v.discriminator)) body.discriminator = intInRange(v.discriminator, "discriminator", 0, 4095);
        const data = await api("/api/platform/matter/controller/discover", { method: "POST", body });
        P.local.ctrlResult = { title: "Поиск узлов (discover)", data };
        P.local.ctrlError = "";
        const count = data && data.count != null ? data.count : (((data && data.nodes) || []).length);
        try { P.local.ctrlNodes = await api("/api/platform/matter/controller/nodes"); } catch (e) {}
        const ok = !data || data.ok !== false;
        const text = ok ? "Поиск завершён: найдено узлов " + count : "Поиск не удался: " + ((data && data.error) || "ошибка sidecar");
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["matter"] };
      }
      case "ctrl-commission": {
        const body = {};
        if (has(v.pairingCode)) body.pairingCode = trim(v.pairingCode);
        if (has(v.passcode)) body.passcode = intInRange(v.passcode, "passcode", 1, 99999998);
        if (!body.pairingCode && !body.passcode) throw new Error("Укажите pairing code или passcode");
        if (has(v.discriminator)) body.discriminator = intInRange(v.discriminator, "discriminator", 0, 4095);
        if (has(v.vendorId)) body.vendorId = intInRange(v.vendorId, "vendorId", 1, 65535);
        if (has(v.productId)) body.productId = intInRange(v.productId, "productId", 1, 65535);
        if (has(v.timeoutMs)) body.timeoutMs = intInRange(v.timeoutMs, "timeoutMs", 5000, 300000);
        const data = await api("/api/platform/matter/controller/commission", { method: "POST", body });
        P.local.ctrlResult = { title: "Подключение узла (commission)", data };
        P.local.ctrlError = "";
        try { P.local.ctrlNodes = await api("/api/platform/matter/controller/nodes"); } catch (e) {}
        const ok = !data || data.ok !== false;
        const text = ok
          ? "Узел подключён" + (data && data.node && data.node.name ? ": " + data.node.name : "")
          : "Узел не подключён: " + ((data && data.error) || "ошибка sidecar");
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["matter"] };
      }
      case "ctrl-decommission": {
        const id = trim(v.id);
        if (!id) throw new Error("Укажите ID узла (nodeId)");
        const body = { id, force: !!v.force };
        if (has(v.timeoutMs)) body.timeoutMs = intInRange(v.timeoutMs, "timeoutMs", 5000, 300000);
        const data = await api("/api/platform/matter/controller/decommission", { method: "POST", body });
        P.local.ctrlResult = { title: "Отключение узла (decommission)", data };
        P.local.ctrlError = "";
        try { P.local.ctrlNodes = await api("/api/platform/matter/controller/nodes"); } catch (e) {}
        const ok = !data || data.ok !== false;
        const text = ok
          ? "Узел отключён: " + id + (data && data.forced ? " (force)" : "") + (data && data.warning ? " — " + data.warning : "")
          : "Не удалось отключить узел: " + ((data && data.error) || "ошибка sidecar");
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["matter"] };
      }
      case "plugin-new":
      case "plugin-edit": {
        const cmdText = trim(v.command);
        if (!cmdText) throw new Error("Команда обязательна");
        let command;
        if (cmdText.charAt(0) === "[") {
          try { command = JSON.parse(cmdText); } catch (e) { throw new Error("command: некорректный JSON-массив: " + e.message); }
          if (!Array.isArray(command) || command.some(x => typeof x !== "string")) throw new Error("command: JSON должен быть массивом строк");
        } else {
          command = cmdText;
        }
        const body = { name: trim(v.name), description: trim(v.description), command, enabled: !!v.enabled };
        if (has(v.env)) body.env = parseEqLines(v.env);
        if (has(v.timeoutMs)) body.timeoutMs = intInRange(v.timeoutMs, "timeoutMs", 100, 120000);
        if (has(v.workDir)) body.workDir = trim(v.workDir);
        if (f.kind === "plugin-new") {
          if (has(v.id)) body.id = trim(v.id);
          const res = await api("/api/platform/plugins", { method: "POST", body });
          return { message: "Плагин создан: " + ((res.plugin && res.plugin.id) || ""), reload: ["plugins", "overview"] };
        }
        const res = await api("/api/platform/plugins/" + encodeURIComponent(f.id), { method: "PUT", body });
        return { message: "Плагин сохранён: " + ((res.plugin && res.plugin.id) || f.id), reload: ["plugins"] };
      }
      case "plugin-invoke": {
        const raw = trim(v.payload);
        let payload = {};
        if (raw) {
          try { payload = JSON.parse(raw); } catch (e) { throw new Error("payload: некорректный JSON: " + e.message); }
        }
        const body = { payload };
        if (has(v.timeoutMs)) body.timeoutMs = intInRange(v.timeoutMs, "timeoutMs", 100, 120000);
        let inv;
        try {
          inv = await api("/api/platform/plugins/" + encodeURIComponent(f.id) + "/invoke", { method: "POST", body });
        } catch (e) {
          if (e.data && typeof e.data === "object" && e.data.pluginId && typeof e.data.ok === "boolean") inv = e.data;
          else throw e;
        }
        P.local.invokeResult = { pluginId: f.id, invocation: inv || {} };
        const ok = !!(inv && inv.ok);
        const text = ok ? "Плагин выполнен успешно" : "Плагин завершился с ошибкой" + (inv && inv.error ? ": " + inv.error : "");
        return { alert: { text, kind: ok ? "ok" : "bad" }, reload: ["plugins"] };
      }
      case "apikey-new": {
        const name = trim(v.name);
        if (!name) throw new Error("Укажите название ключа");
        const body = { name, role: v.role || "viewer" };
        if (has(v.expiresDays)) {
          const days = Number(trim(v.expiresDays));
          if (!isFinite(days) || days <= 0) throw new Error("expiresDays: положительное число дней");
          body.expiresAt = Date.now() + Math.round(days * 86400000);
        }
        const res = await api("/api/platform/api-keys", { method: "POST", body });
        P.ui.revealKey = res.key || "";
        return { message: "Ключ создан: " + ((res.apiKey && res.apiKey.id) || "") + ". Скопируйте его сейчас — больше он не показывается.", reload: ["security", "overview"] };
      }
      default:
        throw new Error("Неизвестный тип формы: " + (f.kind || ""));
    }
  }

  /* ------------------------------------------------------------ dispatch */

  async function dispatch(act, el) {
    switch (act) {
      case "reload": {
        P.alert = null;
        if (P.section === "events") {
          refreshEventsDom();
          if (P.ui.ws.status === "closed" && !P.ui.socket) wsConnect();
          renderNow();
          return;
        }
        await load(P.section, { noRender: true });
        renderNow();
        return;
      }
      case "alert-close": {
        P.alert = null;
        renderNow();
        return;
      }
      case "form-cancel": {
        if (P.form && !P.form.busy) {
          P.form = null;
          renderNow();
        }
        return;
      }
      case "pf-tab": {
        const key = el.dataset.key || "";
        if (key) P.ui[key] = el.dataset.val || "";
        renderNow();
        return;
      }

      /* ---- Devices / rooms / templates ---- */

      case "device-new": {
        openForm("device-new", "devices", {
          title: "Новое устройство",
          intro: "Полное описание устройства в формате config.Device (JSON). После сохранения устройство появится в config.json и начнёт опрашиваться.",
          submitLabel: "Создать",
          values: { json: sampleDeviceJson() },
        });
        return;
      }
      case "device-edit": {
        const id = el.dataset.id || "";
        const it = findDeviceItem(id);
        if (!it) throw new Error("Устройство не найдено: " + id);
        openForm("device-edit", "devices", {
          id,
          title: "Устройство: " + (it.device.name || id),
          intro: "Редактирование config.Device целиком. id менять нельзя; сервер проверит конфигурацию (config.Validate).",
          submitLabel: "Сохранить",
          values: { json: JSON.stringify(it.device, null, 2) },
        });
        return;
      }
      case "device-meta": {
        const id = el.dataset.id || "";
        const it = findDeviceItem(id);
        if (!it) throw new Error("Устройство не найдено: " + id);
        const meta = it.meta || {};
        openForm("device-meta", "devices", {
          id,
          title: "Метаданные: " + (it.device.name || id),
          intro: "Комната, драйвер, шаблон, теги и заметки хранятся в platform.json и не меняют config.json.",
          submitLabel: "Сохранить",
          values: {
            roomId: meta.roomId || "",
            driver: meta.driver || "",
            template: meta.template || "",
            tags: (meta.tags || []).join(", "),
            notes: meta.notes || "",
            favorite: !!meta.favorite,
          },
        });
        return;
      }
      case "device-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить устройство " + id + " из config.json?")) return;
        await api("/api/platform/devices/" + encodeURIComponent(id), { method: "DELETE" });
        if (P.local.hist && P.local.hist.device === id) P.local.hist = null;
        P.alert = { text: "Устройство удалено: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["devices", "overview"]);
        return;
      }
      case "room-new": {
        openForm("room-new", "devices", {
          title: "Новая комната",
          intro: "Комната хранится в platform.json и используется для группировки устройств и сенсоров.",
          submitLabel: "Создать",
          values: { id: "", name: "", icon: "", notes: "" },
        });
        return;
      }
      case "room-edit": {
        const id = el.dataset.id || "";
        const rooms = (P.data.devices && P.data.devices.rooms) || [];
        let room = null;
        for (let i = 0; i < rooms.length; i++) {
          if (rooms[i] && rooms[i].room && rooms[i].room.id === id) { room = rooms[i].room; break; }
        }
        if (!room) throw new Error("Комната не найдена: " + id);
        openForm("room-edit", "devices", {
          id,
          title: "Комната: " + (room.name || id),
          submitLabel: "Сохранить",
          values: { id: room.id, name: room.name || "", icon: room.icon || "", notes: room.notes || "" },
        });
        return;
      }
      case "room-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить комнату " + id + "? Устройства будут отвязаны от неё.")) return;
        await api("/api/platform/rooms/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Комната удалена: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["devices"]);
        return;
      }
      case "tpl-new": {
        openForm("tpl-new", "devices", {
          title: "Новый шаблон",
          intro: "Шаблон содержит готовое определение config.Device; из него можно создавать устройства в один клик.",
          submitLabel: "Создать",
          values: { id: "", name: "", description: "", vendor: "", model: "", definition: sampleDeviceJson() },
        });
        return;
      }
      case "tpl-edit": {
        const id = el.dataset.id || "";
        const it = findTemplate(id);
        if (!it) throw new Error("Шаблон не найден: " + id);
        if (it.builtin) throw new Error("Встроенный шаблон доступен только для чтения");
        const tpl = it.template || {};
        openForm("tpl-edit", "devices", {
          id,
          title: "Шаблон: " + (tpl.name || id),
          intro: "Определение шаблона — JSON config.Device. Встроенные шаблоны (builtin-*) изменить нельзя.",
          submitLabel: "Сохранить",
          values: {
            id: tpl.id || id,
            name: tpl.name || "",
            description: tpl.description || "",
            vendor: tpl.vendor || "",
            model: tpl.model || "",
            definition: JSON.stringify(tpl.definition || {}, null, 2),
          },
        });
        return;
      }
      case "tpl-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить шаблон " + id + "? Уже созданные устройства останутся.")) return;
        await api("/api/platform/templates/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Шаблон удалён: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["devices"]);
        return;
      }
      case "tpl-use": {
        const id = el.dataset.id || "";
        const it = findTemplate(id);
        if (!it) throw new Error("Шаблон не найден: " + id);
        const tpl = it.template || {};
        const def = tpl.definition || {};
        openForm("tpl-device", "devices", {
          id,
          title: "Устройство из шаблона: " + (tpl.name || id),
          intro: "Будут применены сенсоры и контролы шаблона. URL обязателен, если его нет в шаблоне; пустые поля берутся из шаблона.",
          submitLabel: "Создать устройство",
          values: { id: "", name: tpl.name || "", url: def.url || "", method: "", intervalSec: "", timeoutSec: "", enabled: true },
        });
        return;
      }

      /* ---- Sensors ---- */

      case "sensor-edit": {
        const device = el.dataset.device || "";
        const sensor = el.dataset.sensor || "";
        const rows = (P.data.sensors && P.data.sensors.sensors) || [];
        let s = null;
        for (let i = 0; i < rows.length; i++) {
          if (rows[i] && rows[i].sensor && rows[i].sensor.device === device && rows[i].sensor.sensor === sensor) { s = rows[i].sensor; break; }
        }
        if (!s) throw new Error("Сенсор не найден: " + device + "." + sensor);
        openForm("sensor-edit", "sensors", {
          id: device + "." + sensor,
          title: "Калибровка: " + (s.name || sensor),
          intro: "Изменения применяются к config.json. scale, offset и fractionDigits передаются всегда; min/max — только если заполнены.",
          submitLabel: "Сохранить",
          values: {
            scale: s.scale != null ? String(s.scale) : "0",
            offset: s.offset != null ? String(s.offset) : "0",
            min: s.min != null ? String(s.min) : "",
            max: s.max != null ? String(s.max) : "",
            fractionDigits: s.fractionDigits != null ? String(s.fractionDigits) : "0",
            unit: s.unit || "",
            name: s.name || "",
          },
        });
        P.form.device = device;
        P.form.sensor = sensor;
        return;
      }
      case "sensor-history": {
        const device = el.dataset.device || "";
        const sensor = el.dataset.sensor || "";
        const data = await api("/api/platform/sensors/history?device=" + encodeURIComponent(device) + "&sensor=" + encodeURIComponent(sensor) + "&maxPoints=500");
        P.local.hist = { device, sensor, result: data };
        renderNow();
        return;
      }
      case "hist-close": {
        P.local.hist = null;
        renderNow();
        return;
      }

      /* ---- Relays ---- */

      case "relay-set": {
        const device = el.dataset.device || "";
        const control = el.dataset.control || "";
        const on = el.dataset.on === "1";
        const res = await api("/api/platform/relays/" + encodeURIComponent(device) + "/" + encodeURIComponent(control) + "/set", { method: "POST", body: { on } });
        P.alert = { text: device + "." + control + " → " + (res.value ? "вкл" : "выкл"), kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["relays"]);
        return;
      }
      case "relay-toggle": {
        const device = el.dataset.device || "";
        const control = el.dataset.control || "";
        const res = await api("/api/platform/relays/" + encodeURIComponent(device) + "/" + encodeURIComponent(control) + "/toggle", { method: "POST", body: {} });
        P.alert = { text: device + "." + control + " → " + (res.value ? "вкл" : "выкл"), kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["relays"]);
        return;
      }
      case "rgroup-new": {
        openForm("rgroup-new", "relays", {
          title: "Новая группа реле",
          intro: "Группа переключает несколько контролов устройств одной операцией.",
          submitLabel: "Создать",
          values: { id: "", name: "", members: "" },
        });
        return;
      }
      case "rgroup-edit": {
        const id = el.dataset.id || "";
        const groups = (P.data.relays && P.data.relays.groups) || [];
        let g = null;
        for (let i = 0; i < groups.length; i++) {
          if (groups[i] && groups[i].id === id) { g = groups[i]; break; }
        }
        if (!g) throw new Error("Группа не найдена: " + id);
        openForm("rgroup-edit", "relays", {
          id,
          title: "Группа: " + (g.name || id),
          submitLabel: "Сохранить",
          values: {
            id: g.id || id,
            name: g.name || "",
            members: (g.members || []).map(m => m.device + " " + m.control).join("\n"),
          },
        });
        return;
      }
      case "rgroup-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить группу реле " + id + "?")) return;
        await api("/api/platform/relay-groups/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Группа удалена: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["relays"]);
        return;
      }
      case "rgroup-switch": {
        const id = el.dataset.id || "";
        const val = el.dataset.val || "toggle";
        const body = val === "toggle" ? {} : { on: val === "on" };
        let res;
        try {
          res = await api("/api/platform/relay-groups/" + encodeURIComponent(id) + "/switch", { method: "POST", body });
        } catch (e) {
          if (e.data && typeof e.data === "object" && e.data.groupId) res = e.data;
          else throw e;
        }
        P.local.rgroupResult = res;
        const ok = !!res.ok;
        P.alert = { text: ok ? "Группа переключена: " + id : "Группа переключена с ошибками: " + id, kind: ok ? "ok" : "bad" };
        toast(P.alert.text, P.alert.kind);
        await reloadSections(["relays"]);
        return;
      }
      case "rgroup-result-close": {
        P.local.rgroupResult = null;
        renderNow();
        return;
      }

      /* ---- Automations ---- */

      case "auto-new": {
        openForm("auto-new", "automations", {
          title: "Новая автоматизация",
          intro: "Триггеры state (условие на topic) или schedule (расписание), шаги action / http / set.",
          submitLabel: "Создать",
          values: autoFormValues({ enabled: true, triggers: [{ type: "state", condition: { op: "eq" } }], do: [{ action: "" }] }),
        });
        return;
      }
      case "auto-edit": {
        const id = el.dataset.id || "";
        const list = (P.data.automations && P.data.automations.automations) || [];
        let a = null;
        for (let i = 0; i < list.length; i++) {
          if (list[i] && list[i].id === id) { a = list[i]; break; }
        }
        if (!a) throw new Error("Автоматизация не найдена: " + id);
        openForm("auto-edit", "automations", {
          id,
          title: "Автоматизация: " + (a.name || id),
          intro: "Шаги: action — имя из config.actions; http — запрос; set — запись значения в state.",
          submitLabel: "Сохранить",
          values: autoFormValues(a),
        });
        return;
      }
      case "auto-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить автоматизацию " + id + "?")) return;
        await api("/api/platform/automations/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Автоматизация удалена: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["automations", "overview"]);
        return;
      }
      case "auto-run": {
        const id = el.dataset.id || "";
        let rec;
        try {
          rec = await api("/api/platform/automations/" + encodeURIComponent(id) + "/run", { method: "POST", body: {} });
        } catch (e) {
          if (e.data && typeof e.data === "object" && e.data.automationId) rec = e.data;
          else throw e;
        }
        P.local.lastRun = rec;
        const ok = !!rec.ok;
        P.alert = { text: ok ? "Автоматизация выполнена: " + (rec.name || id) : "Автоматизация завершилась с ошибкой: " + (rec.error || rec.name || id), kind: ok ? "ok" : "bad" };
        toast(P.alert.text, P.alert.kind);
        await reloadSections(["automations"]);
        return;
      }
      case "auto-run-close": {
        P.local.lastRun = null;
        renderNow();
        return;
      }
      case "auto-tr-add": {
        const formEl = document.querySelector("#view form[data-pf-form]");
        if (formEl) collectForm(formEl);
        if (!P.form) return;
        const n = toInt(fv("trCount"), 0);
        P.form.values["trCount"] = String(n + 1);
        P.form.values["tr." + n + ".type"] = "state";
        P.form.values["tr." + n + ".op"] = "eq";
        renderNow();
        return;
      }
      case "auto-tr-del": {
        const formEl = document.querySelector("#view form[data-pf-form]");
        if (formEl) collectForm(formEl);
        if (!P.form) return;
        removeBuilderRow("tr", "trCount", toInt(el.dataset.index, -1));
        renderNow();
        return;
      }
      case "auto-st-add": {
        const formEl = document.querySelector("#view form[data-pf-form]");
        if (formEl) collectForm(formEl);
        if (!P.form) return;
        const n = toInt(fv("stCount"), 0);
        P.form.values["stCount"] = String(n + 1);
        P.form.values["st." + n + ".type"] = "action";
        renderNow();
        return;
      }
      case "auto-st-del": {
        const formEl = document.querySelector("#view form[data-pf-form]");
        if (formEl) collectForm(formEl);
        if (!P.form) return;
        removeBuilderRow("st", "stCount", toInt(el.dataset.index, -1));
        renderNow();
        return;
      }

      /* ---- HTTP Engine ---- */

      case "http-new": {
        openForm("http-request", "http", {
          title: "HTTP-запрос",
          intro: "Разовый запрос через HTTP Engine или постановка в очередь (асинхронное задание) с повторами и авторизацией.",
          submitLabel: "Выполнить",
          values: httpFormDefault(),
        });
        return;
      }
      case "http-result-close": {
        P.local.httpResult = null;
        renderNow();
        return;
      }
      case "http-job-close": {
        P.local.httpJob = null;
        renderNow();
        return;
      }
      case "job-detail-close": {
        P.local.jobDetail = null;
        renderNow();
        return;
      }
      case "job-detail": {
        const id = el.dataset.id || "";
        P.local.jobDetail = await api("/api/platform/http/jobs/" + encodeURIComponent(id));
        renderNow();
        return;
      }
      case "job-check": {
        const id = el.dataset.id || "";
        const job = await api("/api/platform/http/jobs/" + encodeURIComponent(id));
        P.local.jobDetail = job;
        const ok = job.status !== "failed";
        P.alert = { text: "Задание " + id + ": " + (job.status || "—"), kind: ok ? "ok" : "bad" };
        toast(P.alert.text, P.alert.kind);
        await reloadSections(["http"]);
        return;
      }

      /* ---- Network ---- */

      case "net-routes": {
        netLocal().routes = await api("/api/platform/network/routes");
        renderNow();
        return;
      }
      case "net-neighbors": {
        netLocal().neighbors = await api("/api/platform/network/neighbors");
        renderNow();
        return;
      }
      case "net-dns": {
        netLocal().dns = await api("/api/platform/network/dns");
        renderNow();
        return;
      }
      case "net-close": {
        const key = el.dataset.key || "";
        if (P.local.net && key) delete P.local.net[key];
        renderNow();
        return;
      }
      case "net-ping-new": {
        openForm("net-ping", "network", {
          title: "Ping",
          intro: "Ping выполняется системной утилитой на хосте Router Matter.",
          submitLabel: "Проверить",
          values: { host: "", count: "4", timeoutSec: "5" },
        });
        return;
      }
      case "net-ping-close": {
        P.local.netPing = null;
        renderNow();
        return;
      }

      /* ---- Matter Controller ---- */

      case "ctrl-nodes": {
        P.local.ctrlNodes = await api("/api/platform/matter/controller/nodes");
        P.local.ctrlError = "";
        renderNow();
        return;
      }
      case "ctrl-discover-new": {
        openForm("ctrl-discover", "matter", {
          title: "Поиск узлов Matter (discover)",
          intro: "Поиск через контроллер sidecar (ServerNode.peers). BLE и Thread не поддерживаются.",
          submitLabel: "Искать",
          values: { timeoutMs: "", vendorId: "", productId: "", discriminator: "" },
        });
        return;
      }
      case "ctrl-commission-new": {
        openForm("ctrl-commission", "matter", {
          title: "Подключение узла (commission)",
          intro: "Узел должен быть найден (discover). Используйте pairing code или passcode.",
          submitLabel: "Подключить",
          values: { pairingCode: "", passcode: "", discriminator: "", vendorId: "", productId: "", timeoutMs: "" },
        });
        return;
      }
      case "ctrl-decommission-new": {
        openForm("ctrl-decommission", "matter", {
          title: "Отключение узла (decommission)",
          intro: "Удаляет узел из контроллера sidecar. force — удалить локально, даже если remote decommission не удался.",
          submitLabel: "Отключить",
          values: { id: "", timeoutMs: "", force: false },
        });
        return;
      }
      case "ctrl-result-close": {
        P.local.ctrlResult = null;
        renderNow();
        return;
      }

      /* ---- Diagnostics ---- */

      case "diag-selftest": {
        let r;
        try { r = await api("/api/platform/diagnostics/selftest"); }
        catch (e) {
          if (e.status === 500 && e.data && Array.isArray(e.data.checks)) r = e.data;
          else throw e;
        }
        P.local.selfTest = r;
        const ok = !!r.ok;
        P.alert = { text: ok ? "Самопроверка пройдена" : "Самопроверка нашла ошибки", kind: ok ? "ok" : "bad" };
        toast(P.alert.text, P.alert.kind);
        await reloadSections(["diagnostics"]);
        return;
      }
      case "diag-selftest-close": {
        P.local.selfTest = null;
        renderNow();
        return;
      }
      case "diag-report": {
        const r = await downloadFrom("/api/platform/diagnostics/report", "router-matter-diagnostics.json");
        toast("Отчёт скачан: " + r.name, "ok");
        return;
      }

      /* ---- Backups ---- */

      case "backup-create": {
        const data = await api("/api/platform/backups", { method: "POST", body: {} });
        P.alert = { text: "Бэкап создан: " + ((data.backup && data.backup.name) || ""), kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["backups", "overview"]);
        return;
      }
      case "backup-import": {
        const file = P.local.backupFile;
        if (!file || !file.file) {
          P.alert = { text: "Выберите файл архива (.tar.gz) для импорта", kind: "bad" };
          renderNow();
          return;
        }
        if (file.size > 16 * 1024 * 1024) throw new Error("Архив больше 16 MiB");
        let path = "/api/platform/backups/import";
        const name = trim(P.draft.backupName);
        if (name) path += "?name=" + encodeURIComponent(name);
        const res = await rawFetch(path, { method: "POST", body: file.file, headers: { "Content-Type": "application/gzip" } });
        const text = await res.text();
        let data = {};
        if (text) { try { data = JSON.parse(text); } catch (e) { data = {}; } }
        P.local.backupFile = null;
        P.draft.backupName = "";
        P.alert = { text: "Архив импортирован: " + ((data.backup && data.backup.name) || name || ""), kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["backups", "overview"]);
        return;
      }
      case "backup-download": {
        const name = el.dataset.name || "";
        const r = await downloadFrom("/api/platform/backups/" + encodeURIComponent(name) + "/download", name);
        toast("Скачивание: " + r.name, "ok");
        return;
      }
      case "backup-settings": {
        const auto = !!dv("backupAuto", false);
        const intervalHours = intInRange(dv("backupInterval", ""), "Интервал, часов", 1, 720);
        const keep = intInRange(dv("backupKeep", ""), "Хранить последних", 1, 100);
        const data = await api("/api/platform/backups/settings", { method: "PUT", body: { auto, intervalHours, keep } });
        const s = data.settings || {};
        P.draft.backupAuto = !!s.auto;
        P.draft.backupInterval = String(s.intervalHours || 24);
        P.draft.backupKeep = String(s.keep || 10);
        P.alert = { text: "Расписание бэкапов сохранено", kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["backups", "overview"]);
        return;
      }
      case "backup-restore": {
        const name = el.dataset.name || "";
        if (!window.confirm("Восстановить из " + name + "? Будут заменены config, platform, история, состояние автоматизаций и Matter storage (если они есть в архиве). Текущие файлы будут сохранены как *.pre-restore-* и .pre-restore-*.")) return;
        const data = await api("/api/platform/backups/" + encodeURIComponent(name) + "/restore", { method: "POST", body: {} });
        P.local.backupResult = data.result || null;
        P.alert = { text: "Восстановлено из " + name, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["backups", "overview"]);
        return;
      }
      case "backup-del": {
        const name = el.dataset.name || "";
        if (!window.confirm("Удалить бэкап " + name + "?")) return;
        await api("/api/platform/backups/" + encodeURIComponent(name), { method: "DELETE" });
        P.alert = { text: "Бэкап удалён: " + name, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["backups", "overview"]);
        return;
      }
      case "backup-result-close": {
        P.local.backupResult = null;
        renderNow();
        return;
      }

      /* ---- Plugins ---- */

      case "plugin-new": {
        openForm("plugin-new", "plugins", {
          title: "Новый плагин",
          intro: "Плагин — внешний процесс: получает JSON-payload в stdin и может печатать JSON в stdout.",
          submitLabel: "Создать",
          values: { id: "", name: "", description: "", command: "", env: "", timeoutMs: "", workDir: "", enabled: true },
        });
        return;
      }
      case "plugin-edit": {
        const id = el.dataset.id || "";
        const list = (P.data.plugins && P.data.plugins.plugins) || [];
        let p = null;
        for (let i = 0; i < list.length; i++) {
          if (list[i] && list[i].plugin && list[i].plugin.id === id) { p = list[i].plugin; break; }
        }
        if (!p) throw new Error("Плагин не найден: " + id);
        const cmd = Array.isArray(p.command) ? (p.command.length === 1 ? p.command[0] : JSON.stringify(p.command)) : String(p.command || "");
        const envText = p.env && typeof p.env === "object"
          ? Object.keys(p.env).map(k => k + "=" + p.env[k]).join("\n")
          : "";
        openForm("plugin-edit", "plugins", {
          id,
          title: "Плагин: " + (p.name || id),
          intro: "Команда: строка (через shell) или JSON-массив строк (exec). env — KEY=VALUE построчно; пустое поле очищает env.",
          submitLabel: "Сохранить",
          values: {
            id: p.id || id,
            name: p.name || "",
            description: p.description || "",
            command: cmd,
            env: envText,
            timeoutMs: p.timeoutMs ? String(p.timeoutMs) : "",
            workDir: p.workDir || "",
            enabled: p.enabled !== false,
          },
        });
        return;
      }
      case "plugin-del": {
        const id = el.dataset.id || "";
        if (!window.confirm("Удалить плагин " + id + "?")) return;
        await api("/api/platform/plugins/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Плагин удалён: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["plugins", "overview"]);
        return;
      }
      case "plugin-invoke": {
        const id = el.dataset.id || "";
        const list = (P.data.plugins && P.data.plugins.plugins) || [];
        let p = null;
        for (let i = 0; i < list.length; i++) {
          if (list[i] && list[i].plugin && list[i].plugin.id === id) { p = list[i].plugin; break; }
        }
        if (!p) throw new Error("Плагин не найден: " + id);
        openForm("plugin-invoke", "plugins", {
          id,
          title: "Вызов плагина: " + (p.name || id),
          intro: "Payload передаётся в stdin как JSON; stdout плагина разбирается как JSON (если это JSON).",
          submitLabel: "Выполнить",
          values: { payload: "{}", timeoutMs: "" },
        });
        return;
      }
      case "plugin-invoke-close": {
        P.local.invokeResult = null;
        renderNow();
        return;
      }
      case "plugin-detail": {
        const id = el.dataset.id || "";
        P.ui.pluginDetail = await api("/api/platform/plugins/" + encodeURIComponent(id));
        renderNow();
        return;
      }
      case "plugin-detail-close": {
        P.ui.pluginDetail = null;
        renderNow();
        return;
      }
      case "plugin-history": {
        try {
          const data = await api("/api/platform/plugins/history?limit=50");
          P.ui.pluginHistory = data.history || [];
          P.ui.pluginHistoryError = "";
          renderNow();
        } catch (e) {
          P.ui.pluginHistoryError = errText(e);
          renderNow();
          throw e;
        }
        return;
      }

      /* ---- Security / API keys ---- */

      case "apikey-new": {
        openForm("apikey-new", "security", {
          title: "Новый API-ключ",
          intro: "Ключ показывается один раз после создания и хранится в platform.json только как SHA-256.",
          submitLabel: "Создать",
          values: { name: "", role: "viewer", expiresDays: "" },
        });
        return;
      }
      case "key-copy": {
        if (!P.ui.revealKey) return;
        const ok = await copyText(P.ui.revealKey);
        toast(ok ? "Ключ скопирован" : "Не удалось скопировать — выделите ключ вручную", ok ? "ok" : "bad");
        return;
      }
      case "key-reveal-close": {
        P.ui.revealKey = "";
        renderNow();
        return;
      }
      case "key-revoke": {
        const id = el.dataset.id || "";
        if (!window.confirm("Отозвать API-ключ " + id + "? Он перестанет работать.")) return;
        await api("/api/platform/api-keys/" + encodeURIComponent(id), { method: "DELETE" });
        P.alert = { text: "Ключ отозван: " + id, kind: "ok" };
        toast(P.alert.text, "ok");
        await reloadSections(["security", "overview"]);
        return;
      }

      /* ---- WebSocket events ---- */

      case "ws-connect": wsConnect(); return;
      case "ws-disconnect": wsDisconnect(); return;
      case "ws-clear": P.ui.ws.log = []; refreshEventsDom(); return;
      case "ws-send": wsSend(); return;

      default:
        throw new Error("Неизвестное действие: " + (act || ""));
    }
  }

  window.RMPlatform = {
    render: render,
    activate: activate,
    tick: tick,
    renderEmbedded: renderEmbedded,
    activateEmbedded: activateEmbedded,
    deactivate: deactivate,
  };
})();
