// MiraDesk bootstrap: auth, ticker, widget library, dock layout.

import { subscribe, onStatus } from "./stream.js";
import { getJSON, setKey, handleUnauthorized, esc, storage } from "./api.js";
import { sources, loadCatalog } from "./widgets.js";
import * as board from "./board.js";
import * as chat from "./chat.js";
import * as palette from "./palette.js";

const $ = id => document.getElementById(id);
let config = { auth_required: false };

async function main() {
  try { config = await getJSON("/ui/api/config"); } catch { /* defaults */ }
  handleUnauthorized(askKey);
  layout();
  try {
    await board.init();
  } catch (err) {
    $("board").innerHTML = `<div class="empty"><div><h3>Can't load dashboards</h3><p>${esc(err.message)}</p></div></div>`;
  }
  await chat.init();
  palette.init({ onAsk: text => { if ($("workspace").classList.contains("dock-hidden")) $("chat-toggle").click(); chat.send(text); } });
  library();
  ticker();
  setInterval(ticker, 60000);
  liveTicker();
}

let asking = false;
function askKey() {
  if (asking) return;
  asking = true;
  const dlg = $("keydlg");
  dlg.showModal();
  dlg.addEventListener("close", () => {
    const k = $("key-input").value.trim();
    if (k) { setKey(k); location.reload(); }
    asking = false;
  }, { once: true });
}

// ---------- dock ----------

function layout() {
  const ws = $("workspace"), toggle = $("chat-toggle");
  const setDock = open => {
    ws.classList.toggle("dock-hidden", !open);
    toggle.setAttribute("aria-pressed", String(open));
    storage.set("mmr.dock", open);
    window.dispatchEvent(new Event("resize"));
  };
  setDock(storage.get("mmr.dock", true));
  toggle.onclick = () => setDock(ws.classList.contains("dock-hidden"));
  const w = storage.get("mmr.dockW", null);
  if (w) document.documentElement.style.setProperty("--dock-w", w + "px");
  $("dock-resizer").addEventListener("pointerdown", e => {
    e.preventDefault();
    const move = ev => {
      const width = Math.max(320, Math.min(window.innerWidth * 0.6, window.innerWidth - ev.clientX));
      document.documentElement.style.setProperty("--dock-w", width + "px");
      storage.set("mmr.dockW", Math.round(width));
    };
    const up = () => { window.removeEventListener("pointermove", move); window.removeEventListener("pointerup", up); window.dispatchEvent(new Event("resize")); };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up);
  });
}

// ---------- ticker ----------

// liveTicker moves the Hyperliquid prices with every mid update.
function liveTicker() {
  subscribe("hl:mids", mids => {
    for (const el of document.querySelectorAll("#ticker [data-coin]")) {
      const v = mids[el.dataset.coin];
      if (!v) continue;
      const prev = Number(el.dataset.v || 0);
      el.dataset.v = v;
      if (prev === v) continue;
      el.textContent = fmtPx(v);
      if (prev) {
        el.classList.remove("tick-up", "tick-down");
        void el.offsetWidth; // restart the flash
        el.classList.add(v > prev ? "tick-up" : "tick-down");
      }
    }
  });
  onStatus(st => $("ticker")?.classList.toggle("streaming", st === "live"));
}

async function ticker() {
  const [perps, pm] = await Promise.allSettled([getJSON("/widgets/hl/perps?sort=volume&dex=main"), getJSON("/widgets/pm/top?limit=8")]);
  const parts = [];
  if (perps.status === "fulfilled" && Array.isArray(perps.value)) {
    for (const p of perps.value.slice(0, 12)) {
      const c = Number(p.change_24h_pct);
      parts.push(`<span class="tk"><span class="venue">HL</span><b>${esc(p.coin)}</b><span class="px" data-coin="${esc(p.coin)}">${esc(fmtPx(p.mark))}</span><span class="${c >= 0 ? "up" : "down"}">${c >= 0 ? "▲" : "▼"}${Math.abs(c).toFixed(2)}%</span><span class="venue">FUND ${esc(Number(p.funding_apr_pct).toFixed(1))}%</span></span>`);
    }
  }
  if (pm.status === "fulfilled" && Array.isArray(pm.value)) {
    for (const m of pm.value.slice(0, 8)) {
      const d = Number(m.change_1d_pts);
      parts.push(`<span class="tk"><span class="venue">PM</span>${esc(String(m.question).slice(0, 64))}<b>${esc(Number(m.yes_pct).toFixed(1))}%</b>${d ? `<span class="${d > 0 ? "up" : "down"}">${d > 0 ? "+" : ""}${d.toFixed(1)}</span>` : ""}</span>`);
    }
  }
  if (!parts.length) return;
  const run = parts.join("");
  $("ticker").innerHTML = `<span class="tk-run">${run}</span><span class="tk-run" aria-hidden="true">${run}</span>`;
}

function fmtPx(v) {
  const n = Number(v);
  if (!isFinite(n)) return "";
  return n >= 1000 ? n.toLocaleString("en-US", { maximumFractionDigits: 0 }) : n >= 1 ? n.toFixed(2) : n.toPrecision(3);
}

// ---------- widget library ----------

function library() {
  const dlg = $("library"), list = $("lib-list"), search = $("lib-search"), catBox = $("lib-sources");
  let active = ""; // subCategory filter; "" = all
  const draw = async () => {
    list.innerHTML = `<div class="lib-note">Loading…</div>`;
    let defs;
    try { defs = await loadCatalog("mmr"); }
    catch (err) { list.innerHTML = `<div class="lib-note">${esc(err.message)}</div>`; return; }
    const cats = ["", ...new Set(Object.values(defs).map(d => d.subCategory).filter(Boolean))];
    catBox.innerHTML = cats.map(c => `<button type="button" data-k="${esc(c)}" aria-pressed="${c === active}">${esc(c || "All")}</button>`).join("");
    const q = search.value.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const all = Object.values(defs).filter(d => (!active || d.subCategory === active)
      && (!q.length || q.every(t => `${d.name} ${d.description} ${d.category} ${d.subCategory}`.toLowerCase().includes(t))));
    const shown = all.slice(0, 150);
    list.innerHTML = shown.map(d => `<button class="lib-item" data-id="${esc(d.id)}"><b>${esc(d.name)}</b><small>${esc([d.category, d.subCategory, d.type].filter(Boolean).join(" · "))}</small><p>${esc(d.description || "")}</p></button>`).join("")
      + (all.length > shown.length ? `<div class="lib-note">${all.length - shown.length} more — refine the search.</div>` : "")
      + (!all.length ? `<div class="lib-note">No widgets match.</div>` : "");
  };
  catBox.onclick = e => {
    const b = e.target.closest("button[data-k]");
    if (!b) return;
    active = b.dataset.k;
    draw();
  };
  list.onclick = e => {
    const b = e.target.closest(".lib-item");
    if (!b) return;
    board.addWidget("mmr", b.dataset.id);
    dlg.close();
  };
  let t;
  search.oninput = () => { clearTimeout(t); t = setTimeout(draw, 150); };
  $("add-widget-btn").onclick = () => { dlg.showModal(); search.focus(); draw(); };
}

main();

export { sources };
