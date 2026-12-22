// Line diff for reviewing definitions (no DOM), tested with node --test.

// maxCells bounds the LCS table; beyond it the changed middle is shown as
// removed and added in full.
const maxCells = 4_000_000;

// lineDiff compares two texts line by line and returns operations
// {op: " " | "-" | "+", text}.
export function lineDiff(aText: string, bText: string) {
  const a = aText === "" ? [] : aText.split("\n");
  const b = bText === "" ? [] : bText.split("\n");
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let endA = a.length,
    endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--;
    endB--;
  }
  const out = a.slice(0, start).map((text) => ({ op: " ", text }));
  const am = a.slice(start, endA),
    bm = b.slice(start, endB);
  const n = am.length,
    m = bm.length;
  if (n === 0 || m === 0 || n * m > maxCells) {
    for (const text of am) out.push({ op: "-", text });
    for (const text of bm) out.push({ op: "+", text });
  } else {
    // lcs[i][j] = length of the LCS of am[i:] and bm[j:].
    const lcs = Array.from({ length: n + 1 }, () => new Uint32Array(m + 1));
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        lcs[i][j] =
          am[i] === bm[j]
            ? lcs[i + 1][j + 1] + 1
            : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
      }
    }
    let i = 0,
      j = 0;
    while (i < n || j < m) {
      if (i < n && j < m && am[i] === bm[j]) {
        out.push({ op: " ", text: am[i] });
        i++;
        j++;
      } else if (i < n && (j === m || lcs[i + 1][j] >= lcs[i][j + 1])) {
        out.push({ op: "-", text: am[i] });
        i++;
      } else {
        out.push({ op: "+", text: bm[j] });
        j++;
      }
    }
  }
  for (const text of a.slice(endA)) out.push({ op: " ", text });
  return out;
}

export function pretty(value: unknown) {
  return (
    JSON.stringify(
      value,
      (_, v) =>
        v && typeof v === "object" && !Array.isArray(v)
          ? Object.fromEntries(
              Object.keys(v)
                .sort()
                .map((k) => [k, v[k]]),
            )
          : v,
      2,
    ) ?? ""
  );
}
export function localTime(iso: string) {
  return new Date(iso).toLocaleString();
}
export function short(id: string) {
  return id.length > 14 ? id.slice(0, 4) + "…" + id.slice(-8) : id;
}
export type NodeInfo = {
  id: string;
  name: string;
  type: string;
  params?: Record<string, unknown>;
  credentials?: Record<string, { id?: string; name?: string }>;
};
export function changes(before: NodeInfo[], after: NodeInfo[]) {
  const old = new Map(before.map((n) => [n.id, n]));
  const next = new Map(after.map((n) => [n.id, n]));
  return [...new Set([...old.keys(), ...next.keys()])].flatMap((id) => {
    const a = old.get(id),
      b = next.get(id);
    return pretty(a) === pretty(b)
      ? []
      : [{ node: (b ?? a)!, kind: !a ? "Added" : !b ? "Removed" : "Changed" }];
  });
}
