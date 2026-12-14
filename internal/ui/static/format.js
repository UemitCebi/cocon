// Pure formatting helpers (no DOM), tested with node --test.

// stable returns v with object keys sorted at every level, so that two
// equal documents print the same way.
export function stable(v) {
  if (Array.isArray(v)) return v.map(stable);
  if (v !== null && typeof v === "object") {
    const out = {};
    for (const k of Object.keys(v).sort()) out[k] = stable(v[k]);
    return out;
  }
  return v;
}

// pretty prints JSON with sorted keys and two-space indentation.
export function pretty(v) {
  return v === undefined ? "" : JSON.stringify(stable(v), null, 2);
}

// shortId shortens a UUID for display.
export function shortId(id) {
  return typeof id === "string" && id.length > 8 ? id.slice(0, 8) : String(id ?? "");
}

// when formats an ISO time for display ("" for none).
export function when(iso, locale) {
  if (!iso) return "";
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? String(iso) : d.toLocaleString(locale);
}

// ago formats the time from iso to now as "5 min ago" / "in 3 h".
export function ago(iso, now = Date.now()) {
  if (!iso) return "";
  let s = Math.round((new Date(iso).getTime() - now) / 1000);
  const future = s > 0;
  s = Math.abs(s);
  const [n, unit] = s < 60 ? [s, "s"] : s < 3600 ? [Math.floor(s / 60), "min"] : s < 86400 ? [Math.floor(s / 3600), "h"] : [Math.floor(s / 86400), "d"];
  return future ? `in ${n} ${unit}` : `${n} ${unit} ago`;
}
