// ⌘K command palette: SYMBOL FUNCTION commands in the spirit of terminal
// mnemonics ("HL:BTC GP", "PM:fed cut BOOK", "TSLA FIN", "RUN aoc REPLAY"),
// plus jumping to tabs, adding widgets and asking the agent.

import { getJSON, esc, toast } from "./api.js";
import { getDef, sources } from "./widgets.js";
import * as board from "./board.js";

// Function mnemonics per kind of symbol: [app tab, what it shows].
const FUNCS = {
  coin: { GP: ["hyperliquid", "candles, SMA and funding"], BOOK: ["live", "live order book and tape"], TAPE: ["live", "live tape"], FUND: ["hyperliquid", "funding history"], MAP: ["maps", "perps market map"] },
  pm: { GP: ["polymarket", "probability chart"], BOOK: ["polymarket", "order book"], KAL: ["polymarket", "Kalshi comparison"], HOLD: ["flow", "top holders"], TAPE: ["flow", "fills tape"], FLOW: ["flow", "whale flow"], LIVE: ["live", "live chart, book and tape"] },
  stock: { GP: ["stocks", "token vs underlying chart"], FIN: ["stocks", "financials"], SEC: ["stocks", "SEC filings"] },
  strat: { DES: ["strategies", "flow, graph and backtests"], XRAY: ["strategies", "pre-flight X-ray"] },
  run: { RUN: ["runs", "run analysis"], REPLAY: ["runs", "replay vs live"], LEGS: ["runs", "leg excursions"] },
  thesis: { DES: ["theses", "thesis card"] },
};
const PARAM = { coin: "coin", pm: "market", stock: "symbol", strat: "strategy_id", run: "mm_strategy", thesis: "thesis_id" };
const DEFAULT_FN = { coin: "GP", pm: "GP", stock: "GP", strat: "DES", run: "RUN", thesis: "DES" };
const ALL_FNS = new Set(Object.values(FUNCS).flatMap(f => Object.keys(f)));

const cache = {};
async function cached(key, url, ttl = 300000) {
  const c = cache[key];
  if (c && Date.now() - c.at < ttl) return c.v;
  const v = await getJSON(url).catch(() => []);
  cache[key] = { v: Array.isArray(v) ? v : [], at: Date.now() };
  return cache[key].v;
}
const coins = () => cached("coins", "/widgets/hl/perps?sort=volume").then(r => r.map(x => x.coin));
const stocks = () => (getDef("mmr", "mm_stock_chart")?.params?.find(p => p.paramName === "symbol")?.options || []);
const options = kind => cached(kind, `/widgets/options/${kind}`, 60000);

let ask = () => {};
let dlg, input, list, items = [], sel = 0, seq = 0;

export function init({ onAsk }) {
  ask = onAsk;
  dlg = document.getElementById("palette");
  input = document.getElementById("palette-input");
  list = document.getElementById("palette-list");
  if (!dlg) return;
  document.addEventListener("keydown", e => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); open(); }
  });
  document.getElementById("palette-btn")?.addEventListener("click", open);
  input.addEventListener("input", () => update());
  input.addEventListener("keydown", e => {
    if (e.key === "ArrowDown") { e.preventDefault(); move(1); }
    else if (e.key === "ArrowUp") { e.preventDefault(); move(-1); }
    else if (e.key === "Enter") { e.preventDefault(); run(items[sel]); }
    else if (e.key === "Tab" && items[sel]?.complete) { e.preventDefault(); input.value = items[sel].complete; update(); }
  });
  list.addEventListener("click", e => {
    const b = e.target.closest("[data-i]");
    if (b) run(items[Number(b.dataset.i)]);
  });
  coins(); // warm the symbol list
}

function open() {
  if (!dlg || dlg.open) return;
  input.value = "";
  dlg.showModal();
  input.focus();
  update();
}

function move(d) {
  if (!items.length) return;
  sel = (sel + d + items.length) % items.length;
  draw();
}

function run(it) {
  if (!it) return;
  dlg.close();
  it.run();
}

function draw() {
  list.innerHTML = items.map((it, i) => `<button type="button" class="pal-item" data-i="${i}" aria-selected="${i === sel}">
    <span class="pal-kind">${esc(it.kind)}</span><b>${esc(it.label)}</b>${it.hint ? `<small>${esc(it.hint)}</small>` : ""}</button>`).join("")
    || `<div class="pal-empty">Type a symbol and a function, a tab, a widget, or ? and a question.</div>`;
  list.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
}

// go points every linked widget at the symbol and opens the function's tab.
function go(kind, value, fn, label) {
  const [tabId, what] = FUNCS[kind][fn] || FUNCS[kind][DEFAULT_FN[kind]];
  board.applyParam(PARAM[kind], value);
  if (!board.gotoTab(tabId)) board.renderBoard();
  toast(`${label}: ${what}`);
}

function symbolItems(kind, value, label, fn) {
  const fns = FUNCS[kind];
  const order = fn ? [fn] : Object.keys(fns);
  return order.filter(f => fns[f]).map(f => ({
    kind: kind === "pm" ? "PM" : kind === "coin" ? "HL" : kind.toUpperCase(),
    label: `${label} ${f}`, hint: fns[f][1],
    run: () => go(kind, value, f, label),
  }));
}

async function update() {
  const my = ++seq;
  const raw = input.value.trim();
  const out = [];
  const low = raw.toLowerCase();
  // ? question / ask question
  if (raw.startsWith("?") || low.startsWith("ask ")) {
    const q = raw.replace(/^\?\s*|^ask\s+/i, "");
    if (q) out.push({ kind: "AI", label: `Ask the agent: ${q}`, run: () => ask(q) });
    return finish(my, out);
  }
  let toks = raw.split(/\s+/).filter(Boolean);
  let fn = "";
  if (toks.length > 1 && ALL_FNS.has(toks[toks.length - 1].toUpperCase())) fn = toks.pop().toUpperCase();
  const subject = toks.join(" ");
  const m = subject.match(/^(hl|pm|strat|s|run|r|th|thesis)\s*:\s*(.*)$/i) || subject.match(/^(strat|run|th|thesis)\s+(.*)$/i);
  const prefix = m ? m[1].toLowerCase() : "";
  const rest = m ? m[2].trim() : subject;

  if (raw) {
    // Hyperliquid coins
    if (!prefix || prefix === "hl") {
      const cs = await coins();
      // HIP-3 coins carry their dex (xyz:NVDA); "HL:NVDA" finds them by ticker.
      const r = rest.toLowerCase(), tick = c => c.toLowerCase().split(":").pop();
      const exact = c => c.toLowerCase() === r || tick(c) === r;
      const hits = cs.filter(c => r && (c.toLowerCase().startsWith(r) || tick(c).startsWith(r)))
        .sort((a, b) => exact(b) - exact(a)).slice(0, prefix ? 6 : 2);
      for (const c of hits) out.push(...(hits.length === 1 || exact(c) ? symbolItems("coin", c, `HL:${c}`, fn) : symbolItems("coin", c, `HL:${c}`, fn || "GP")));
    }
    // Tokenized stocks
    if (!prefix) {
      for (const o of stocks()) {
        const sym = String(o.value), tok = String(o.label).split(" ")[0];
        if (rest && (sym.toLowerCase() === rest.toLowerCase() || tok.toLowerCase() === rest.toLowerCase())) out.push(...symbolItems("stock", sym, tok, fn));
      }
    }
    // Strategies (local drafts), Miramarket runs, theses
    const named = async (kind, endpoint, want) => {
      if (!want) return;
      const os = await options(endpoint);
      const q = rest.toLowerCase();
      for (const o of os.filter(o => !q || String(o.label).toLowerCase().includes(q) || String(o.value).toLowerCase() === q).slice(0, 4)) {
        out.push(...symbolItems(kind, o.value, String(o.label).slice(0, 70), fn || DEFAULT_FN[kind]));
      }
    };
    await named("strat", "strategies", prefix === "strat" || prefix === "s" || (!prefix && rest.startsWith("stg_")));
    await named("run", "runs", prefix === "run" || prefix === "r");
    await named("thesis", "theses", prefix === "th" || prefix === "thesis" || (!prefix && rest.startsWith("th_")));
    // Tabs and widgets by name
    if (!prefix && !fn) {
      for (const t of board.tabList().filter(t => t.name.toLowerCase().includes(low)).slice(0, 4)) {
        out.push({ kind: "TAB", label: `Go to ${t.name}`, run: () => board.gotoTab(t.id) });
      }
      const defs = Object.values(sources.mmr.defs || {});
      for (const d of defs.filter(d => low.length > 2 && `${d.name} ${d.description}`.toLowerCase().includes(low)).slice(0, 4)) {
        out.push({ kind: "ADD", label: `Add widget: ${d.name}`, hint: d.subCategory || "", run: () => board.addWidget("mmr", d.id) });
      }
    }
  } else {
    for (const ex of ["HL:BTC GP", "HL:ETH BOOK", "PM:fed decision GP", "TSLA FIN", "RUN aoc REPLAY", "STRAT XRAY"]) {
      out.push({ kind: "TRY", label: ex, complete: ex, run: () => { dlg.showModal(); input.value = ex; input.focus(); update(); } });
    }
  }
  finish(my, out);
  // Polymarket search is slower: add its results when they arrive.
  if ((prefix === "pm" && rest.length > 1) || (!prefix && raw && rest.length > 2 && !out.some(o => o.kind === "HL" || o.kind === "STOCK"))) {
    const rows = await getJSON(`/widgets/pm/search?query=${encodeURIComponent(rest)}`).catch(() => []);
    if (my !== seq || !Array.isArray(rows)) return;
    const more = [];
    for (const r of rows.slice(0, prefix ? 6 : 3)) {
      more.push(...symbolItems("pm", r.id, `PM: ${String(r.question).slice(0, 70)} (${Number(r.yes_pct).toFixed(0)}%)`, fn || "GP"));
    }
    const askIdx = out.findIndex(o => o.kind === "AI");
    out.splice(askIdx < 0 ? out.length : askIdx, 0, ...more);
    finish(my, out, true);
  }
}

function finish(my, out, keepSel = false) {
  if (my !== seq) return;
  const raw = input.value.trim();
  if (raw && !raw.startsWith("?") && !out.some(o => o.kind === "AI")) out.push({ kind: "AI", label: `Ask the agent: ${raw}`, run: () => ask(raw) });
  items = out.slice(0, 30);
  if (!keepSel) sel = 0;
  sel = Math.min(sel, Math.max(items.length - 1, 0));
  draw();
}
