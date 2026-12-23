// Three chats side by side, each with a long history and a reply being written, and somebody typing: no long task may
// grow with the time (#39416). The real app against a synthetic hub; nothing reaches a hub.
// node web/e2e/split-stream-long-tasks.mjs <web origin> <artifact-directory> [--secs <s>] [--items <n>] [--panes <1-3>] [--slow <cpu x>] [--away <s>] [--plain] [--chromium <executable>]
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => { const i = args.indexOf(name); return i < 0 ? fallback : args[i + 1]; };
const origin = args[0]?.replace(/\/$/, "");
const output = args[1];
if (!origin || !output || output.startsWith("--")) {
  console.error("usage: node web/e2e/split-stream-long-tasks.mjs <web origin> <artifact-directory> [--secs <s>] [--items <n>] [--panes <1-3>] [--slow <cpu x>] [--away <s>] [--plain] [--chromium <executable>]");
  process.exit(2);
}
mkdirSync(output, { recursive: true });
const SECS = Number(flag("--secs", 600));
const ITEMS = Number(flag("--items", 2500));
const PANES = Number(flag("--panes", 3));
const SLOW = Number(flag("--slow", 1));
const AWAY = Number(flag("--away", 0)); // at half time the page stands still for this long, as when the computer sleeps, while the hub goes on
const PLAIN = args.includes("--plain"); // no subagent in the history: the page keeps about its newest 128 items, not all of them
const LIMIT_MS = 1000;
const AT = Date.parse("2026-11-01T10:00:00Z");
const ts = (seq) => new Date(AT + seq * 1000).toISOString();
const sids = Array.from({ length: PANES }, (_, i) => `demo-agent-${i}`);

// Finished turns as the hub sends them: the work of a turn folded into one line, its answer below.
function history(sid) {
  const items = [];
  for (let seq = 1, t = 0; items.length < ITEMS; t++) {
    items.push({ id: `${sid}-u${seq}#0`, seq, ts: ts(seq), role: "user", kind: "text", text: `Turn ${t}: check the example branch`, client_msg_id: `${sid}-m${t}` });
    const from = ++seq;
    if (t % 2) {
      seq += 24;
      items.push({ id: `${sid}-f${from}#0`, seq: from, ts: ts(from), role: "assistant", kind: "fold", fold: { through_seq: seq - 1, items: 24, tools: 12 } });
    } else for (let k = 0; k < 6; k++, seq += 2) items.push(...call(sid, seq, `git log --oneline example/${t}-${k}`, "ok\n".repeat(20)));
    if (!PLAIN && t % 10 === 0) { // work handed to another Agent: the page keeps everything since the first of these
      items.push(...call(sid, seq, "", "Agent started", { tool_name: "Task", tool_input: { description: `Example part ${t}`, prompt: "Check the example." } }));
      seq += 2;
    }
    items.push({ id: `${sid}-a${seq}#0`, seq, ts: ts(seq), role: "assistant", kind: "text", text: `Pushed \`example/${t}\`.\n\n| step | result |\n|---|---|\n| build | ok |\n\n${"A line of the answer. ".repeat(20)}` });
    seq++;
  }
  return items;
}
function call(sid, seq, command, text, use = {}) {
  const id = `${sid}-c${seq}`;
  return [
    { id: `${id}#u`, seq, ts: ts(seq), role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: id, tool_input: { command }, ...use },
    { id: `${id}#r`, seq: seq + 1, ts: ts(seq + 1), role: "user", kind: "tool_result", tool_use_id: id, text },
  ];
}

const chats = sids.map((sid) => { const items = history(sid); return { sid, items, seq: items.at(-1).seq + 1, reply: "", rev: 1 }; });
const row = (c) => ({ machine_id: "demo", session_id: c.sid, title: `Example ${c.sid}`, cwd: "/tmp/example", started_by_persona: true, state: "working", status: "working", rev: c.rev, updated_at: ts(c.seq), state_since: ts(c.seq), capabilities: { send: true, read: true } });
const pane = (sid, i) => ({ kind: "pane", id: `pane-${i}`, target: { mid: "demo", sid } });
const stage = { layout: PANES === 1 ? pane(sids[0], 0) : { kind: "split", id: "split-0", direction: "horizontal", sizes: sids.map(() => 1 / PANES), children: sids.map(pane) }, focusedPaneId: "pane-0", maximizedPaneId: null, activePreset: "auto" };

const browser = await chromium.launch({ executablePath: flag("--chromium") ?? process.env.PERSONA_E2E_CHROMIUM ?? "/usr/bin/google-chrome", args: ["--no-sandbox", "--no-proxy-server"] });
const context = await browser.newContext({ viewport: { width: 1720, height: 960 }, serviceWorkers: "block" });
await context.addInitScript((stage) => {
  localStorage.setItem("persona.token", "synthetic-token");
  localStorage.setItem("persona.splitStage.v1", JSON.stringify(stage));
  window.__tasks = [];
  window.__keys = [];
  new PerformanceObserver((l) => { for (const e of l.getEntries()) window.__tasks.push([Math.round(e.startTime), Math.round(e.duration)]); }).observe({ type: "longtask", buffered: true });
  new PerformanceObserver((l) => { for (const e of l.getEntries()) if (e.name === "keydown") window.__keys.push([Math.round(e.startTime), Math.round(e.duration)]); }).observe({ type: "event", durationThreshold: 16 });
}, stage);
await context.route((url) => !url.href.startsWith(origin), (route) => route.abort());
await context.route("**/api/v1/**", async (route) => {
  const url = new URL(route.request().url());
  const p = url.pathname.replace(/^.*\/api\/v1/, "");
  const chat = chats.find((c) => p.includes(`/${c.sid}`));
  let body = {};
  if (p === "/machines") body = { machines: [{ id: "demo", name: "Example computer", online: true, os: "linux" }] };
  else if (p === "/sessions") body = { sessions: chats.map(row) };
  else if (p === "/assistant") body = { machine_id: "demo", main: "other", conversations: [], tasks: [], memory: [] };
  else if (chat && p.endsWith("/items")) {
    const after = Number(url.searchParams.get("after_seq") ?? NaN);
    body = url.searchParams.has("before_seq") ? { items: [], has_more: false } : { items: Number.isNaN(after) ? chat.items : chat.items.filter((i) => i.seq > after), has_more: false, to_seq: chat.seq - 1, history: "h1" };
  } else if (p.endsWith("/items")) body = { items: [], has_more: false };
  else if (chat) body = { session: row(chat) };
  await route.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
});
let socket;
await context.routeWebSocket((url) => url.pathname.endsWith("/api/v1/ws"), (ws) => {
  socket = ws;
  ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: [] }));
  ws.onMessage((raw) => { if (JSON.parse(String(raw)).type === "app_ping") ws.send(JSON.stringify({ type: "pong" })); });
});
const push = (message) => socket?.send(JSON.stringify({ machine_id: "demo", ...message }));
function add(c, items) {
  const from = c.seq - 1;
  c.items.push(...items);
  c.seq = items.at(-1).seq + 1;
  push({ type: "items", session_id: c.sid, history: "h1", from_seq: from, to_seq: c.seq - 1, items });
}
/** One beat of a chat at work: the reply grows, a tool starts and ends, now and then with a large output. */
function beat(c, n) {
  if (n % 100 > 70) { // the turn's answer, written over three seconds
    c.reply += `Checked \`example/${n}\` and noted what changed, with a **finding** or two.${n % 9 ? " " : "\n\n"}`;
    push({ type: "delta", session_id: c.sid, text: c.reply });
  } else if (n % 2 === 0) {
    const [use, result] = call(c.sid, c.seq, `check example/${n}`, n % 40 === 0 ? "a line of a large output\n".repeat(3000) : "ok\n".repeat(30));
    add(c, [use]);
    add(c, [result]);
    c.rev++;
    push({ type: "sessions", sessions: chats.map(row) });
  }
  if (n % 100 === 99) { // the reply is written: its text lands as an item and the next turn begins
    add(c, [{ id: `${c.sid}-r${n}#0`, seq: c.seq, ts: ts(c.seq), role: "assistant", kind: "text", text: c.reply }]);
    push({ type: "delta", session_id: c.sid, text: "" });
    c.reply = "";
    add(c, [{ id: `${c.sid}-q${n}#0`, seq: c.seq, ts: ts(c.seq), role: "user", kind: "text", text: "Go on", client_msg_id: `${c.sid}-q${n}` }]);
  }
}

const page = await context.newPage();
const errors = [];
page.on("pageerror", (e) => errors.push(String(e)));
await page.goto(`${origin}/split`);
await page.waitForFunction((n) => document.querySelectorAll("[data-chat-scroll]").length >= n, PANES, { timeout: 25_000 }).catch(async (e) => { await page.screenshot({ path: join(output, "stuck.png") }); throw new Error(`the panes did not open: ${JSON.stringify({ url: page.url(), errors, text: (await page.evaluate(() => document.body.innerText)).slice(0, 400) })}`, { cause: e }); });
await page.waitForTimeout(4000);
const cdp = await context.newCDPSession(page);
if (SLOW > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: SLOW });
await page.screenshot({ path: join(output, "before.png") });
// the first pane's message box; a split pane keeps it folded until it is asked for
await page.evaluate(() => { const box = document.querySelector("[data-composer-input]"); if (!box.getClientRects().length) box.closest("[data-split-pane]")?.querySelector("[data-composer-collapsed-bar]")?.click(); box.focus(); });
if (process.env.PROFILE) { await cdp.send("Profiler.enable"); await cdp.send("Profiler.setSamplingInterval", { interval: 2000 }); await cdp.send("Profiler.start"); }
const zero = await page.evaluate(() => performance.now());
const started = Date.now();
let stop = false, n = 0, back = null;
// Read as it goes: a page that has stopped answering still leaves the minutes before it.
let seen = null, answered = true;
const read = async () => {
  const now = await Promise.race([page.evaluate((zero) => ({ tasks: window.__tasks.map(([at, ms]) => [at - zero, ms]).filter(([at]) => at >= 0), keys: window.__keys.map(([at, ms]) => [at - zero, ms]).filter(([at]) => at >= 0), heap: performance.memory?.usedJSHeapSize, nodes: document.getElementsByTagName("*").length }), zero).catch(() => null), new Promise((done) => setTimeout(() => done(null), 50_000))]);
  answered = !!now;
  if (now) seen = { ...now, tasks: now.tasks.filter(([, ms]) => !AWAY || ms < AWAY * 1000) }; // the pause itself is not the page's
};
const reading = (async () => {
  for (let k = 1; !stop; k++) {
    while (!stop && Date.now() < started + k * 30_000) await new Promise((done) => setTimeout(done, 200));
    if (stop || back?.away) continue;
    await read();
    const from = (k - 1) * 30_000, half = (seen?.tasks ?? []).filter(([at]) => at >= from && at < from + 30_000).map(([, ms]) => ms);
    console.log(`${k * 30} s: ${answered ? `${half.length} long tasks, longest ${Math.max(0, ...half)} ms, ${half.reduce((x, y) => x + y, 0)} ms in all; ${Math.round((seen.heap ?? 0) / 1e6)} MB; ${seen.nodes} elements` : "the page does not answer"}`);
  }
})();
const streaming = (async () => {
  for (; !stop; n++) {
    for (const c of chats) beat(c, n);
    await new Promise((done) => setTimeout(done, Math.max(0, started + (n + 1) * 100 - Date.now())));
  }
})();
const typing = (async () => {
  for (let k = 0; !stop; k++) {
    if (back?.away) { await new Promise((done) => setTimeout(done, 100)); continue; }
    await Promise.race([page.keyboard.press(k % 40 < 20 ? "a" : "Backspace"), new Promise((done) => setTimeout(done, 30_000))]);
    await new Promise((done) => setTimeout(done, 180));
  }
})();
if (AWAY) {
  await new Promise((done) => setTimeout(done, SECS * 500));
  back = { away: true };
  await cdp.send("Debugger.enable");
  await cdp.send("Debugger.pause");
  await new Promise((done) => setTimeout(done, AWAY * 1000));
  await cdp.send("Debugger.resume");
  await cdp.send("Debugger.disable");
  back = { at: Date.now() - started };
}
await new Promise((done) => setTimeout(done, Math.max(0, started + SECS * 1000 - Date.now())));
stop = true;
await Promise.all([streaming, typing, reading]);
if (process.env.PROFILE) writeFileSync(process.env.PROFILE, JSON.stringify((await cdp.send("Profiler.stop")).profile));
await Promise.race([page.screenshot({ path: join(output, "after.png"), timeout: 20_000 }).catch(() => {}), new Promise((done) => setTimeout(done, 21_000))]);
await read();
const minutes = [];
for (const [at, ms] of seen?.tasks ?? []) { const m = (minutes[Math.floor(at / 60_000)] ??= { count: 0, longest: 0, total: 0 }); m.count++; m.total += ms; m.longest = Math.max(m.longest, ms); }
const pick = (values, f) => { const v = [...values].sort((a, b) => a - b); return v.length ? v[Math.min(v.length - 1, Math.floor(f * v.length))] : 0; };
const keys = (seen?.keys ?? []).map(([, ms]) => ms);
const all = (seen?.tasks ?? []).map(([, ms]) => ms);
const afterBack = back?.at && seen ? seen.tasks.filter(([at]) => at >= back.at - 200 && at < back.at + 10_000).map(([, ms]) => ms) : undefined;
const result = { origin, panes: PANES, items: ITEMS, secs: SECS, slow: SLOW, plain: PLAIN, beats: n, longest: Math.max(0, ...all), perMinute: Array.from(minutes, (m) => m ?? { count: 0, longest: 0, total: 0 }), keyDelay: { p50: pick(keys, 0.5), p95: pick(keys, 0.95), max: Math.max(0, ...keys), count: keys.length }, afterBack: afterBack && { longest: Math.max(0, ...afterBack), total: afterBack.reduce((a, b) => a + b, 0) }, heapMB: Math.round((seen?.heap ?? 0) / 1e6), errors };
result.answered = answered;
result.status = answered && !errors.length && result.longest <= LIMIT_MS ? "pass" : "fail";
writeFileSync(join(output, "results.json"), JSON.stringify(result, null, 2) + "\n");
console.log(`${result.status.toUpperCase()} split-stream-long-tasks: ${answered ? "" : "the page stopped answering; until then "}longest ${result.longest} ms; per minute ${result.perMinute.map((m) => `${m.count}×/${m.longest}/${Math.round(m.total / 1000)}s`).join(" ")}; key ${result.keyDelay.p50}/${result.keyDelay.p95}/${result.keyDelay.max} ms; heap ${result.heapMB} MB${result.afterBack ? `; after ${AWAY} s away ${result.afterBack.longest} ms, ${result.afterBack.total} ms in 10 s` : ""}${errors.length ? `; ${errors.length} errors: ${errors[0]}` : ""}`);
await browser.close();
process.exitCode = result.status === "pass" ? 0 : 1;
