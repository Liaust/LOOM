import assert from "node:assert/strict";
import { test } from "node:test";
import { followOpenClaw, observeSessions } from "./native-discovery.mjs";

const alpha = "agent:field-guide:dashboard:alpha";
const beta = "agent:field-guide:dashboard:beta";

function row(key, ...runs) {
  return {
    key, agentId: key.split(":")[1], sessionId: key + ":id",
    hasActiveRun: runs.length > 0, activeRunIds: runs,
  };
}

function harness(initial, overrides = {}) {
  let rows = initial;
  const methods = [];
  const opened = [];
  const reports = [];
  const views = new Set();
  const observer = observeSessions({
    async request(method, params) {
      methods.push({ method, params });
      if (method === "sessions.describe") {
        return { session: rows.find(row => row.key === params.key) ?? null };
      }
      const list = { sessions: rows };
      return method === "sessions.subscribe" ? { subscribed: true, list } : list;
    },
    async inspect() { return { keys: new Set(views), space: "sptest" }; },
    async open(session) {
      opened.push(session.key);
      views.add(session.key);
    },
    report: message => reports.push(message),
    ...overrides,
  });
  return {
    observer, methods, opened, reports, views,
    setRows: value => { rows = value; },
    changed: () => observer.event({ event: "sessions.changed" }),
  };
}

test("the subscription requests metadata only and opens two active conversations", async () => {
  const h = harness([
    row(alpha, "one"), row(beta, "two"),
    { ...row("agent:field-guide:dashboard:idle"), status: "running" },
    row("agent:field-guide:subagent:background", "child"),
    row("agent:field-guide:cron:scheduled-housekeeping", "scheduled"),
    { ...row("agent:field-guide:dashboard:queued"), status: "queued" },
  ]);
  await h.observer.connected();
  assert.deepEqual(h.methods, [{
    method: "sessions.subscribe",
    params: {
      activeOnly: true, excludeSubagents: true, excludeCron: true,
      includeGlobal: false, includeUnknown: false, includeLastMessage: false,
      includeDerivedTitles: false, includeMessageBodies: false,
    },
  }, ...[alpha, beta].map(key => ({
    method: "sessions.describe", params: { key, agentId: "field-guide" },
  }))]);
  assert.deepEqual(h.opened, [alpha, beta]);
  await h.observer.event({ event: "chat", payload: { message: "ignore" } });
  assert.equal(h.methods.length, 3);
});

test("a stale snapshot cannot attach to a settled run or replacement incarnation", async () => {
  for (const current of [row(alpha), { ...row(alpha, "one"), sessionId: "changed" }, row(alpha, "next")]) {
    let rereading = false;
    const h = harness([], {
      async request(method) {
        if (method === "sessions.describe") return { session: current };
        const sessions = rereading ? [current] : [row(alpha, "one")];
        rereading = true;
        return { subscribed: true, list: { sessions }, sessions };
      },
    });
    await h.observer.connected();
    assert.deepEqual(h.opened, []);
    await h.changed();
    assert.deepEqual(h.opened, current.hasActiveRun ? [alpha] : []);
  }
});

test("duplicate notices, a gap and a reconnect do not reopen a closed view for the same run", async () => {
  const h = harness([row(alpha, "one")]);
  await h.observer.connected();
  h.views.delete(alpha);
  await Promise.all([h.changed(), h.changed(), h.changed()]);
  assert.equal(h.methods.filter(call => call.method === "sessions.list").length, 1);
  await h.observer.gap();
  h.observer.disconnected();
  await h.observer.connected();
  assert.deepEqual(h.opened, [alpha]);

  h.setRows([row(alpha, "next")]);
  await h.changed();
  assert.deepEqual(h.opened, [alpha, alpha]);
  h.setRows([row(alpha, "follow-up")]);
  await h.changed();
  assert.deepEqual(h.opened, [alpha, alpha]);
});

test("reuses a view that existed before discovery", async () => {
  const h = harness([row(alpha, "one")]);
  h.views.add(alpha);
  await h.observer.connected();
  h.views.delete(alpha);
  await h.changed();
  assert.deepEqual(h.opened, []);
});

test("reconnect discards results from the previous connection", async () => {
  let finish;
  const earlier = new Promise(resolve => { finish = resolve; });
  let count = 0;
  const h = harness([], {
    async request(method) {
      if (method === "sessions.describe") return { session: row(beta, "two") };
      const list = count++ === 0 ? await earlier : { sessions: [row(beta, "two")] };
      return { subscribed: true, list };
    },
  });
  const first = h.observer.connected();
  await Promise.resolve();
  h.observer.disconnected();
  const second = h.observer.connected();
  finish({ sessions: [row(alpha, "one")] });
  await Promise.all([first, second]);
  assert.deepEqual(h.opened, [beta]);
});

test("an unconfirmed launch is never replayed for the same run", async () => {
  let attempts = 0;
  const h = harness([row(alpha, "one")], { async open() { attempts++; throw new Error("private detail"); } });
  await h.observer.connected();
  await h.changed();
  assert.equal(attempts, 1);
  assert.deepEqual(h.reports, ["Herdr terminal opening was unconfirmed"]);
});

test("the SDK client uses loopback, read scope and no device identity", () => {
  let started;
  class Client {
    constructor(options) { this.options = options; }
    start() { started = this.options; }
  }
  followOpenClaw(Client, "fixture", {}, () => {});
  assert.equal(started.url, "ws://127.0.0.1:18891");
  assert.equal(started.token, "fixture");
  assert.equal(started.deviceIdentity, null);
  assert.deepEqual(started.scopes, ["operator.read"]);
});
