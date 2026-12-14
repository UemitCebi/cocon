// Line diff for reviewing definitions (no DOM), tested with node --test.

// maxCells bounds the LCS table; beyond it the changed middle is shown as
// removed and added in full.
const maxCells = 4_000_000;

// lineDiff compares two texts line by line and returns operations
// {op: " " | "-" | "+", text}.
export function lineDiff(aText, bText) {
  const a = aText === "" ? [] : aText.split("\n");
  const b = bText === "" ? [] : bText.split("\n");
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let endA = a.length, endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) { endA--; endB--; }
  const out = a.slice(0, start).map((text) => ({ op: " ", text }));
  const am = a.slice(start, endA), bm = b.slice(start, endB);
  const n = am.length, m = bm.length;
  if (n * m > maxCells) {
    for (const text of am) out.push({ op: "-", text });
    for (const text of bm) out.push({ op: "+", text });
  } else {
    // lcs[i][j] = length of the LCS of am[i:] and bm[j:].
    const lcs = Array.from({ length: n + 1 }, () => new Uint32Array(m + 1));
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        lcs[i][j] = am[i] === bm[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
      }
    }
    let i = 0, j = 0;
    while (i < n || j < m) {
      if (i < n && j < m && am[i] === bm[j]) { out.push({ op: " ", text: am[i] }); i++; j++; }
      else if (i < n && (j === m || lcs[i + 1][j] >= lcs[i][j + 1])) { out.push({ op: "-", text: am[i] }); i++; }
      else { out.push({ op: "+", text: bm[j] }); j++; }
    }
  }
  for (const text of a.slice(endA)) out.push({ op: " ", text });
  return out;
}

// hunks keeps changed lines with `context` lines around them; skipped runs
// of unchanged lines become {op: "…", count}.
export function hunks(ops, context = 3) {
  const keep = ops.map(() => false);
  ops.forEach((o, i) => {
    if (o.op === " ") return;
    for (let k = Math.max(0, i - context); k <= Math.min(ops.length - 1, i + context); k++) keep[k] = true;
  });
  const out = [];
  let skipped = 0;
  ops.forEach((o, i) => {
    if (keep[i]) {
      if (skipped) out.push({ op: "…", count: skipped });
      skipped = 0;
      out.push(o);
    } else skipped++;
  });
  if (skipped) out.push({ op: "…", count: skipped });
  return out;
}

// changed reports whether a diff has any change.
export function changed(ops) {
  return ops.some((o) => o.op !== " ");
}
