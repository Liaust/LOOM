import assert from "node:assert/strict";
import { test } from "node:test";
import { herdrViews } from "./herdr-views.mjs";
import { observeSessions } from "./native-discovery.mjs";

const alpha = "agent:field-guide:dashboard:alpha";
const beta = "agent:field-guide:dashboard:beta";

function harness(initial = {}, spaces = [{ name: "OpenClaw", id: "sp20" }]) {
  const terminals = { ...initial };
  const calls = [];
  const reports = [];
  const views = herdrViews({
    client: "/fixture/bin/openclaw",
    home: "/fixture/agents",
    report: message => reports.push(message),
    async hc(args, input) {
      calls.push({ args, input });
      switch (args[0]) {
        case "server": return { pid: 123 };
        case "ls": return Object.keys(terminals).map(address => ({ address, state: "live", status: "done" }));
        case "get": return { state: "live", ...terminals[args[1]] };
        case "connect": return { result: { value: { spaces } } };
        case "run": return { address: "t9" };
        default: throw new Error("Unexpected Core operation");
      }
    },
  });
  return { views, calls, reports, terminals };
}

test("follows a native event through Core, reusing a manually resumed view", async () => {
  const h = harness({
    t1: { foreground: { argv: ["/bin/node", "--env-file=/fixture/config", "/fixture/openclaw.mjs", "tui", "--session", alpha] },
      status: { app: "openclaw", state: "done" } },
    "phone/t1": { labels: { "loom.openclaw": beta }, status: { app: "openclaw" } },
  });
  let rows = [];
  const observer = observeSessions({
    ...h.views,
    report: message => h.reports.push(message),
    async request(method, params) {
      if (method === "sessions.describe") return { session: rows.find(row => row.key === params.key) };
      const list = { sessions: rows };
      return method === "sessions.subscribe" ? { subscribed: true, list } : list;
    },
  });
  await observer.connected();
  rows = [alpha, beta].map((key, index) => ({
    key, agentId: "field-guide", sessionId: String(index),
    hasActiveRun: true, activeRunIds: [`run-${index}`],
  }));
  await observer.event({ event: "sessions.changed" });
  await observer.event({ event: "sessions.changed" });
  assert.deepEqual(h.reports, []);
  assert.deepEqual(h.calls.map(call => call.args[0]), ["server", "ls", "get", "connect", "run"]);
  assert.deepEqual(h.calls[3].input, {
    jsonrpc: "2.0", id: 1, method: "doc.get", params: { name: "herdr-app" },
  });
  const run = h.calls[4].args;
  assert.match(run[5], /^oc-field-guide-[0-9a-f]{12}$/);
  assert.deepEqual(run, [
    "run", "--bg", "--no-parent", "--no-notify", "--name", run[5], "--cwd", "/fixture/agents",
    "--label", "herdr.space=sp20", "--label", `loom.openclaw=${beta}`,
    "--", "env", "PI_PROGRAM_STATUS=1", "/fixture/bin/openclaw", "tui", "--session", beta,
  ]);
});

test("native foreground key wins over a stale launch label", async () => {
  const h = harness({
    t1: { labels: { "loom.openclaw": alpha }, status: { app: "openclaw" },
      foreground: { argv: ["openclaw", "tui", `--session=${beta}`] } },
    t2: { labels: { "loom.openclaw": alpha }, foreground: { argv: ["zsh"] } },
    t3: { foreground: { argv: ["openclaw", "tui", "--url", "ws://localhost:9000", "--session", alpha] } },
    t4: { foreground: { argv: ["openclaw", "tui", "--local", "--session", alpha] },
      status: { app: "openclaw" } },
  });
  assert.deepEqual(await h.views.inspect(), { keys: new Set([beta]), space: "sp20" });
});

test("recognizes a direct TUI launch while Core is still identifying its foreground process", async () => {
  const h = harness({ t1: { argv: ["env", "PI_PROGRAM_STATUS=1", "openclaw", "tui", "--session", alpha] } });
  assert.deepEqual(await h.views.inspect(), { keys: new Set([alpha]), space: "sp20" });
  h.terminals.t1.foreground = { argv: ["bash"] };
  assert.deepEqual(await h.views.inspect(), { keys: new Set(), space: "sp20" });
});

test("respects the native positional key and does not adopt a stale label for an unresolved target", async () => {
  const h = harness({ t1: { foreground: { argv: ["openclaw", "tui", "--history-limit", "30", beta] } } });
  assert.deepEqual(await h.views.inspect(), { keys: new Set([beta]), space: "sp20" });
  h.terminals.t1.foreground.argv[4] = "field-guide";
  h.terminals.t1.labels = { "loom.openclaw": alpha };
  assert.deepEqual(await h.views.inspect(), { keys: new Set() });
});
test("an unidentified OpenClaw view defers new attachments until identity is observed", async () => {
  const h = harness({ t1: { status: { app: "openclaw", state: "working" } } });
  assert.deepEqual(await h.views.inspect(), { keys: new Set() });
  assert.equal(h.reports.length, 1);
  h.terminals.t1.labels = { "loom.openclaw": alpha };
  assert.deepEqual(await h.views.inspect(), { keys: new Set([alpha]), space: "sp20" });
});

test("uses the established fallback space and refuses an ambiguous layout", async () => {
  const empty = harness({}, []);
  assert.equal((await empty.views.inspect()).space, "sp1263c2a101505a4c8a81d0135b071da6");
  const ambiguous = harness({}, [{ name: "OpenClaw", id: "sp20" }, { name: "OpenClaw", id: "sp21" }]);
  assert.deepEqual(await ambiguous.views.inspect(), { keys: new Set() });
  assert.equal(ambiguous.reports.length, 1);
});
