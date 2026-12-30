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
  allowed: { upload: false, withdraw: false, faults: false },
  causing: new Set()   // stores with a fault on its way,
};

// --- API --------------------------------------------------------------------

class ApiError extends Error {
  constructor(doc, status) {
    super(doc.message || `HTTP ${status}`);
    this.doc = doc;
  }
}

async function api(method, path, body, file) {
  const opts = { method, headers: {} };
  if (method !== "GET") opts.headers["X-DTN-Panel"] = "1";  // orders need it (see internal/panel)
  if (body !== undefined) {
    opts.body = JSON.stringify(body);
    opts.headers["Content-Type"] = "application/json";
  }
  if (file !== undefined) opts.body = file;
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
        el("button", { class: "btn", onclick: (e) => play(t, e.currentTarget) }, "▶ Reproducir"), " ",
        state.allowed.withdraw
          ? el("button", { class: "btn danger", onclick: () => askWithdraw(row, t) }, "Retirar") : null));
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

async function play(t, button) {
  // Opening takes about 2 s when a store does not answer.
  button.disabled = true;
  button.textContent = "Abriendo…";
  try {
    await api("POST", "/api/play", { track_id: t.track_id });
    pollPlayback();
  } catch (err) { showError(err, `Reproducir «${t.title}»`); }
  button.disabled = false;
  button.textContent = "▶ Reproducir";
}

function askWithdraw(row, t) {
  // Two steps and a reason: withdrawing is for good, it must not happen by accident.
  if (row.nextSibling && row.nextSibling.classList.contains("confirm")) return;
  const reason = el("input", { type: "text", placeholder: "Motivo (obligatorio, queda guardado)", maxlength: "200",
                               style: "flex:1" });
  const only = el("input", { type: "checkbox" });
  const go = el("button", { class: "btn danger", disabled: "" }, "Retirar para siempre");
  const cancel = el("button", { class: "btn" }, "Cancelar");
  const confirmRow = el("tr", { class: "confirm" }, el("td", { colspan: "5" },
    el("div", { class: "row" }, el("span", {}, `¿Retirar «${t.title}»? No se puede deshacer.`), reason,
      el("label", {}, only, " Solo esta pista, para corregir sus datos"), go, cancel)));
  reason.addEventListener("input", () => { go.disabled = reason.value.trim() === ""; });
  cancel.addEventListener("click", () => confirmRow.remove());
  go.addEventListener("click", async () => {
    go.disabled = true;
    try {
      await api("POST", "/api/withdraw", { track_id: t.track_id, reason: reason.value, only_track: only.checked });
      toast(`«${t.title}» retirada.`);
      refreshTracks();
    } catch (err) { showError(err, "Retirar"); go.disabled = false; }
  });
  row.after(confirmRow);
  reason.focus();
}

$("#upload").addEventListener("submit", async (e) => {
  e.preventDefault();
  const file = $("#file").files[0];
  const out = $("#upload-result");
  const btn = $("#upload button");
  btn.disabled = true;
  out.className = "banner";
  out.textContent = `Subiendo y recodificando «${file.name}»…`;
  const q = new URLSearchParams({ title: $("#title").value, artist: $("#artist").value, license: $("#license").value });
  try {
    const doc = await api("POST", `/api/upload?${q}`, undefined, file);
    out.className = "banner ok";
    out.textContent = `Subida confirmada. Identificador ${doc.track_id}`;
    $("#upload").reset();
    refreshTracks();
  } catch (err) {
    out.className = "banner bad";
    const d = err instanceof ApiError ? err.doc : { error: "Error", message: err.message };
    out.textContent = `${d.error}: ${d.message}.` +
      (d.error === "Unavailable" && d.op_id ? " Resultado incierto: repetir la subida es seguro." : "") +
      (d.op_id ? ` (op ${d.op_id})` : "");
  }
  btn.disabled = false;
});

// What the certificates of this panel allow. The stores check it again.
async function loadAllowed() {
  try { state.allowed = await api("GET", "/api/allowed"); } catch (err) { return showError(err, "Permisos"); }
  $("#upload-card").classList.toggle("hidden", !state.allowed.upload);
  $("#network").classList.toggle("hidden", !state.allowed.faults);
  $("#no-faults").classList.toggle("hidden", state.allowed.faults);
  $("#license").replaceChildren(...state.allowed.licenses.map((l) => el("option", {}, l)));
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
      name === serving ? el("div", { style: "font-size:13px;margin-top:4px" }, "sirvió el último segmento") : null,
      state.allowed.faults ? faultButtons(name, info.ok, doc.faults[name] || []) : null);
    box.append(card);
  }
}

// The faults of the fault model, with the orders of cluster.sh.
const FAULTS = {
  kill: ["Apagar nodo", "Como si la máquina se quedara sin corriente", "apagado"],
  start: ["Encender nodo", "Arranca con el disco que tenía", "encendido"],
  crash: ["Matar proceso", "Muere solo el almacén; su supervisor lo relanza", "proceso muerto; su supervisor lo relanza"],
  freeze: ["Colgar", "El almacén sigue vivo pero no contesta", "colgado"],
  resume: ["Despertar", "El almacén vuelve a contestar", "despierto"],
  isolate: ["Aislar", "Partición: ni el cliente ni los demás almacenes llegan a él", "aislado de la red"],
  slow: ["Ralentizar", "Todo lo que envía tarda 300 ms más", "con 300 ms de retraso"],
  corrupt: ["Dañar copia", "Cambia un byte de su copia del próximo segmento que serviría", "copia dañada"],
  "lose-disk": ["Vaciar disco", "Se apaga y vuelve con el disco vacío", "de vuelta con el disco vacío"],
};
const MARKS = { off: "apagado", frozen: "colgado", isolated: "aislado", slow: "lento" };

function faultButtons(name, ok, marks) {
  const has = (m) => marks.includes(m);
  const playing = state.session && !state.session.summary;
  const button = (order, enabled) => el("button", { class: `btn ${["start", "resume"].includes(order) ? "" : "danger"}`,
    title: FAULTS[order][1], onclick: () => cause(order, name),
    ...(enabled && !state.causing.has(name) ? {} : { disabled: "" }) }, FAULTS[order][0]);
  // A fault from a terminal has no mark: with no answer and no mark, offer both ways back.
  const unknown = !ok && marks.length === 0;
  const off = has("off");
  return el("div", {},
    marks.length ? el("div", { class: "row", style: "gap:5px;margin-top:7px" },
      ...marks.map((m) => el("span", { class: "tag" }, MARKS[m]))) : null,
    el("div", { class: "btns" },
      off || unknown ? button("start", true) : null, off ? null : button("kill", true),
      has("frozen") || unknown ? button("resume", true) : null, has("frozen") ? null : button("freeze", ok),
      button("crash", ok || has("frozen")), button("isolate", !off && !has("isolated")),
      button("slow", !off && !has("slow")), button("corrupt", ok && playing), button("lose-disk", !off)));
}

async function cause(order, store) {
  if (order === "lose-disk" && !confirm(`¿Vaciar el disco de ${store}? Pierde todas sus copias; la reparación las repone.`)) return;
  const targets = store ? [store] : state.stores;
  targets.forEach((s) => state.causing.add(s));
  if (state.lastSystem) renderStores(state.lastSystem);
  try {
    const doc = await api("POST", "/api/fault", { order, store });
    toast(store ? `${store}: ${FAULTS[order][2]}${doc.segment === undefined ? "" : ` (segmento ${doc.segment})`}.` : "Red reparada.");
  } catch (err) { showError(err, store ? `${FAULTS[order][0]} ${store}` : "Reparar la red"); }
  targets.forEach((s) => state.causing.delete(s));
  refreshSystem();
}

$("#heal").addEventListener("click", () => cause("heal", ""));

function downReason(error) {
  if (/deadline|DeadlineExceeded/i.test(error)) return "no respondió a tiempo";
  if (/refused|connection|unavailable/i.test(error)) return "no se puede conectar";
  return error.split("\n")[0].slice(0, 100);
}

// --- loops ------------------------------------------------------------------

loadAllowed().then(refreshTracks);
refreshSystem();
setInterval(pollPlayback, 250);
setInterval(() => { if (state.view === "system") refreshSystem(); }, 2000);
