// Read only a user-supplied DSH v4 log. Never print a message or a raw JSON parse error.
import { readFileSync } from "node:fs";
import { zstdDecompressSync } from "node:zlib";

const [log, projection] = process.argv.slice(2).filter(s => !s.startsWith("--"));
const first = process.argv.slice(2).find(s => s.startsWith("--first="));
const limit = first ? Number(first.slice(8)) : Infinity;
if (!log || (first && (!Number.isSafeInteger(limit) || limit <= 0 || projection))) {
  console.error("node scripts/audit-dsh-usage.mjs <session.v4.jsonl[.zstd]> [projection.json | --first=N]");
  process.exit(1);
}
function parse(text, label) {
  try { return JSON.parse(text); }
  catch { throw Error("Invalid JSON in " + label); }
}
function counters() {
  return { replies:0, uncachedInputTokens:0, cacheReadTokens:0, cacheWriteTokens:0, outputTokens:0, totalTokens:0 };
}
const all = counters(), days = new Map(), models = new Map();
let missing = 0, inconsistent = 0, lastInput;
function group(map, key) {
  if (!map.has(key)) map.set(key, counters());
  return map.get(key);
}
const bytes = readFileSync(log);
const lines = (/\.zst(d)?$/i.test(log) ? zstdDecompressSync(bytes) : bytes).toString("utf8").split("\n");
const localDay = new Intl.DateTimeFormat("sv-SE", { timeZone:"Asia/Shanghai" });
for (const [i, line] of lines.entries()) {
  if (!line.trim()) continue;
  const row = parse(line, "line " + (i+1));
  if (row.type !== "assistant/message") continue;
  const u = row.data?.usage;
  if (!u) { missing++; continue; }
  const {inputTokens:input, cacheReadTokens:read=0, cacheWriteTokens:write=0, outputTokens:out, totalTokens:reported} = u;
  if (![input, read, write, out].every(n => Number.isSafeInteger(n) && n >= 0)) {
    throw Error("Invalid counters on line " + (i+1));
  }
  lastInput = input + read + write;
  const total = lastInput + out;
  if (reported != null && reported !== total) inconsistent++;
  const source = row.data.message?.source;
  const model = [source?.provider,source?.model].join("/");
  for (const c of [all, group(days, localDay.format(row.time)), group(models, model)]) {
    c.replies++;
    c.uncachedInputTokens += input;
    c.cacheReadTokens += read;
    c.cacheWriteTokens += write;
    c.outputTokens += out;
    c.totalTokens += total;
  }
  if (all.replies === limit) break;
}
if (!all.replies) throw Error("No DSH v4 assistant usage found");
const fullInput = all.totalTokens - all.outputTokens;
const result = { ...all, fullInput, lastInput, uncachedPlusOutput:all.uncachedInputTokens + all.outputTokens,
  inputHitPercent:fullInput ? +(100*all.cacheReadTokens/fullInput).toFixed(4) : null,
  missing, inconsistent, byDateShanghai:Object.fromEntries(days), byModel:Object.fromEntries(models) };
if (projection) {
  const rows = parse(readFileSync(projection, "utf8"), "projection").record.rows;
  const totals = rows.tokenUsage.val.totals;
  result.projectionMatches = ["uncachedInputTokens","cacheReadTokens","cacheWriteTokens","outputTokens"]
    .every(field => all[field] === totals[field]);
  const {contextWindow, pressureTokens, projectedTokens} = rows.contextPressure?.val || {};
  result.context = {contextWindow, pressureTokens, projectedTokens};
}
console.log(JSON.stringify(result, null, 2));
if (inconsistent || result.projectionMatches === false) process.exitCode = 2;
