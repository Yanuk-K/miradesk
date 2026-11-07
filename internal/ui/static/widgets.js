// The widget catalog (widgets.json) and renderers for its types: table,
// chart (Plotly), markdown, metric, newsfeed, html, plus agent-generated
// widgets (inline data).

import { subscribe } from "./stream.js";
import { getJSON, getJSONMeta, esc } from "./api.js";
import { marked } from "./vendor/marked-18.0.14.esm.js";
import DOMPurify from "./vendor/purify-3.4.16.es.mjs";

marked.setOptions({ gfm: true, breaks: false });

export const sources = {
  mmr: { key: "mmr", name: "Miramarket", base: "", defs: null },
};

export async function loadCatalog(key) {
  const src = sources[key];
  if (src.defs) return src.defs;
  const raw = await getJSON(`${src.base}/widgets.json`);
  src.defs = {};
  for (const [id, def] of Object.entries(raw || {})) src.defs[id] = { ...def, id, source: key };
  return src.defs;
}

export function getDef(src, id) {
  return sources[src]?.defs?.[id] || null;
}

export function md(text) {
  return DOMPurify.sanitize(marked.parse(String(text ?? "")), { ADD_ATTR: ["target"] });
}

// ---------- parameters ----------

// Resolves date modifiers like "$currentDate-1y" / "$currentDate+7d".
function resolveValue(v) {
  if (typeof v !== "string" || !v.startsWith("$currentDate")) return v;
  const m = v.match(/^\$currentDate(?:([+-])(\d+)([dwMmy]))?$/);
  const d = new Date();
  if (m && m[1]) {
    const n = Number(m[2]) * (m[1] === "-" ? -1 : 1);
    ({ d: () => d.setDate(d.getDate() + n), w: () => d.setDate(d.getDate() + 7 * n), M: () => d.setMonth(d.getMonth() + n),
      m: () => d.setMonth(d.getMonth() + n), y: () => d.setFullYear(d.getFullYear() + n) })[m[3]]();
  }
  return d.toISOString().slice(0, 10);
}

export function defaultParams(def) {
  const out = {};
  for (const p of def?.params || []) {
    if (p.value !== undefined && p.value !== null) out[p.paramName] = resolveValue(p.value);
  }
  return out;
}

export function visibleParams(def) {
  return (def?.params || []).filter(p => p.show !== false && p.type !== "form" && p.type !== "tabs");
}

function query(def, params, theme) {
  const q = new URLSearchParams();
  const all = { ...defaultParams(def), ...params };
  for (const [k, v] of Object.entries(all)) {
    if (v === "" || v === null || v === undefined) continue;
    q.set(k, Array.isArray(v) ? v.join(",") : String(v));
  }
  if (def.type === "chart" || def.type?.startsWith("chart")) q.set("theme", theme || "dark");
  return q.toString();
}

function pick(obj, path) {
  if (!path) return obj;
  return path.split(".").reduce((o, k) => (o == null ? o : o[k]), obj);
}

export async function fetchData(def, params, signal) {
  return (await fetchDataMeta(def, params, signal)).data;
}

// fetchDataMeta returns {data, asOf, source} (see getJSONMeta).
export async function fetchDataMeta(def, params, signal) {
  const src = sources[def.source] || sources.mmr;
  const ep = String(def.endpoint || "").replace(/^\//, "");
  const url = `${src.base}/${ep}?${query(def, params)}`;
  const { body, asOf, source } = await getJSONMeta(url, { signal });
  return { data: pick(body, def.data?.dataKey), asOf, source };
}

const optionsCache = new Map();
export async function paramOptions(def, p, params) {
  if (Array.isArray(p.options) && p.options.length) return p.options;
  if (!p.optionsEndpoint) return null;
  const src = sources[def.source] || sources.mmr;
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(p.optionsParams || {})) {
    const val = typeof v === "string" && v.startsWith("$") ? params[v.slice(1)] : v;
    if (val !== undefined && val !== null && val !== "") q.set(k, val);
  }
  const url = `${src.base}/${String(p.optionsEndpoint).replace(/^\//, "")}${q.toString() ? "?" + q : ""}`;
  if (!optionsCache.has(url)) optionsCache.set(url, getJSON(url).catch(() => []));
  const opts = await optionsCache.get(url);
  return Array.isArray(opts) ? opts.map(o => (typeof o === "object" ? o : { label: String(o), value: o })) : [];
}

// ---------- rendering ----------

export function render(body, def, data, ctx = {}) {
  body.className = "w-body";
  body.innerHTML = "";
  const type = def.type || "table";
  // {rows, _live, _footer}: rows plus stream topics and an optional table note.
  let live = null, footer = null;
  if (data && typeof data === "object" && !Array.isArray(data) && (data._live || Array.isArray(data.rows))) {
    live = data._live || null;
    footer = data._footer || null;
    data = data.rows;
  }
  if (data == null || (Array.isArray(data) && !data.length)) {
    body.innerHTML = `<div class="msg">No data for these parameters.</div>`;
    if (footer) {
      const f = document.createElement("div");
      f.className = "dt-foot";
      f.textContent = footer;
      body.append(f);
    }
    return;
  }
  switch (type) {
    case "table": case "table_ssrm":
      renderTable(body, toRows(data), def.data?.table?.columnsDefs, ctx, { footer });
      if (live) attachLive(body, def, live, toRows(data), ctx);
      break;
    case "lwc": renderLWC(body, data, ctx); break;
    case "chart":
      if (Array.isArray(data)) { renderTable(body, data, null, ctx); break; } // rows rather than a figure
      body.classList.add("chart"); renderPlotly(body, data, ctx); break;
    case "markdown": case "note": {
      const div = document.createElement("div");
      div.className = "md";
      div.innerHTML = md(typeof data === "string" ? data : "```json\n" + JSON.stringify(data, null, 2) + "\n```");
      body.append(div); break;
    }
    case "metric": renderMetrics(body, Array.isArray(data) ? data : [data]); break;
    case "newsfeed": renderNews(body, Array.isArray(data) ? data : [data]); break;
    case "html": renderHTML(body, typeof data === "string" ? data : String(data)); break;
    default:
      if (Array.isArray(data)) renderTable(body, toRows(data), null, ctx);
      else body.innerHTML = `<div class="msg">Widget type “${esc(type)}” isn't supported in MiraDesk yet.</div>`;
  }
}

function toRows(data) {
  if (Array.isArray(data)) return data.map(r => (r && typeof r === "object" ? r : { value: r }));
  if (data && typeof data === "object") return [data];
  return [{ value: data }];
}

export function renderHTML(body, html) {
  const f = document.createElement("iframe");
  f.className = "html";
  f.setAttribute("sandbox", "allow-scripts allow-popups");
  f.srcdoc = html;
  body.append(f);
}

const numFmt = new Intl.NumberFormat("en-US", { maximumFractionDigits: 4 });
const intFmt = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });

function fmt(v, col) {
  if (v === null || v === undefined || v === "") return "";
  const f = col?.formatterFn;
  if (typeof v === "number") {
    if (f === "int") return intFmt.format(v);
    if (f === "percent") return numFmt.format(v) + "%";
    if (f === "normalizedPercent") return numFmt.format(v * 100) + "%";
    if (f === "normalized") return numFmt.format(v * 100);
    if (Math.abs(v) >= 1e4) return intFmt.format(v);
    return numFmt.format(v);
  }
  if (typeof v === "boolean") return v ? "✓" : "–";
  if (typeof v === "object") return JSON.stringify(v);
  if (f === "dateToYear") return String(v).slice(0, 4);
  return String(v);
}

function inferCols(rows) {
  const keys = [];
  for (const r of rows.slice(0, 25)) for (const k of Object.keys(r)) if (!keys.includes(k)) keys.push(k);
  return keys.map(k => ({ field: k, headerName: k.replace(/_/g, " "), cellDataType: typeof rows.find(r => r[k] != null)?.[k] === "number" ? "number" : "text" }));
}

export function renderTable(body, rows, columnsDefs, ctx = {}, opts = {}) {
  const cols = (columnsDefs && columnsDefs.length ? columnsDefs : inferCols(rows)).filter(c => !c.hide);
  const max = opts.maxRows ?? 600;
  let sortKey = null, dir = 1;
  const table = document.createElement("table");
  table.className = "dt";
  const draw = () => {
    let data = rows;
    if (sortKey) {
      data = [...rows].sort((a, b) => {
        const x = a[sortKey], y = b[sortKey];
        if (typeof x === "number" && typeof y === "number") return (x - y) * dir;
        return String(x ?? "").localeCompare(String(y ?? "")) * dir;
      });
    }
    const head = cols.map(c => {
      const num = c.cellDataType === "number";
      return `<th data-k="${esc(c.field)}" class="${num ? "num " : ""}${c.pinned === "left" ? "pin " : ""}${sortKey === c.field ? "sorted" : ""}">${esc(c.headerName || c.field)}${sortKey === c.field ? (dir > 0 ? " ↑" : " ↓") : ""}</th>`;
    }).join("");
    const bodyRows = data.slice(0, max).map((r, i) => `<tr data-i="${rows.indexOf(r)}">` + cols.map(c => {
      const v = r[c.field];
      const cls = [];
      if (c.cellDataType === "number" || typeof v === "number") cls.push("num");
      if (c.pinned === "left") cls.push("pin");
      if (c.renderFn === "greenRed" && typeof v === "number") cls.push(v > 0 ? "up" : v < 0 ? "down" : "");
      if ((c.width || 0) >= 300) cls.push("wrap");
      let inner = esc(fmt(v, c));
      if (c.renderFn === "cellOnClick" && v !== "" && v != null) inner = `<span class="click" data-f="${esc(c.field)}">${inner}</span>`;
      else if (typeof v === "string" && /^https?:\/\//.test(v)) inner = `<a href="${esc(v)}" target="_blank" rel="noopener noreferrer">link ↗</a>`;
      return `<td data-k="${esc(c.field)}" class="${cls.join(" ")}" title="${esc(typeof v === "string" && v.length > 40 ? v : "")}">${inner}</td>`;
    }).join("") + "</tr>").join("");
    table.innerHTML = `<thead><tr>${head}</tr></thead><tbody>${bodyRows}</tbody>`;
  };
  table.addEventListener("click", e => {
    const th = e.target.closest("th");
    if (th) {
      const k = th.dataset.k;
      if (sortKey === k) dir = -dir; else { sortKey = k; dir = 1; }
      draw();
      return;
    }
    const cell = e.target.closest(".click");
    if (cell) {
      const row = rows[Number(cell.closest("tr").dataset.i)];
      const col = cols.find(c => c.field === cell.dataset.f);
      const p = col?.renderFnParams || {};
      if (p.actionType === "groupBy" && p.groupBy && ctx.onGroupBy) {
        ctx.onGroupBy(p.groupBy.paramName, row[p.groupBy.valueField || col.field]);
      } else if (p.actionType === "sendToAgent" && p.sendToAgent && ctx.onSendToAgent) {
        ctx.onSendToAgent(String(p.sendToAgent.markdown || "").replace(/\{(\w+)\}/g, (_, k) => row[k] ?? ""));
      }
    }
  });
  draw();
  body.append(table);
  if (rows.length > max) {
    const more = document.createElement("div");
    more.className = "dt-more";
    more.textContent = `showing ${max} of ${rows.length} rows`;
    body.append(more);
  }
  if (opts.footer) {
    const foot = document.createElement("div");
    foot.className = "dt-foot";
    foot.textContent = opts.footer;
    body.append(foot);
  }
}

function renderMetrics(body, items) {
  const wrap = document.createElement("div");
  wrap.className = "metrics";
  wrap.innerHTML = items.map(m => {
    const d = Number(String(m.delta ?? "").replace(/[^0-9.+-]/g, ""));
    const cls = isNaN(d) ? "" : d > 0 ? "up" : d < 0 ? "down" : "";
    return `<div class="metric"><div class="lbl">${esc(m.label)}</div><div class="val">${esc(m.value)}</div>${m.delta != null && m.delta !== "" ? `<div class="dlt ${cls}" style="color:var(--${cls || "text-dim"})">${d > 0 ? "▲" : d < 0 ? "▼" : ""} ${esc(m.delta)}</div>` : ""}</div>`;
  }).join("");
  body.append(wrap);
}

function renderNews(body, items) {
  const ul = document.createElement("ul");
  ul.className = "news";
  ul.innerHTML = items.map((n, i) => `<li><h4 data-i="${i}">${esc(n.title || "(untitled)")}</h4>
    <div class="meta">${esc(String(n.date || "").replace("T", " ").slice(0, 16))}${n.author ? " · " + esc(n.author) : ""}</div>
    ${n.excerpt ? `<div class="ex">${esc(n.excerpt)}</div>` : ""}<div class="body" hidden></div></li>`).join("");
  ul.addEventListener("click", e => {
    const h = e.target.closest("h4");
    if (!h) return;
    const li = h.parentElement, b = li.querySelector(".body");
    if (b.hidden) { b.innerHTML = md(items[Number(h.dataset.i)].body || ""); b.querySelectorAll("a").forEach(a => { a.target = "_blank"; a.rel = "noopener noreferrer"; }); }
    b.hidden = !b.hidden;
  });
  body.append(ul);
}

// ---------- Plotly ----------

const css = name => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

function themeLayout(layout = {}) {
  const fg = css("--text-dim"), grid = "rgba(120,150,190,0.08)";
  const axis = a => ({ ...(a || {}), gridcolor: grid, zerolinecolor: grid, linecolor: grid, color: fg, tickfont: { family: "Martian Mono, monospace", size: 9.5, color: fg } });
  const out = {
    ...layout,
    paper_bgcolor: "rgba(0,0,0,0)", plot_bgcolor: "rgba(0,0,0,0)",
    font: { ...(layout.font || {}), family: "Instrument Sans, sans-serif", color: fg, size: 11 },
    margin: { l: 48, r: 14, t: layout.title ? 30 : 10, b: 30, ...(layout.margin || {}) },
    legend: { orientation: "h", y: 1.1, x: 0, font: { size: 10, color: fg }, bgcolor: "rgba(0,0,0,0)", ...(layout.legend || {}) },
    hoverlabel: { bgcolor: "#141b25", bordercolor: "#2a3647", font: { family: "Martian Mono, monospace", size: 10.5, color: "#d9e1ec" } },
    autosize: true,
  };
  delete out.width; delete out.height; delete out.template;
  for (const k of Object.keys(out)) if (/^[xy]axis\d*$/.test(k)) out[k] = axis(out[k]);
  if (!out.xaxis) out.xaxis = axis({});
  if (!out.yaxis) out.yaxis = axis({});
  if (out.title && typeof out.title === "object") out.title = { ...out.title, font: { family: "Bricolage Grotesque, sans-serif", size: 13, color: css("--text") } };
  return out;
}

export function renderPlotly(el, fig, ctx = {}) {
  if (!window.Plotly) { el.innerHTML = `<div class="msg">Charts are still loading…</div>`; return; }
  const plot = document.createElement("div");
  plot.style.cssText = "width:100%;height:100%";
  el.append(plot);
  window.Plotly.react(plot, fig.data || [], themeLayout(fig.layout), { responsive: true, displaylogo: false, displayModeBar: "hover", modeBarButtonsToRemove: ctx.select ? ["lasso2d"] : ["lasso2d", "select2d"] });
  // Tiles that carry a value (customdata) set a linked parameter on click.
  const param = fig.layout?.meta?.clickParam;
  if (param && ctx.onGroupBy) {
    plot.on("plotly_click", ev => { const v = ev?.points?.[0]?.customdata; if (v !== undefined && v !== null && v !== "") ctx.onGroupBy(param, v); });
    // Clicking a market tile links it; only category tiles zoom.
    plot.on("plotly_treemapclick", ev => (ev?.points?.[0]?.customdata ? false : undefined));
  }
  ctx.onPlot?.(plot);
  const ro = new ResizeObserver(() => { if (plot.isConnected) window.Plotly.Plots.resize(plot); else ro.disconnect(); });
  ro.observe(el);
}

const palette = ["#ffb547", "#6cb6ff", "#3ddc97", "#ff5d6c", "#c792ea", "#7fdbca"];

export function chartFromRows(rows, p) {
  const type = p.chartType || "line";
  if (type === "pie" || type === "donut") {
    return { data: [{ type: "pie", hole: type === "donut" ? 0.55 : 0, labels: rows.map(r => r[p.calloutLabelKey]), values: rows.map(r => r[p.angleKey]),
      marker: { colors: palette }, textfont: { color: "#07090d" } }], layout: { showlegend: true } };
  }
  const x = rows.map(r => r[p.xKey]);
  return {
    data: (p.yKey || []).map((k, i) => ({
      type: type === "bar" ? "bar" : "scatter",
      mode: type === "scatter" ? "markers" : "lines",
      name: k, x, y: rows.map(r => r[k]),
      line: { color: palette[i % palette.length], width: 1.6 },
      marker: { color: palette[i % palette.length], size: 5 },
    })),
    layout: { showlegend: (p.yKey || []).length > 1, hovermode: "x unified" },
  };
}

// ---------- live tables (books, tapes) ----------

const hhmmss = ms => new Date(ms).toISOString().slice(11, 19);

// attachLive keeps a rendered table current from stream topics. mode "book"
// replaces the rows with each book; "tape" prepends fills.
function attachLive(body, def, live, rows, ctx) {
  if (!ctx.track) return;
  const cols = def.data?.table?.columnsDefs;
  let current = rows.slice();
  const redraw = fresh => {
    if (!body.isConnected) return;
    body.innerHTML = "";
    renderTable(body, current, cols, ctx);
    if (fresh) body.querySelectorAll("tbody tr").forEach((tr, i) => { if (i < fresh) tr.classList.add("fresh"); });
  };
  (live.topics || []).forEach((topic, i) => {
    ctx.track(subscribe(topic, d => {
      ctx.onTick?.();
      if (live.mode === "book") {
        const out = [];
        for (let k = 0; k < 15; k++) {
          const b = d.bids?.[k], a = d.asks?.[k], row = {};
          if (live.level) row.level = k + 1;
          if (b) { row.bid = b[0]; row.bid_size = Math.round(b[1] * 100) / 100; }
          if (a) { row.ask = a[0]; row.ask_size = Math.round(a[1] * 100) / 100; }
          out.push(row);
        }
        current = out;
        redraw(0);
      } else if (live.mode === "tape") {
        const label = live.labels?.[i];
        const add = (Array.isArray(d) ? d : [d]).slice().reverse().map(t => ({
          time: hhmmss(t.time), side: t.side, ...(label ? { outcome: label } : {}), price: t.price,
          size: Math.round(t.size * 100) / 100, usd: Math.round(t.price * t.size),
        }));
        current = [...add, ...current].slice(0, 120);
        redraw(add.length);
      }
    }));
  });
  ctx.onLive?.();
}

// ---------- lightweight-charts (live candles and lines) ----------

function rgba(hex, a) {
  const m = /^#?([0-9a-f]{6})$/i.exec(hex || "");
  if (!m) return hex;
  const n = parseInt(m[1], 16);
  return `rgba(${n >> 16},${(n >> 8) & 255},${n & 255},${a})`;
}

// renderLWC draws {title, series:[{type: candles|line|area|histogram, name,
// data, color, format, scale, markers, price_lines}], live:{topic, mode,
// series, volume, scale}} with TradingView Lightweight Charts.
export function renderLWC(el, spec, ctx = {}) {
  const LWC = window.LightweightCharts;
  if (!LWC) { el.innerHTML = `<div class="msg">Charts are still loading…</div>`; return; }
  if (!spec || !Array.isArray(spec.series)) { el.innerHTML = `<div class="msg">No chart data.</div>`; return; }
  el.classList.add("chart");
  const box = document.createElement("div");
  box.className = "lwc";
  box.style.cssText = "position:relative;width:100%;height:100%";
  el.append(box);
  const fg = css("--text-dim") || "#9aa4b2", grid = "rgba(120,150,190,0.08)";
  const up = "#3ddc97", down = "#ff5d6c";
  const chart = LWC.createChart(box, {
    autoSize: true,
    layout: { background: { type: "solid", color: "transparent" }, textColor: fg, fontFamily: "Martian Mono, monospace", fontSize: 10, panes: { separatorColor: grid } },
    grid: { vertLines: { color: grid }, horzLines: { color: grid } },
    rightPriceScale: { borderColor: grid },
    timeScale: { borderColor: grid, timeVisible: true, secondsVisible: false },
    crosshair: { mode: 0 },
  });
  const series = [];
  let lastTime = 0;
  for (const s of spec.series) {
    const color = s.color || palette[series.length % palette.length];
    let api;
    if (s.type === "candles") {
      api = chart.addSeries(LWC.CandlestickSeries, { upColor: up, downColor: down, borderVisible: false, wickUpColor: up, wickDownColor: down, ...(s.format ? { priceFormat: s.format } : {}) }, s.pane || 0);
    } else if (s.type === "histogram") {
      api = chart.addSeries(LWC.HistogramSeries, { color: rgba(color, 0.4), priceFormat: { type: "volume" }, priceScaleId: s.scale || "vol", lastValueVisible: false, priceLineVisible: false }, s.pane || 0);
      api.priceScale().applyOptions({ scaleMargins: { top: 0.8, bottom: 0 } });
    } else if (s.type === "area") {
      api = chart.addSeries(LWC.AreaSeries, { lineColor: color, topColor: rgba(color, 0.25), bottomColor: rgba(color, 0), lineWidth: 2, ...(s.format ? { priceFormat: s.format } : {}) }, s.pane || 0);
    } else {
      api = chart.addSeries(LWC.LineSeries, { color, lineWidth: s.width || 1.5, priceLineVisible: false, lastValueVisible: false, crosshairMarkerVisible: false, ...(s.format ? { priceFormat: s.format } : {}) }, s.pane || 0);
    }
    const data = s.data || [];
    api.setData(data);
    if (data.length) lastTime = Math.max(lastTime, Number(data[data.length - 1].time) || 0);
    if (s.markers?.length && LWC.createSeriesMarkers) LWC.createSeriesMarkers(api, s.markers);
    for (const pl of s.price_lines || []) api.createPriceLine({ price: pl.price, color: pl.color || fg, lineWidth: 1, lineStyle: 2, axisLabelVisible: true, title: pl.title || "" });
    series.push(api);
  }
  chart.timeScale().fitContent();
  if (spec.title) {
    const t = document.createElement("div");
    t.className = "lwc-title";
    t.textContent = spec.title;
    box.append(t);
  }
  const lv = spec.live;
  if (lv?.topic && ctx.track) {
    ctx.track(subscribe(lv.topic, d => {
      ctx.onTick?.();
      if (lv.mode === "candle") {
        const s = series[lv.series || 0];
        if (!s || d.time < lastTime) return;
        lastTime = d.time;
        s.update({ time: d.time, open: d.open, high: d.high, low: d.low, close: d.close });
        if (lv.volume !== undefined && series[lv.volume]) {
          series[lv.volume].update({ time: d.time, value: Math.round(d.volume * d.close), color: d.close >= d.open ? "rgba(61,220,151,0.35)" : "rgba(255,93,108,0.35)" });
        }
      } else if (lv.mode === "price") {
        const t = Array.isArray(d) ? d[d.length - 1] : d;
        if (!t || t.price === undefined) return;
        const time = Math.max(lastTime, Math.floor((t.time > 1e12 ? t.time / 1000 : t.time) || Date.now() / 1000));
        lastTime = time;
        series[lv.series || 0]?.update({ time, value: Math.round(t.price * (lv.scale || 1) * 10) / 10 });
      }
    }));
    ctx.onLive?.();
  }
  ctx.track?.(() => chart.remove());
}
