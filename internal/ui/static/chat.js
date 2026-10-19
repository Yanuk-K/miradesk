// The agent dock: POST /v1/query and render the SSE events (chunk, status,
// artifact, citations, suggestions), fulfilling the agent's client-side
// function calls (dashboard widget reads, pinned widgets) along the way.

import { streamSSE, getJSON, esc, uid, toast, storage } from "./api.js";
import { md, renderTable, renderPlotly, renderHTML, chartFromRows } from "./widgets.js";
import * as board from "./board.js";

// traceId keys the server-side chat session (datasets the agent can chart),
// so it survives reloads along with the history.
const S = { history: storage.get("mmr.chat", []), busy: false, abort: null, attached: [], traceId: storage.get("mmr.trace", "") || uid("uuid") };
storage.set("mmr.trace", S.traceId);
const $ = id => document.getElementById(id);

export async function init() {
  board.setHooks({ ask: text => send(text), attach: item => attach(item) });
  try {
    const a = (await getJSON("/v1/agent")) || {};
    const sel = $("model-select");
    const models = a.models || [];
    sel.innerHTML = models.map(m => `<option value="${esc(m.id)}">${esc(m.name)}</option>`).join("");
    const saved = storage.get("mmr.model", null);
    if (saved && models.some(m => m.id === saved)) sel.value = saved;
    sel.hidden = !models.length;
    sel.onchange = () => storage.set("mmr.model", sel.value);
  } catch (e) { console.warn("/v1/agent", e); }
  $("composer").onsubmit = e => { e.preventDefault(); S.busy ? stop() : send($("prompt").value); };
  $("prompt").addEventListener("keydown", e => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); if (!S.busy) send($("prompt").value); }
  });
  $("prompt").addEventListener("input", autosize);
  $("new-chat").onclick = () => { if (S.busy) stop(); S.history = []; S.traceId = uid("uuid"); storage.set("mmr.trace", S.traceId); storage.set("mmr.chat", []); $("chips").innerHTML = ""; renderThread(); };
  $("deep-toggle").checked = storage.get("mmr.deep", false);
  $("deep-toggle").onchange = e => storage.set("mmr.deep", e.target.checked);
  // Live posting moves money, so it is never remembered: every load starts on drafts.
  const live = $("live-toggle"), prompt = $("prompt"), draftHint = prompt.placeholder;
  live.checked = false;
  live.onchange = () => {
    $("dock").classList.toggle("live-on", live.checked);
    prompt.placeholder = live.checked ? "LIVE posting is on: pushing a strategy starts a real-money run." : draftHint;
    toast(live.checked ? "Live posting on: pushes start real-money runs" : "Live posting off: pushes are drafts");
  };
  renderThread();
}

function autosize() {
  const t = $("prompt");
  t.style.height = "auto";
  t.style.height = Math.min(t.scrollHeight, 180) + "px";
}

function renderThread() {
  const th = $("thread");
  th.innerHTML = "";
  if (!S.history.length) {
    const prompts = board.context().prompts?.length ? board.context().prompts : [
      "Which Polymarket markets moved most today, and why?",
      "Where is Hyperliquid funding most extreme right now?",
      "How bullish is social media on ETH versus last week?",
      "Build and backtest a strategy for TSLAc with a stop-loss.",
    ];
    th.innerHTML = `<div class="hello"><h3>Ask the desk.</h3>
      <p>Research Polymarket, Hyperliquid perps and tokenized stocks — news, social sentiment, charts — then build, backtest and draft Miramarket strategies. The agent can read the widgets on this tab.</p>
      <ul>${prompts.map(p => `<li>${esc(p)}</li>`).join("")}</ul></div>`;
    th.querySelector("ul").onclick = e => { if (e.target.tagName === "LI") send(e.target.textContent); };
    return;
  }
  for (const m of S.history) {
    if (m.role === "human") th.append(userBubble(m.content));
    else { const v = aiView(); v.text = m.content; v.mdEl.innerHTML = md(m.content); v.mdEl.classList.remove("streaming"); v.tape.remove(); th.append(v.el); }
  }
  th.scrollTop = th.scrollHeight;
}

function userBubble(text) {
  const d = document.createElement("div");
  d.className = "m-user";
  d.textContent = text;
  return d;
}

function aiView() {
  const el = document.createElement("div");
  el.className = "m-ai";
  el.innerHTML = `<details class="tape" open><summary>working</summary><ol></ol></details><div class="md streaming"></div><div class="arts"></div>`;
  return { el, tape: el.querySelector(".tape"), steps: el.querySelector(".tape ol"), mdEl: el.querySelector(".md"), arts: el.querySelector(".arts"), text: "", nsteps: 0 };
}

function attach(item) {
  if (!S.attached.some(a => a.uid === item.uid)) S.attached.push(item);
  renderAttached();
  if (document.getElementById("workspace").classList.contains("dock-hidden")) $("chat-toggle").click();
  $("prompt").focus();
}

function renderAttached() {
  const box = $("attached");
  box.innerHTML = S.attached.map((it, i) => `<span class="att">📎 ${esc(board.describe(it).name)}<button data-i="${i}" title="Detach">✕</button></span>`).join("");
  box.onclick = e => { const b = e.target.closest("button"); if (b) { S.attached.splice(Number(b.dataset.i), 1); renderAttached(); } };
}

function stop() { S.abort?.abort(); }

function setBusy(on) {
  S.busy = on;
  $("agent-pulse").classList.toggle("busy", on);
  const btn = $("send");
  btn.classList.toggle("stop", on);
  btn.textContent = on ? "■" : "↵";
  btn.title = on ? "Stop" : "Send";
}

export async function send(text) {
  text = String(text || "").trim();
  if (!text || S.busy) return;
  $("prompt").value = ""; autosize();
  $("chips").innerHTML = "";
  if (!S.history.length) $("thread").innerHTML = "";
  S.history.push({ role: "human", content: text });
  const th = $("thread");
  th.append(userBubble(text));
  const view = aiView();
  th.append(view.el);
  th.scrollTop = th.scrollHeight;
  setBusy(true);
  S.abort = new AbortController();
  const base = S.history.map(m => ({ role: m.role, content: m.content }));
  const extra = [];
  let rafPending = false;
  const paint = () => {
    rafPending = false;
    view.mdEl.innerHTML = md(view.text);
    view.mdEl.querySelectorAll("a").forEach(a => { a.target = "_blank"; a.rel = "noopener noreferrer"; });
    const nearBottom = th.scrollHeight - th.scrollTop - th.clientHeight < 140;
    if (nearBottom) th.scrollTop = th.scrollHeight;
  };
  try {
    for (let round = 0; round < 10; round++) {
      let call = null;
      const ctx = board.context();
      const body = {
        messages: [...base, ...extra],
        widgets: { primary: S.attached.map(board.describe), secondary: ctx.secondary, extra: [] },
        dashboard: ctx.dashboard,
        deep: $("deep-toggle").checked,
        live: $("live-toggle").checked || undefined,
        model: $("model-select").value || undefined,
        timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
        focus: S.focus || undefined,
      };
      await streamSSE("/v1/query", body, (ev, data) => {
        switch (ev) {
          case "chunk":
            view.text += data.delta || "";
            if (!rafPending) { rafPending = true; requestAnimationFrame(paint); }
            break;
          case "status": step(view, data); break;
          case "artifact": artifact(view, data); break;
          case "citations": citations(view, data.citations || []); break;
          case "suggestions": chips(data.suggestions || []); break;
          case "function_call": call = data; break;
        }
      }, { signal: S.abort.signal, headers: { "X-Trace-Id": S.traceId } });
      if (!call) break;
      step(view, { eventType: "INFO", message: `Desk: ${call.function.replace(/_/g, " ")}` });
      const result = await fulfil(call);
      extra.push(
        { role: "ai", content: JSON.stringify({ function: call.function, input_arguments: call.input_arguments }) },
        { role: "tool", function: call.function, input_arguments: call.input_arguments, data: result, extra_state: call.extra_state || {} },
      );
    }
  } catch (err) {
    if (err.name === "AbortError") step(view, { eventType: "WARNING", message: "Stopped" });
    else { step(view, { eventType: "ERROR", message: err.message }); if (!view.text) view.text = `_The request failed: ${err.message}_`; }
  } finally {
    paint();
    view.mdEl.classList.remove("streaming");
    finishTape(view);
    if (view.text.trim()) S.history.push({ role: "ai", content: view.text });
    setFocus(null); // a focus applies to the message it was sent with
    storage.set("mmr.chat", S.history.slice(-40));
    setBusy(false);
  }
}

function step(view, d) {
  const li = document.createElement("li");
  li.className = (d.eventType || "INFO").toLowerCase();
  const t = new Date().toLocaleTimeString([], { hour12: false });
  const detail = d.details && d.details[0] && typeof d.details[0] === "object"
    ? " " + Object.entries(d.details[0]).map(([k, v]) => `${k}=${typeof v === "string" ? v : JSON.stringify(v)}`).join(" ").slice(0, 120)
    : "";
  li.innerHTML = `<span class="t">${t}</span><span>${esc(d.message)}<span style="opacity:.6">${esc(detail)}</span></span>`;
  view.steps.querySelectorAll(".now").forEach(n => n.classList.remove("now"));
  li.lastElementChild.classList.add("now");
  view.steps.append(li);
  view.nsteps++;
  view.tape.querySelector("summary").textContent = d.message;
  for (const a of d.artifacts || []) artifact(view, a);
}

function finishTape(view) {
  view.steps.querySelectorAll(".now").forEach(n => n.classList.remove("now"));
  if (!view.nsteps) { view.tape.remove(); return; }
  view.tape.open = false;
  view.tape.querySelector("summary").textContent = `${view.nsteps} step${view.nsteps > 1 ? "s" : ""}`;
}

function artifact(view, a) {
  const box = document.createElement("div");
  box.className = "art";
  const kind = a.type === "chart" ? `${(a.chart_params?.chartType || a.figure?.data?.[0]?.type || "").replace(/_/g, " ")} chart` : a.type;
  const rows = Array.isArray(a.content) && a.content.length ? a.content : null;
  box.innerHTML = `<div class="art-head"><b>${esc(a.name)}</b><span class="kind">${esc(kind)}</span>${rows ? `<button class="mini-btn" data-csv title="Download the data as CSV">CSV</button>` : ""}${a.type !== "app" ? `<button class="mini-btn" data-pin>Pin</button>` : ""}</div><div class="art-body"></div>`;
  const body = box.querySelector(".art-body");
  const ctx = { onSendToAgent: text => send(text) };
  if (a.type === "table" && Array.isArray(a.content)) renderTable(body, a.content, null, ctx, { maxRows: 200 });
  else if (a.type === "chart" && a.figure) { body.classList.add("chart"); renderPlotly(body, a.figure, { select: true, onPlot: plot => wireFocus(plot, a.name) }); }
  else if (a.type === "chart" && Array.isArray(a.content)) { body.classList.add("chart"); renderPlotly(body, chartFromRows(a.content, a.chart_params || {})); }
  else if (a.type === "html") { body.classList.add("html"); renderHTML(body, String(a.content || "")); }
  else if (a.type === "app" && a.app) {
    const tabs = Object.values(a.app.tabs || {});
    const n = tabs.reduce((s, t) => s + (t.layout || []).length, 0);
    body.innerHTML = `<div class="appcard"><b style="color:var(--text)">${esc(a.app.name)}</b> — ${tabs.length} tab${tabs.length > 1 ? "s" : ""}, ${n} widget${n !== 1 ? "s" : ""}${(a.app.groups || []).length ? `, linked: ${esc(a.app.groups.map(g => g.paramName).join(", "))}` : ""}.
      <div style="margin-top:8px"><button class="mini-btn" data-open>Open as dashboard</button></div></div>`;
    body.querySelector("[data-open]").onclick = () => board.openApp(a.app);
  } else { const d = document.createElement("div"); d.className = "md"; d.innerHTML = md(typeof a.content === "string" ? a.content : JSON.stringify(a.content)); body.append(d); }
  box.querySelector("[data-pin]")?.addEventListener("click", () => {
    board.addGenerated({ widget_type: a.type === "text" ? "note" : a.type, name: a.name, description: a.description, data: a.content, chart_params: a.chart_params, figure: a.figure });
    toast(`Pinned “${a.name}” to the dashboard`);
  });
  box.querySelector("[data-csv]")?.addEventListener("click", () => downloadCSV(a.name, rows));
  view.arts.append(box);
}

// ---------- chart focus: a zoomed range or a box selection rides along with
// the next message, so "why did it drop here?" has a "here".

function fmtX(v) { return typeof v === "string" ? v.replace("T", " ").slice(0, 16) : (typeof v === "number" ? +v.toPrecision(6) : v); }

function wireFocus(plot, chart) {
  plot.on("plotly_relayout", ev => {
    if (!ev) return;
    if (ev["xaxis.autorange"] || ev.autosize) { if (S.focus?.chart === chart && !S.focus.points) setFocus(null); return; }
    const x0 = ev["xaxis.range[0]"], x1 = ev["xaxis.range[1]"];
    const y0 = ev["yaxis.range[0]"], y1 = ev["yaxis.range[1]"];
    if (x0 === undefined && y0 === undefined) return;
    setFocus({ chart, x_range: x0 !== undefined ? [fmtX(x0), fmtX(x1)] : undefined, y_range: y0 !== undefined ? [fmtX(y0), fmtX(y1)] : undefined });
  });
  plot.on("plotly_selected", ev => {
    const pts = (ev?.points || []).slice(0, 60).map(p => ({ series: p.data?.name, x: fmtX(p.x), y: typeof p.y === "number" ? +p.y.toPrecision(6) : p.y, ...(p.text ? { label: p.text } : {}) }));
    if (!pts.length) return;
    const r = ev.range;
    setFocus({ chart, points: pts, x_range: r?.x ? r.x.map(fmtX) : undefined, y_range: r?.y ? r.y.map(fmtX) : undefined });
  });
}

function setFocus(f) {
  S.focus = f;
  const el = $("focus");
  if (!el) return;
  if (!f) { el.hidden = true; el.innerHTML = ""; return; }
  const parts = [];
  if (f.x_range) parts.push(`x ${f.x_range[0]} → ${f.x_range[1]}`);
  if (f.points) parts.push(`${f.points.length} point${f.points.length > 1 ? "s" : ""}`);
  el.innerHTML = `<span title="Sent with your next message">Focus: <b>${esc(f.chart)}</b> · ${esc(parts.join(" · "))}</span><button type="button" title="Clear">✕</button>`;
  el.hidden = false;
  el.querySelector("button").onclick = () => setFocus(null);
}

function downloadCSV(name, rows) {
  const cols = [...new Set(rows.flatMap(r => Object.keys(r)))];
  const cell = v => { const t = v == null ? "" : typeof v === "object" ? JSON.stringify(v) : String(v); return /[",\n]/.test(t) ? `"${t.replace(/"/g, '""')}"` : t; };
  const csv = [cols.join(","), ...rows.map(r => cols.map(c => cell(r[c])).join(","))].join("\n");
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([csv], { type: "text/csv" }));
  a.download = `${name.replace(/[^\w.-]+/g, "_").slice(0, 80) || "data"}.csv`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

function citations(view, cs) {
  const items = cs.map(c => ({ name: c.source_info?.name || c.source_info?.widget_id || "source", url: c.source_info?.metadata?.url || c.details?.[0]?.url }))
    .filter((c, i, arr) => arr.findIndex(x => x.name === c.name && x.url === c.url) === i);
  if (!items.length) return;
  const d = document.createElement("details");
  d.className = "sources";
  d.innerHTML = `<summary>${items.length} source${items.length > 1 ? "s" : ""}</summary><ol>${items.map(s => `<li>${s.url ? `<a href="${esc(s.url)}" target="_blank" rel="noopener noreferrer">${esc(s.name)}</a>` : esc(s.name)}</li>`).join("")}</ol>`;
  view.el.append(d);
}

function chips(list) {
  const box = $("chips");
  box.innerHTML = list.map((s, i) => `<button class="chip" style="animation-delay:${i * 60}ms">${esc(s)}</button>`).join("");
  box.onclick = e => { const b = e.target.closest(".chip"); if (b) send(b.textContent); };
}

// fulfil answers the agent's client-side function calls.
async function fulfil(call) {
  const args = call.input_arguments || {};
  try {
    switch (call.function) {
      case "get_widget_data":
      case "get_extra_widget_data": {
        const out = [];
        for (const ds of args.data_sources || []) {
          try {
            const data = await board.widgetData(ds);
            let content = typeof data === "string" ? data : JSON.stringify(data);
            if (content.length > 200000) content = content.slice(0, 200000);
            out.push({ items: [{ content, data_format: { data_type: "object", parse_as: "table" } }], extra_citations: [] });
          } catch (err) {
            out.push({ error_type: "widget_error", content: err.message });
          }
        }
        return out;
      }
      case "add_generative_widget": {
        const item = board.addGenerated(args);
        return [{ status: "success", message: `Widget '${args.name}' added to the dashboard`, widget_uuid: item.uid }];
      }
      case "add_widget_to_dashboard": {
        for (const ds of args.data_sources || []) {
          const item = board.addWidget("mmr", ds.id);
          if (item && ds.input_args) Object.assign(item.params, ds.input_args);
        }
        board.renderBoard();
        return [{ status: "success", message: "Widget(s) added" }];
      }
      default:
        return [{ status: "error", message: `${call.function} isn't available in MiraDesk` }];
    }
  } catch (err) {
    return [{ status: "error", message: err.message }];
  }
}
