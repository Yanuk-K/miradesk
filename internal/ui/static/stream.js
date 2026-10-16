// Live venue data: one EventSource on /v1/stream carrying every topic the
// open widgets need. Subscribing or unsubscribing reconnects it (debounced)
// with the new topic set; the server keeps upstream sockets warm meanwhile.

import { apiKey } from "./api.js";

const subs = new Map(); // topic -> Set(callback)
let es = null, current = "", timer = null;
let status = "off"; // off | connecting | live | error
const listeners = new Set();

export function subscribe(topic, cb) {
  if (!subs.has(topic)) subs.set(topic, new Set());
  subs.get(topic).add(cb);
  schedule();
  return () => {
    const s = subs.get(topic);
    if (!s) return;
    s.delete(cb);
    if (!s.size) subs.delete(topic);
    schedule();
  };
}

export function onStatus(fn) { listeners.add(fn); fn(status); return () => listeners.delete(fn); }
function setStatus(s) { status = s; listeners.forEach(fn => fn(s)); }

function schedule() { clearTimeout(timer); timer = setTimeout(connect, 300); }

function connect() {
  const topics = [...subs.keys()].sort();
  const key = topics.join(",");
  if (key === current && es && es.readyState !== 2) return;
  current = key;
  es?.close();
  es = null;
  if (!topics.length) { setStatus("off"); return; }
  const k = apiKey();
  const src = new EventSource(`/v1/stream?topics=${encodeURIComponent(key)}${k ? `&api_key=${encodeURIComponent(k)}` : ""}`);
  es = src;
  setStatus("connecting");
  src.onopen = () => setStatus("live");
  src.onerror = () => { if (es === src) setStatus(src.readyState === 2 ? "error" : "connecting"); };
  for (const t of topics) {
    src.addEventListener(t, ev => {
      let data;
      try { data = JSON.parse(ev.data); } catch { return; }
      for (const cb of subs.get(t) || []) { try { cb(data); } catch (e) { console.warn("stream", t, e); } }
    });
  }
}
