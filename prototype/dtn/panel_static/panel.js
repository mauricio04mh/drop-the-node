// drop-the-node panel. Shows and controls; the audio plays in the engine (Python).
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

async function api(method, path, body, raw) {
  const opts = { method, headers: {} };
  if (method !== "GET") opts.headers["X-DTN-Panel"] = "1";  // orders need it (see dtn/panel.py)
  if (raw !== undefined) {
    opts.body = raw;
    opts.headers["Content-Type"] = "application/octet-stream";
  } else if (body !== undefined) {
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
    const uncertain = d.error === "Unavailable" && d.op_id && /upload|withdraw/.test(what)
      ? " Resultado incierto: repetir es seguro." : "";
    toast(`${what}: ${d.error}. ${d.message}.${uncertain}`, "bad", d.op_id ? `op ${d.op_id}` : "");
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
        el("button", { class: "btn", onclick: () => play(t) }, "▶ Reproducir"), " ",
        el("button", { class: "btn danger", onclick: () => askWithdraw(row, t) }, "Retirar")));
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

function askWithdraw(row, t) {
  // Two steps and a reason: withdrawing is for good, it must not happen by accident.
  if (row.nextSibling && row.nextSibling.classList && row.nextSibling.classList.contains("confirm")) return;
  const reason = el("input", { type: "text", placeholder: "Motivo (obligatorio, queda guardado)", maxlength: "200",
                               style: "flex:1" });
  const go = el("button", { class: "btn danger", disabled: "" }, "Retirar para siempre");
  const cancel = el("button", { class: "btn" }, "Cancelar");
  const confirmRow = el("tr", { class: "confirm" }, el("td", { colspan: "5" },
    el("div", { class: "row" }, el("span", {}, `¿Retirar «${t.title}»? No se puede deshacer.`), reason, go, cancel)));
  reason.addEventListener("input", () => { go.disabled = reason.value.trim() === ""; });
  cancel.addEventListener("click", () => confirmRow.remove());
  go.addEventListener("click", async () => {
    go.disabled = true;
    try {
      await api("POST", "/api/withdraw", { track_id: t.track_id, reason: reason.value.trim() });
      toast(`«${t.title}» retirada.`);
      refreshTracks();
    } catch (err) { showError(err, "Retirar"); go.disabled = false; }
  });
  row.after(confirmRow);
  reason.focus();
}

$("#search").addEventListener("submit", (e) => { e.preventDefault(); refreshTracks(); });

$("#upload").addEventListener("submit", async (e) => {
  e.preventDefault();
  const file = $("#file").files[0];
  if (!file) return;
  const out = $("#upload-result");
  const btn = e.submitter || $("#upload button");
  btn.disabled = true;
  out.className = "banner";
  out.textContent = `Subiendo y recodificando «${file.name}»…`;
  const q = new URLSearchParams({ title: $("#title").value, artist: $("#artist").value,
                                  license: $("#license").value, filename: file.name });
  try {
    const doc = await api("POST", `/api/upload?${q}`, undefined, file);
    out.className = "banner ok";
    const n = state.lastSystem ? state.lastSystem.replicas : "N";
    out.textContent = `Subida confirmada: guardada en al menos ${n} almacenes. Identificador ${doc.track_id}`;
    $("#upload").reset();
    refreshTracks();
  } catch (err) {
    out.className = "banner bad";
    if (err instanceof ApiError) {
      const d = err.doc;
      out.textContent = d.error === "Unavailable"
        ? `Resultado incierto (Unavailable): ${d.message}. La pista puede haber quedado guardada; repetir la subida es seguro. op ${d.op_id || "—"}`
        : `${d.error}: ${d.message}${d.op_id ? ` (op ${d.op_id})` : ""}`;
    } else {
      out.textContent = err.message;
    }
  } finally { btn.disabled = false; }
});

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
    state.stores = Object.keys(doc.stores);
    state.lastSystem = doc;
    renderStores(doc);
    renderLegend();
    if (doc.repair || doc.repair_error) renderRepair(doc.repair, doc.repair_error);
  } catch (err) { showError(err, "Estado del sistema"); }
}

function renderLegend() {
  const legend = $("#legend");
  if (legend.childElementCount === state.stores.length) return;
  legend.replaceChildren(...state.stores.map((s) => el("span", { style: `--c:${storeColor(s)}` }, el("i"), s)));
}

function pendingLoad(doc) {
  // For each segment not requested yet: its preferred store, and the store that
  // will actually serve it, the first one alive in its placement order. A
  // store that does not answer stays preferred (placement does not change) but serves nothing.
  const preferred = {}, serves = {};
  const s = state.session;
  if (!s || s.summary) return { preferred, serves };
  const alive = new Set(Object.entries(doc.stores).filter(([, i]) => i.ok).map(([n]) => n));
  for (const seg of s.segments.slice(s.status.requested_segments)) {
    preferred[seg.preferred] = (preferred[seg.preferred] || 0) + 1;
    const server = seg.order.find((n) => alive.has(n));
    if (server) serves[server] = (serves[server] || 0) + 1;
  }
  return { preferred, serves };
}

function renderStores(doc) {
  const { preferred, serves } = pendingLoad(doc);
  const max = Math.max(0, ...Object.values(serves));
  const playing = state.session && !state.session.summary;
  const frozen = new Set(doc.frozen || []);
  const box = $("#stores");
  box.replaceChildren();
  for (const [name, info] of Object.entries(doc.stores)) {
    const n = serves[name] || 0;
    const isFrozen = frozen.has(name);
    const label = isFrozen ? "congelado" : info.ok ? "en marcha" : "no responde";
    const card = el("div", { class: `store ${info.ok ? "" : "down"} ${isFrozen ? "frozen" : ""} ` +
                                     `${info.ok && n > 0 && n === max ? "busiest" : ""}`,
                             style: `--c:${storeColor(name)}` },
      el("h3", {}, name, el("span", { class: info.ok ? "muted" : "" }, label)),
      info.ok
        ? el("div", { class: "muted", style: "font-size:13px" },
            `${info.reply.objects} objetos · encarnación ${String(info.reply.incarnation ?? "—").slice(0, 8)}`)
        : el("div", { class: "mono", style: "font-size:12px;color:var(--bad)", title: info.error },
            isFrozen ? "vivo pero sin responder: los clientes lo descubren por sus plazos" : downReason(info.error)),
      !playing ? null
        : info.ok
          ? el("div", { style: "font-size:13px;margin-top:4px" }, `servirá ${n} de los segmentos pendientes`)
          : el("div", { style: "font-size:13px;margin-top:4px" },
              `era el preferido de ${preferred[name] || 0} pendientes; los servirá otra réplica`),
      el("div", { class: "btns" },
        el("button", { class: "btn danger", onclick: () => order("crash", name), ...(info.ok ? {} : { disabled: "" }),
                       title: "Caída del proceso (SIGKILL); Ray lo reinicia con sus datos" }, "kill -9"),
        isFrozen
          ? el("button", { class: "btn", onclick: () => order("resume", name),
                           title: "SIGCONT: vuelve a responder" }, "Reanudar")
          : el("button", { class: "btn danger", onclick: () => order("freeze", name), ...(info.ok ? {} : { disabled: "" }),
                           title: "SIGSTOP: vivo pero sin responder, como colgado o aislado por la red" }, "Congelar"),
        el("button", { class: "btn danger", onclick: () => order("corrupt", name),
                       ...(info.ok && playing && (preferred[name] || 0) > 0 ? {} : { disabled: "" }),
                       title: "Daña en disco su copia del próximo segmento que serviría" }, "Dañar copia")));
    box.append(card);
  }
}

function downReason(error) {
  // Ray's messages are long; say what they mean and keep the original in the tooltip.
  if (/Failed to look up actor|ActorDiedError|has been killed/i.test(error)) return "el actor no existe";
  if (/ActorUnavailableError|restart/i.test(error)) return "reiniciándose";
  if (/Timeout|GetTimeoutError/i.test(error)) return "no respondió a tiempo";
  return error.split("\n")[0].slice(0, 100);
}

const ORDER_NAMES = { crash: "kill -9", freeze: "Congelar", resume: "Reanudar", corrupt: "Dañar copia" };

async function order(what, store) {
  try {
    const doc = await api("POST", `/api/system/${what}`, { store });
    const done = {
      crash: () => `${store}: kill -9 al proceso ${doc.pid}; Ray lo reiniciará.`,
      freeze: () => `${store} congelado (proceso ${doc.pid}). Si pasa de 60 s, la reparación lo dará por perdido.`,
      resume: () => doc.pid ? `${store} reanudado.` : `${store} no estaba congelado.`,
      corrupt: () => `${store}: dañada su copia del segmento ${doc.segment}.`,
    }[what];
    toast(done());
  } catch (err) { showError(err, `${ORDER_NAMES[what]} ${store}`); }
  refreshSystem();
}

function renderRepair(report, error) {
  const box = $("#repair-report");
  box.classList.remove("hidden");
  if (error) { box.className = "banner bad"; box.textContent = `Reparación: ${error}`; return; }
  box.className = "banner";
  box.textContent = `Última ronda de reparación (${report.reason}, op ${report.op_id}): ${report.objects} objetos, ` +
    `${report.copies_made} copias hechas, ${report.copies_failed} fallidas, ${report.deleted} borrados` +
    (report.unreachable.length ? `; sin respuesta: ${report.unreachable.join(", ")}` : "") +
    (report.lost.length ? `; dados por perdidos: ${report.lost.join(", ")}` : "") + ` · ${report.seconds.toFixed(2)} s`;
}

$("#repair").addEventListener("click", async (e) => {
  e.target.disabled = true;
  try { const doc = await api("POST", "/api/system/repair"); renderRepair(doc.report); }
  catch (err) { showError(err, "Reparación"); }
  e.target.disabled = false;
  refreshSystem();
});

// --- loops ------------------------------------------------------------------

refreshTracks();
refreshSystem();
setInterval(pollPlayback, 250);
setInterval(() => { if (state.view === "system") refreshSystem(); }, 2000);
