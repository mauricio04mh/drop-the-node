// drop-the-node panel (native). Shows and controls; the audio plays in the dtn process.
"use strict";

const $ = (sel) => document.querySelector(sel);
const STORE_COLORS = ["var(--s1)", "var(--s2)", "var(--s3)", "var(--s4)", "var(--s5)"];

const state = {
  view: "listen",
  opId: null,          // session whose events we hold
  events: [],
  next: 0,
  session: null,
  stores: [],
  lastSystem: null,
};

// --- API --------------------------------------------------------------------

class ApiError extends Error {
  constructor(doc, status) {
    super(doc.message || `HTTP ${status}`);
    this.doc = doc;
  }
}

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (method !== "GET") opts.headers["X-DTN-Panel"] = "1";  // orders need it (see internal/panel)
  if (body !== undefined) {
    opts.body = JSON.stringify(body);
    opts.headers["Content-Type"] = "application/json";
  }
  const resp = await fetch(path, opts);
  const doc = await resp.json();
  if (!resp.ok) throw new ApiError(doc, resp.status);
  return doc;
}

function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") node.className = v;
    else if (k === "style") node.style.cssText = v;
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v);
  }
  for (const c of children) if (c !== null && c !== undefined) node.append(c);
  return node;
}

function toast(text, kind = "", detail = "") {
  const t = el("div", { class: `toast ${kind}` }, text, detail ? el("span", { class: "mono" }, detail) : null);
  $("#toasts").append(t);
  setTimeout(() => t.remove(), kind === "bad" ? 9000 : 5000);
}

function showError(err, what) {
  if (err instanceof ApiError) {
    const d = err.doc;
    toast(`${what}: ${d.error}. ${d.message}.`, "bad", d.op_id ? `op ${d.op_id}` : "");
  } else {
    toast(`${what}: ${err.message}`, "bad");
  }
}

const fmtTime = (s) => {
  if (s === null || s === undefined || isNaN(s)) return "–:––";
  const t = Math.max(0, Math.floor(s));
  return `${Math.floor(t / 60)}:${String(t % 60).padStart(2, "0")}`;
};

function storeColor(name) {
  const i = state.stores.indexOf(name);
  return STORE_COLORS[(i >= 0 ? i : 0) % STORE_COLORS.length];
}

// --- views ------------------------------------------------------------------

document.querySelectorAll("nav button").forEach((b) =>
  b.addEventListener("click", () => {
    state.view = b.dataset.view;
    document.querySelectorAll("nav button").forEach((x) => x.setAttribute("aria-selected", x === b));
    $("#view-listen").classList.toggle("hidden", state.view !== "listen");
    $("#view-system").classList.toggle("hidden", state.view !== "system");
    if (state.view === "system") refreshSystem();
  }));

// --- Escuchar ---------------------------------------------------------------

async function refreshTracks() {
  try {
    const doc = await api("GET", `/api/tracks?q=${encodeURIComponent($("#q").value)}`);
    renderTracks(doc);
  } catch (err) { showError(err, "Buscar"); }
}

function renderTracks(doc) {
  const body = $("#tracks");
  body.replaceChildren();
  for (const t of doc.tracks) {
    const row = el("tr", {},
      el("td", {}, t.title), el("td", {}, t.artist), el("td", {}, fmtTime(t.duration)),
      el("td", { class: "muted" }, t.license),
      el("td", { class: "actions" },
        el("button", { class: "btn", onclick: () => play(t) }, "▶ Reproducir")));
    body.append(row);
  }
  $("#empty").classList.toggle("hidden", doc.tracks.length > 0);
  const inc = $("#incomplete");
  inc.classList.toggle("hidden", doc.complete);
  if (!doc.complete) {
    inc.textContent = `Resultado incompleto: no respondieron ${doc.unreachable.join(", ")}. ` +
      "Puede haber pistas que no aparecen.";
  }
}

$("#search").addEventListener("submit", (e) => { e.preventDefault(); refreshTracks(); });

async function play(t) {
  try {
    await api("POST", "/api/play", { track_id: t.track_id });
    pollPlayback();
  } catch (err) { showError(err, `Reproducir «${t.title}»`); }
}

$("#pause").addEventListener("click", async () => {
  const paused = state.session && state.session.status.state === "paused";
  try { await api("POST", paused ? "/api/resume" : "/api/pause"); pollPlayback(); }
  catch (err) { showError(err, paused ? "Continuar" : "Pausa"); }
});

$("#stop").addEventListener("click", async () => {
  try { await api("POST", "/api/stop"); pollPlayback(); } catch (err) { showError(err, "Detener"); }
});

// --- playback (both views) --------------------------------------------------

let polling = false;

async function pollPlayback() {
  // One poll at a time: two in flight with the same cursor would add events twice.
  if (polling) return;
  polling = true;
  try { await pollOnce(); } finally { polling = false; }
}

async function pollOnce() {
  let doc;
  try {
    doc = await api("GET", `/api/playback?since=${state.next}`);
  } catch (err) { return; }
  const s = doc.session;
  if (!s) { state.session = null; render(); return; }
  if (s.op_id !== state.opId) {  // a new session: start its event list over
    state.opId = s.op_id;
    state.events = [];
    state.next = 0;
    if (doc.next !== doc.events.length) return pollOnce();  // we asked from another session's cursor
  }
  for (const e of doc.events) {
    state.events.push(e);
    notify(e);
  }
  state.next = doc.next;
  state.session = s;
  render();
}

function notify(e) {
  if (e.event === "paused" || e.event === "resumed") return;
  if (e.event === "stall_start") toast(`Corte: la reproducción espera datos (segmento ${e.segment}).`, "warn");
  else if (e.event === "stall_end") toast(`Se reanuda tras ${e.duration.toFixed(2)} s de corte.`);
  else if (e.event === "failed") toast(`La reproducción terminó con ${e.error}: ${e.message}`, "bad", `op ${e.op_id}`);
  else if (e.event === "started" && e.withdrawal_checked === false) {
    toast("No se pudo comprobar que la pista no esté retirada: respondieron menos almacenes de los necesarios.", "warn");
  }
}

function render() {
  const s = state.session;
  $("#player").classList.toggle("hidden", !s);
  $("#live").classList.toggle("hidden", !s);
  $("#live-empty").classList.toggle("hidden", !!s);
  if (!s) return;
  const st = s.status;
  const dur = s.track.duration;
  $("#np-title").textContent = s.track.title;
  $("#np-artist").textContent = s.track.artist;
  const stateNames = { buffering: "cargando", playing: "sonando", stalled: "corte", paused: "en pausa",
                       finished: "terminada", failed: "fallida", stopped: "detenida" };
  $("#np-state").textContent = stateNames[st.state] || st.state;
  $("#np-state").className = `state ${st.state}`;
  $("#np-time").textContent = `${fmtTime(st.position_seconds)} / ${fmtTime(dur)}`;
  $("#np-pos").style.width = `${Math.min(100, 100 * st.position_seconds / dur)}%`;
  $("#np-buf").style.left = `${Math.min(100, 100 * st.position_seconds / dur)}%`;
  $("#np-buf").style.width = `${Math.min(100, 100 * st.buffered_seconds / dur)}%`;
  const ended = ["finished", "failed", "stopped"].includes(st.state);
  $("#stop").disabled = ended;
  $("#pause").disabled = ended;
  $("#pause").textContent = st.state === "paused" ? "▶ Continuar" : "❚❚ Pausa";
  if (state.view === "system") renderLive(s);
}

function renderLive(s) {
  const st = s.status;
  const received = new Map();   // segment -> store
  const switched = new Set();
  let switches = 0, stalls = 0, started = null;
  for (const e of state.events) {
    if (e.event === "segment_received") received.set(e.segment, e.store);
    else if (e.event === "source_switch") { switched.add(e.segment); switches++; }
    else if (e.event === "stall_start") stalls++;
    else if (e.event === "started") started = e.time_to_start;
  }
  $("#st-state").textContent = $("#np-state").textContent;
  $("#st-buffer").textContent = `${st.buffered_seconds.toFixed(1)} s`;
  $("#st-switches").textContent = switches;
  $("#st-stalls").textContent = stalls;
  $("#st-start").textContent = started === null ? "—" : `${started.toFixed(2)} s`;

  const strip = $("#strip");
  strip.replaceChildren();
  for (const seg of s.segments) {
    const store = received.get(seg.index);
    const now = st.position_seconds >= seg.start && st.position_seconds < seg.start + seg.duration;
    const cls = ["seg", store ? "got" : "", switched.has(seg.index) ? "switch" : "", now ? "now" : ""].join(" ");
    const title = store ? `segmento ${seg.index}: lo entregó ${store} (preferido ${seg.preferred})`
                        : `segmento ${seg.index}: pendiente (preferido ${seg.preferred})`;
    strip.append(el("div", { class: cls, title, style: store ? `--c:${storeColor(store)}` : "" }, String(seg.index)));
  }
  const sum = $("#summary");
  sum.classList.toggle("hidden", !s.summary);
  if (s.summary) {
    const m = s.summary;
    sum.className = `banner ${m.outcome === "failed" ? "bad" : "ok"}`;
    const by = Object.entries(m.segments_by_store).map(([k, v]) => `${k} ${v}`).join(", ");
    sum.textContent = `Resumen: ${m.outcome}. ${m.segments_delivered}/${m.segments_total} segmentos, ` +
      `${m.stalls} cortes (${m.stall_seconds.toFixed(2)} s), ${m.source_switches} cambios de fuente. ` +
      `Por almacén: ${by}. op ${m.op_id}`;
  }
  renderEvents();
  if (state.lastSystem) renderStores(state.lastSystem);
}

function renderEvents() {
  const body = $("#events");
  if (body.childElementCount === state.events.length && body.dataset.op === state.opId) return;
  body.dataset.op = state.opId;
  body.replaceChildren();
  for (const e of state.events.slice(-400).reverse()) {
    const { event, t, segment, op_id, ...rest } = e;
    const detail = Object.entries(rest).map(([k, v]) => `${k}=${typeof v === "object" ? JSON.stringify(v) : v}`).join("  ");
    body.append(el("tr", { class: `ev-${event}` }, el("td", { class: "mono" }, t.toFixed(3)),
      el("td", {}, event), el("td", {}, segment === null ? "" : String(segment)), el("td", { class: "mono" }, detail)));
  }
}

// --- Sistema ----------------------------------------------------------------

async function refreshSystem() {
  try {
    const doc = await api("GET", "/api/system");
    state.stores = doc.order;
    state.lastSystem = doc;
    renderStores(doc);
    renderLegend();
  } catch (err) { showError(err, "Estado del sistema"); }
}

function renderLegend() {
  const legend = $("#legend");
  if (legend.childElementCount === state.stores.length) return;
  legend.replaceChildren(...state.stores.map((s) => el("span", { style: `--c:${storeColor(s)}` }, el("i"), s)));
}

function servingNow() {
  // The store that delivered the last segment received: the one serving now.
  for (let i = state.events.length - 1; i >= 0; i--) {
    if (state.events[i].event === "segment_received") return state.events[i].store;
  }
  return null;
}

function renderStores(doc) {
  const playing = state.session && !state.session.summary;
  const serving = playing ? servingNow() : null;
  const box = $("#stores");
  box.replaceChildren();
  for (const name of doc.order) {
    const info = doc.stores[name];
    const card = el("div", { class: `store ${info.ok ? "" : "down"} ${name === serving ? "serving" : ""}`,
                             style: `--c:${storeColor(name)}` },
      el("h3", {}, name, el("span", { class: info.ok ? "muted" : "" }, info.ok ? "en marcha" : "no responde")),
      el("div", { class: "muted mono", style: "font-size:12px" }, info.address),
      info.ok
        ? el("div", { class: "muted", style: "font-size:13px" },
            `${info.reply.objects} objetos · encarnación ${info.reply.incarnation} · ${info.ms.toFixed(1)} ms`)
        : el("div", { class: "mono", style: "font-size:12px;color:var(--bad)", title: info.error }, downReason(info.error)),
      name === serving ? el("div", { style: "font-size:13px;margin-top:4px" }, "sirvió el último segmento") : null);
    box.append(card);
  }
}

function downReason(error) {
  if (/deadline|DeadlineExceeded/i.test(error)) return "no respondió a tiempo";
  if (/refused|connection|unavailable/i.test(error)) return "no se puede conectar";
  return error.split("\n")[0].slice(0, 100);
}

// --- loops ------------------------------------------------------------------

refreshTracks();
refreshSystem();
setInterval(pollPlayback, 250);
setInterval(() => { if (state.view === "system") refreshSystem(); }, 2000);
