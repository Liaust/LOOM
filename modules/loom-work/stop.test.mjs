import test from "node:test";
import assert from "node:assert/strict";
import { stopController, stopTarget } from "./stop.js";

function fixture(app, template = null) {
  const item = { address: "main/t4", state: "live", turn: 8, status: { state: "working", app }, template };
  const agent = { address: item.address, status: "working", app };
  const target = stopTarget(agent, [item]);
  const actions = [];
  const state = { item, agent, target, actions };
  const current = () => stopTarget(agent, [item]);
  state.stop = stopController(async ([verb, address, arg]) => {
    assert.equal(address, "main/t4");
    if (verb === "get") return { code: 0, stdout: JSON.stringify(item) };
    if (verb !== "wait") {
      actions.push(verb === "keys" ? arg : verb);
      if (state.lost) throw new Error("connection lost after write");
      if (!state.busy) { item.turn++; item.status.state = state.end || "idle"; }
    }
    return { code: 0 };
  }, current);
  return state;
}

test("native templates, in-shell Hermes and the OpenClaw TUI use their own stop keys", async () => {
  for (const [app, template, key] of [
    ["loom-tyler", "loom-herdr-tyler", "interrupt"], ["loom-mina", "loom-herdr-mina", "interrupt"],
    ["codex", null, "interrupt"], ["openclaw", "loom-herdr-mina", "esc"],
    ["loom-mina", null, "ctrl+c"], ["loom-tyler", null, "ctrl+c"],
  ]) {
    const f = fixture(app, template);
    assert.equal(await f.stop(f.target), "settled");
    assert.deepEqual(f.actions, [key]);
  }
});

test("no input after a turn, process, host or selected row changes", async () => {
  for (const change of [{ turn: 9 }, { state: "exited" }, { address: "t4" }, { status: null },
    { status: { state: "blocked", app: "loom-mina" } }, { status: { state: "working", app: "codex" } }]) {
    const f = fixture("loom-mina");
    Object.assign(f.item, change);
    assert.equal(await f.stop(f.target), "changed");
    assert.deepEqual(f.actions, []);
  }
  const f = fixture("loom-mina");
  f.agent.status = "idle";
  assert.equal(await f.stop(f.target), "changed");
  assert.deepEqual(f.actions, []);
  assert.equal(stopTarget(f.agent, [f.item]), null);
});

test("a double click, lost receipt, slow turn or pending decision never escalates", async () => {
  for (const [app, options, expected] of [
    ["loom-mina", { lost: true }, "uncertain"], ["codex", { lost: true }, "uncertain"],
    ["loom-tyler", { busy: true }, "working"], ["openclaw", { end: "blocked" }, "uncertain"],
  ]) {
    const f = Object.assign(fixture(app), options);
    const first = f.stop(f.target);
    assert.equal(await f.stop(f.target), "pending");
    assert.equal(await first, expected);
    assert.equal(f.actions.length, 1);
  }
});
