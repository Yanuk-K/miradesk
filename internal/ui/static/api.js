// Network helpers: API-key aware fetch and an SSE reader for POST streams
// (EventSource only supports GET, the agent protocol is POST).

const KEY = "mmr.apiKey";

function storedKey() {
  try { return localStorage.getItem(KEY) || ""; } catch { return ""; }
}

export function apiKey() { return storedKey(); }

export function setKey(k) {
  try { localStorage.setItem(KEY, k); } catch { /* private mode */ }
}

export function authHeaders(extra = {}) {
  const k = storedKey();
  return k ? { ...extra, Authorization: `Bearer ${k}` } : extra;
}

let onUnauthorized = () => {};
export function handleUnauthorized(fn) { onUnauthorized = fn; }

export async function getJSON(url, opts = {}) {
  return (await getJSONMeta(url, opts)).body;
}

// getJSONMeta also returns the freshness headers widget endpoints send:
// asOf (when the oldest upstream data was fetched) and source.
export async function getJSONMeta(url, { signal } = {}) {
  const res = await fetch(url, { headers: authHeaders({ Accept: "application/json" }), signal });
  if (res.status === 401) { onUnauthorized(); throw new Error("API key required"); }
  const asOf = Date.parse(res.headers.get("X-As-Of") || "") || null;
  const meta = { asOf, source: res.headers.get("X-Source") || "" };
  if (res.status === 204) return { body: null, ...meta };
  const text = await res.text();
  let body;
  try { body = text ? JSON.parse(text) : null; } catch { body = text; }
  if (!res.ok) {
    const detail = body && typeof body === "object" ? (body.detail || body.error || JSON.stringify(body)) : body;
    throw new Error(`${res.status} ${typeof detail === "string" ? detail : JSON.stringify(detail)}`);
  }
  return { body, ...meta };
}

export async function putJSON(url, value) {
  const res = await fetch(url, { method: "PUT", headers: authHeaders({ "Content-Type": "application/json" }), body: JSON.stringify(value) });
  if (res.status === 401) { onUnauthorized(); throw new Error("API key required"); }
  if (!res.ok) throw new Error(`${res.status} ${await res.text()}`);
  return res.json();
}

// streamSSE POSTs body and calls onEvent(event, data) for each SSE event.
export async function streamSSE(url, body, onEvent, { signal, headers = {} } = {}) {
  const res = await fetch(url, {
    method: "POST", signal,
    headers: authHeaders({ "Content-Type": "application/json", Accept: "text/event-stream", ...headers }),
    body: JSON.stringify(body),
  });
  if (res.status === 401) { onUnauthorized(); throw new Error("API key required"); }
  if (!res.ok || !res.body) throw new Error(`${res.status} ${await res.text()}`);
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = "", event = "", data = [];
  const dispatch = () => {
    if (data.length) {
      let parsed;
      try { parsed = JSON.parse(data.join("\n")); } catch { parsed = data.join("\n"); }
      onEvent(event || "message", parsed);
    }
    event = ""; data = [];
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    let nl;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).replace(/\r$/, "");
      buf = buf.slice(nl + 1);
      if (line === "") dispatch();
      else if (line.startsWith(":")) continue;
      else if (line.startsWith("event:")) event = line.slice(6).trim();
      else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
    }
  }
  dispatch();
}

export function uid(prefix = "w") {
  const r = (crypto.randomUUID ? crypto.randomUUID() : Math.random().toString(16).slice(2) + Date.now().toString(16));
  return prefix === "uuid" ? r : `${prefix}_${r.replace(/-/g, "").slice(0, 10)}`;
}

export function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

export function toast(msg, ms = 2600) {
  const el = document.getElementById("toast");
  if (!el) return;
  el.textContent = msg;
  el.classList.add("show");
  clearTimeout(toast._t);
  toast._t = setTimeout(() => el.classList.remove("show"), ms);
}

export const storage = {
  get(k, def) { try { const v = localStorage.getItem(k); return v ? JSON.parse(v) : def; } catch { return def; } },
  set(k, v) { try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* quota / private */ } },
};
