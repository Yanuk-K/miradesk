// Dashboards: tabs of widgets on a 40-column grid with drag/resize, linked
// parameter groups (apps.json "groups" + cellOnClick groupBy), per-widget
// refresh, and server-side persistence. Also the hooks the agent uses:
// dashboard context, widget data reads and pinned (generated) widgets.

import { getJSON, putJSON, uid, esc, toast } from "./api.js";
import { sources, loadCatalog, getDef, defaultParams, visibleParams, paramOptions, fetchData, render, renderTable, renderHTML, renderPlotly, chartFromRows, md } from "./widgets.js";

const COLS = 40;
const state = { dashboards: [], dashId: null, tabId: null, live: new Map(), saveTimer: null };
let hooks = { ask: () => {}, attach: () => {} };

export function setHooks(h) { hooks = { ...hooks, ...h }; }

const $ = id => document.getElementById(id);
const dash = () => state.dashboards.find(d => d.id === state.dashId) || state.dashboards[0];
const tab = () => { const d = dash(); return d?.tabs.find(t => t.id === state.tabId) || d?.tabs[0]; };

// ---------- loading & saving ----------

function fromApp(app) {
  const tabs = Object.values(app.tabs || {}).map(t => ({
    id: uid("t"), name: t.name || t.id,
    items: (t.layout || []).map(l => ({
      uid: uid("w"), src: l.src || "mmr", wid: l.i, x: l.x | 0, y: l.y | 0, w: l.w || 12, h: l.h || 10,
      params: { ...(l.state?.params || {}) }, groups: l.groups || [],
    })),
  }));
  return { id: uid("d"), name: app.name || "Dashboard", app: true, tabs: tabs.length ? tabs : [{ id: uid("t"), name: "Overview", items: [] }],
    groups: (app.groups || []).map(g => ({ ...g, value: g.defaultValue ?? "" })), prompts: app.prompts || [] };
}

async function defaultDashboards() {
  try {
    const apps = await getJSON("/apps.json");
    if (Array.isArray(apps) && apps.length) return apps.map(fromApp);
  } catch (e) { console.warn("apps.json", e); }
  return [{ id: uid("d"), name: "My dashboard", tabs: [{ id: uid("t"), name: "Overview", items: [] }], groups: [], prompts: [] }];
}

export async function init() {
  await loadCatalog("mmr");
  let saved = null;
  try { saved = (await getJSON("/ui/api/dashboards"))?.dashboards; } catch (e) { console.warn(e); }
  state.dashboards = Array.isArray(saved) && saved.length ? saved : await defaultDashboards();
  let last = {};
  try { last = JSON.parse(localStorage.getItem("mmr.view") || "{}"); } catch { /* storage unavailable */ }
  state.dashId = state.dashboards.some(d => d.id === last.dash) ? last.dash : state.dashboards[0].id;
  state.tabId = dash().tabs.some(t => t.id === last.tab) ? last.tab : dash().tabs[0]?.id;
  wireMenu();
  renderAll();
}

function save() {
  $("save-state").textContent = "saving…";
  clearTimeout(state.saveTimer);
  state.saveTimer = setTimeout(async () => {
    try { await putJSON("/ui/api/dashboards", state.dashboards); $("save-state").textContent = "saved"; }
    catch (e) { $("save-state").textContent = "not saved"; console.warn(e); }
  }, 700);
}

function remember() {
  try { localStorage.setItem("mmr.view", JSON.stringify({ dash: state.dashId, tab: state.tabId })); } catch { /* ignore */ }
}

// ---------- chrome: dashboard select, tabs, menu ----------

function renderAll() { renderDashSelect(); renderTabs(); renderBoard(); }

function renderDashSelect() {
  const sel = $("dash-select");
  sel.innerHTML = state.dashboards.map(d => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join("");
  sel.value = state.dashId;
  sel.onchange = () => { state.dashId = sel.value; state.tabId = dash().tabs[0]?.id; remember(); renderTabs(); renderBoard(); };
}

function renderTabs() {
  const nav = $("tabs");
  nav.innerHTML = dash().tabs.map(t => `<button class="tab" role="tab" data-id="${esc(t.id)}" aria-selected="${t.id === tab()?.id}">${esc(t.name)}</button>`).join("");
  nav.onclick = e => {
    const b = e.target.closest(".tab");
    if (!b) return;
    state.tabId = b.dataset.id; remember(); renderTabs(); renderBoard();
  };
}

function wireMenu() {
  const menu = $("dash-menu");
  $("dash-menu-btn").onclick = e => { e.stopPropagation(); menu.hidden = !menu.hidden; };
  document.addEventListener("click", () => { menu.hidden = true; });
  menu.onclick = async e => {
    const act = e.target.dataset.act;
    if (!act) return;
    menu.hidden = true;
    const d = dash();
    if (act === "new") {
      const name = prompt("Dashboard name", "New dashboard");
      if (!name) return;
      const nd = { id: uid("d"), name, tabs: [{ id: uid("t"), name: "Overview", items: [] }], groups: [], prompts: [] };
      state.dashboards.push(nd); state.dashId = nd.id; state.tabId = nd.tabs[0].id;
    } else if (act === "rename") {
      const name = prompt("Rename dashboard", d.name); if (name) d.name = name;
    } else if (act === "add-tab") {
      const name = prompt("Tab name", "New tab"); if (!name) return;
      const t = { id: uid("t"), name, items: [] }; d.tabs.push(t); state.tabId = t.id;
    } else if (act === "rename-tab") {
      const name = prompt("Rename tab", tab().name); if (name) tab().name = name;
    } else if (act === "delete-tab") {
      if (d.tabs.length < 2) return toast("A dashboard needs at least one tab");
      if (!confirm(`Delete tab “${tab().name}”?`)) return;
      d.tabs = d.tabs.filter(t => t.id !== tab().id); state.tabId = d.tabs[0].id;
    } else if (act === "reset") {
      if (!confirm("Replace your dashboards with the default Miramarket Research app? Your saved layouts will be lost.")) return;
      state.dashboards = await defaultDashboards(); state.dashId = state.dashboards[0].id; state.tabId = dash().tabs[0].id;
    } else if (act === "delete") {
      if (state.dashboards.length < 2) return toast("Keep at least one dashboard");
      if (!confirm(`Delete dashboard “${d.name}”?`)) return;
      state.dashboards = state.dashboards.filter(x => x.id !== d.id); state.dashId = state.dashboards[0].id; state.tabId = dash().tabs[0].id;
    }
    remember(); save(); renderAll();
  };
}

// ---------- board & widgets ----------

function stopLive() {
  for (const l of state.live.values()) { clearInterval(l.timer); l.abort?.abort(); }
  state.live.clear();
}

export function renderBoard() {
  stopLive();
  const board = $("board");
  board.innerHTML = "";
  const t = tab();
  if (!t || !t.items.length) {
    board.innerHTML = `<div class="empty"><div><h3>Empty tab</h3><p>Add widgets with <b>＋ Widget</b>, or ask the agent to “make me a dashboard for …”.</p></div></div>`;
    return;
  }
  t.items.forEach((item, i) => board.append(widgetEl(item, i)));
}

function place(el, item) {
  el.style.gridColumn = `${item.x + 1} / span ${Math.min(item.w, COLS - item.x)}`;
  el.style.gridRow = `${item.y + 1} / span ${item.h}`;
}

function genDef(item) {
  return { id: item.wid, name: item.gen?.name || "Pinned result", type: item.gen?.type || "table", source: "gen", params: [], description: item.gen?.description || "" };
}

function defFor(item) {
  if (item.src === "gen") return genDef(item);
  return getDef(item.src, item.wid);
}

function widgetEl(item, i) {
  const def = defFor(item);
  const el = document.createElement("div");
  el.className = "w";
  el.style.setProperty("--i", i);
  el.dataset.uid = item.uid;
  place(el, item);
  const srcTag = item.src === "gen" ? "pinned" : sources[item.src]?.name || item.src;
  el.innerHTML = `
    <div class="w-head">
      <span class="w-dot"></span>
      <div class="w-title"><b>${esc(def?.name || item.wid)}</b><small>${esc(srcTag)}</small></div>
      <div class="w-actions">
        ${def && visibleParams(def).length ? `<button class="icon-btn" data-a="params" title="Parameters">⚙</button>` : ""}
        <button class="icon-btn" data-a="refresh" title="Refresh">↻</button>
        <button class="icon-btn" data-a="ask" title="Ask the agent about this widget">✦</button>
        <button class="icon-btn" data-a="remove" title="Remove">✕</button>
      </div>
    </div>
    <div class="w-params" hidden></div>
    <div class="w-body"><div class="msg">Loading…</div></div>
    <div class="w-resize" title="Resize"></div>`;
  el.querySelector(".w-actions").onclick = e => {
    const a = e.target.closest("[data-a]")?.dataset.a;
    if (a === "params") { const p = el.querySelector(".w-params"); p.hidden = !p.hidden; if (!p.hidden) buildParams(el, item, def); }
    if (a === "refresh") loadWidget(el, item, true);
    if (a === "ask") hooks.attach(item, def);
    if (a === "remove") { tab().items = tab().items.filter(x => x.uid !== item.uid); save(); renderBoard(); }
  };
  enableDrag(el, item);
  if (!def) {
    showErr(el, `Unknown widget “${item.wid}”. Remove it with ✕.`);
    return el;
  }
  queueMicrotask(() => loadWidget(el, item));
  const every = Number(def.refetchInterval);
  if (every >= 15000) state.live.set(item.uid, { timer: setInterval(() => document.visibilityState === "visible" && loadWidget(el, item), every) });
  return el;
}

function showErr(el, msg) {
  el.querySelector(".w-dot").className = "w-dot err";
  el.querySelector(".w-body").innerHTML = `<div class="msg err">${esc(msg)}</div>`;
}

export function paramsOf(item, def) {
  return { ...defaultParams(def), ...(item.params || {}) };
}

async function loadWidget(el, item, flash = false) {
  const def = defFor(item);
  const body = el.querySelector(".w-body");
  const dot = el.querySelector(".w-dot");
  const ctx = { onGroupBy: (p, v) => setGroupParam(item, p, v), onSendToAgent: text => hooks.ask(text) };
  if (item.src === "gen") {
    renderGenerated(body, item, ctx);
    dot.className = "w-dot";
    return;
  }
  const live = state.live.get(item.uid) || {};
  live.abort?.abort();
  live.abort = new AbortController();
  state.live.set(item.uid, live);
  dot.className = "w-dot loading";
  try {
    const data = await fetchData(def, paramsOf(item, def), live.abort.signal);
    if (!el.isConnected) return;
    render(body, def, data, ctx);
    dot.className = "w-dot " + (Number(def.refetchInterval) >= 15000 ? "live" : "");
    if (flash) { el.classList.add("flash"); setTimeout(() => el.classList.remove("flash"), 600); }
  } catch (err) {
    if (err.name === "AbortError") return;
    showErr(el, err.message);
  }
}

function renderGenerated(body, item, ctx) {
  const g = item.gen || {};
  body.className = "w-body";
  body.innerHTML = "";
  if (g.type === "chart" && Array.isArray(g.data)) { body.classList.add("chart"); renderPlotly(body, chartFromRows(g.data, g.chart || {})); }
  else if (g.type === "html") renderHTML(body, String(g.data || ""));
  else if (g.type === "note") { const d = document.createElement("div"); d.className = "md"; d.innerHTML = md(g.data); body.append(d); }
  else renderTable(body, Array.isArray(g.data) ? g.data : [], null, ctx);
}

async function buildParams(el, item, def) {
  const box = el.querySelector(".w-params");
  const params = paramsOf(item, def);
  box.innerHTML = "";
  for (const p of visibleParams(def)) {
    const wrap = document.createElement("label");
    wrap.className = "prm";
    wrap.innerHTML = `<span>${esc(p.label || p.paramName)}</span>`;
    let input;
    const opts = await paramOptions(def, p, params).catch(() => null);
    if (opts && opts.length) {
      input = document.createElement("select");
      input.innerHTML = opts.map(o => `<option value="${esc(o.value)}">${esc(o.label ?? o.value)}</option>`).join("");
      if (params[p.paramName] !== undefined && !opts.some(o => String(o.value) === String(params[p.paramName]))) {
        input.insertAdjacentHTML("afterbegin", `<option value="${esc(params[p.paramName])}">${esc(params[p.paramName])}</option>`);
      }
    } else if (p.type === "boolean") {
      input = document.createElement("input"); input.type = "checkbox"; input.checked = params[p.paramName] === true || params[p.paramName] === "true";
    } else {
      input = document.createElement("input");
      input.type = p.type === "number" ? "number" : p.type === "date" ? "date" : "text";
      input.placeholder = p.description || "";
    }
    if (input.type !== "checkbox") input.value = params[p.paramName] ?? "";
    input.title = p.description || "";
    input.onchange = () => {
      const v = input.type === "checkbox" ? input.checked : input.type === "number" && input.value !== "" ? Number(input.value) : input.value;
      setParam(item, p.paramName, v);
    };
    wrap.append(input);
    box.append(wrap);
  }
}

function itemGroups(item, param) {
  return (dash().groups || []).filter(g => g.paramName === param && (item.groups || []).includes(g.name) && (g.widgetIds || []).includes(item.wid));
}

function setParam(item, param, value) {
  if (itemGroups(item, param).length) return setGroupParam(item, param, value);
  item.params = { ...(item.params || {}), [param]: value };
  save();
  const el = document.querySelector(`.w[data-uid="${item.uid}"]`);
  if (el) loadWidget(el, item, true);
}

// setGroupParam pushes a value to every widget linked through a group.
function setGroupParam(origin, param, value) {
  const d = dash();
  const groups = itemGroups(origin, param);
  if (!groups.length) { // not linked: apply to the origin widget only
    if (getDef(origin.src, origin.wid)?.params?.some(p => p.paramName === param)) setParam(origin, param, value);
    return;
  }
  const names = new Set(groups.map(g => g.name));
  groups.forEach(g => { g.value = value; });
  for (const t of d.tabs) {
    for (const it of t.items) {
      if (!(it.groups || []).some(n => names.has(n))) continue;
      const def = defFor(it);
      if (!def?.params?.some(p => p.paramName === param)) continue;
      it.params = { ...(it.params || {}), [param]: value };
      const el = document.querySelector(`.w[data-uid="${it.uid}"]`);
      if (el && it.uid !== origin.uid) loadWidget(el, it, true);
      if (el && it.uid === origin.uid && def.params.find(p => p.paramName === param)?.show !== false) loadWidget(el, it, true);
    }
  }
  toast(`${param} → ${String(value).slice(0, 60)}`);
  save();
}

// ---------- drag & resize ----------

function cellSize() {
  const b = $("board"), cs = getComputedStyle(b);
  const pad = parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight);
  const gap = parseFloat(cs.columnGap) || 6;
  const colW = (b.clientWidth - pad - gap * (COLS - 1)) / COLS;
  const rowH = parseFloat(cs.gridAutoRows) || 22;
  return { colW: colW + gap, rowH: rowH + (parseFloat(cs.rowGap) || 6) };
}

function enableDrag(el, item) {
  const start = (e, mode) => {
    if (e.button !== 0 || window.matchMedia("(max-width: 860px)").matches) return;
    if (mode === "move" && e.target.closest("button, input, select, a, .w-actions")) return;
    e.preventDefault();
    const { colW, rowH } = cellSize();
    const sx = e.clientX, sy = e.clientY, o = { x: item.x, y: item.y, w: item.w, h: item.h };
    const ghost = document.createElement("div");
    ghost.className = "w-ghost";
    place(ghost, item);
    $("board").append(ghost);
    el.classList.add("dragging");
    const next = { ...o };
    const move = ev => {
      const dx = Math.round((ev.clientX - sx) / colW), dy = Math.round((ev.clientY - sy) / rowH);
      if (mode === "move") { next.x = Math.max(0, Math.min(COLS - o.w, o.x + dx)); next.y = Math.max(0, o.y + dy); }
      else { next.w = Math.max(4, Math.min(COLS - o.x, o.w + dx)); next.h = Math.max(4, o.h + dy); }
      place(ghost, next);
      el.style.transform = mode === "move" ? `translate(${ev.clientX - sx}px, ${ev.clientY - sy}px)` : "";
    };
    const up = () => {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", up);
      ghost.remove();
      el.classList.remove("dragging");
      el.style.transform = "";
      Object.assign(item, next);
      place(el, item);
      if (next.w !== o.w || next.h !== o.h || next.x !== o.x || next.y !== o.y) save();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up);
  };
  el.querySelector(".w-head").addEventListener("pointerdown", e => start(e, "move"));
  el.querySelector(".w-resize").addEventListener("pointerdown", e => start(e, "resize"));
}

// ---------- adding widgets ----------

function freeSpot(w) {
  const items = tab().items;
  const bottom = items.reduce((m, it) => Math.max(m, it.y + it.h), 0);
  // try to fit on the last row first
  const lastRow = items.filter(it => it.y + it.h === bottom);
  const usedX = lastRow.reduce((m, it) => Math.max(m, it.x + it.w), 0);
  if (lastRow.length && usedX + w <= COLS) return { x: usedX, y: lastRow[0].y };
  return { x: 0, y: bottom };
}

export function addWidget(src, wid) {
  const def = getDef(src, wid);
  const w = Math.min(def?.gridData?.w || 16, COLS), h = def?.gridData?.h || 12;
  const item = { uid: uid("w"), src, wid, w, h, params: {}, groups: [], ...freeSpot(w) };
  tab().items.push(item);
  save();
  renderBoard();
  document.querySelector(`.w[data-uid="${item.uid}"]`)?.scrollIntoView({ behavior: "smooth", block: "nearest" });
  return item;
}

export function addGenerated({ widget_type, name, description, data, chart_params }) {
  const w = widget_type === "note" ? 16 : 20, h = widget_type === "table" ? 12 : 12;
  const item = { uid: uid("w"), src: "gen", wid: "generated", w, h, params: {}, groups: [], ...freeSpot(w),
    gen: { type: widget_type, name, description, data, chart: chart_params } };
  tab().items.push(item);
  save();
  renderBoard();
  return item;
}

export function openApp(app) {
  const d = fromApp(app);
  state.dashboards.push(d);
  state.dashId = d.id;
  state.tabId = d.tabs[0].id;
  remember(); save(); renderAll();
  toast(`Opened “${d.name}”`);
}

// ---------- agent context ----------

function widgetForAgent(item) {
  const def = defFor(item);
  const params = paramsOf(item, def || {});
  return {
    uuid: item.uid, origin: "Miramarket Research", widget_id: item.wid,
    name: def?.name || item.wid, description: def?.description || "",
    params: Object.entries(params).map(([k, v]) => ({ name: k, type: "string", description: k, current_value: v })),
  };
}

export function context() {
  const d = dash(), t = tab();
  return {
    secondary: (t?.items || []).filter(i => i.src !== "gen").map(widgetForAgent),
    dashboard: {
      id: d.id, name: d.name, current_tab_id: t?.id, current_tab_name: t?.name,
      tabs: d.tabs.map(x => ({ tab_id: x.id, tab_name: x.name, widgets: x.items.map(i => ({ widget_uuid: i.uid, name: defFor(i)?.name || i.wid })) })),
    },
    prompts: d.prompts || [],
  };
}

export function describe(item) { return widgetForAgent(item); }

// fulfil get_widget_data for the agent (data_sources from a function_call)
export async function widgetData(ds) {
  let item = null;
  for (const d of state.dashboards) for (const t of d.tabs) for (const i of t.items) if (i.uid === ds.widget_uuid) item = i;
  const src = item?.src || "mmr";
  if (item?.src === "gen") return item.gen?.data;
  const def = getDef(src, item?.wid || ds.id);
  if (!def) throw new Error(`widget ${ds.id} not found`);
  return fetchData(def, { ...(item ? paramsOf(item, def) : defaultParams(def)), ...(ds.input_args || {}) });
}
