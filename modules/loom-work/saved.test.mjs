import test from "node:test";
import assert from "node:assert/strict";
import { groups, launchChoice } from "./model.js";
import { available, remember, replaceSlot, replyId, spaceArgs, suffix, transfer } from "./saved.js";

const hosts = [null, "main", "remote"];
const machines = hosts.map(name => ({ name, layout: "ready" }));
const live = hosts.map(machine => ({
  id: (machine ? machine + "/" : "") + "sp1", name: "~", folder: "", machine, named: true,
}));
const saved = remember({}, live, () => { throw new Error("named home must not drift"); });

test("the three homes are distinct, and changing tabs does not write state", () => {
  assert.equal(new Set(live.map(s => suffix(s.id))).size, 3);
  assert.equal(Object.keys(saved).length, 3);
  assert.equal(remember(saved, live.map(w => ({ ...w, active: true, tabs: [] }))), saved);
  assert.equal(remember(saved, []), saved);
  assert.equal(available(saved, "main/sp1", live.slice(0, 1), machines), true);
  assert.equal(available(saved, "sp1", live.slice(0, 1), machines), false);
  assert.deepEqual(spaceArgs(saved["main/sp1"], "/home/user"), {
    machine: "main", folder: "/home/user", name: "~",
  });
  assert.equal(spaceArgs(saved.sp1, "/home/local").machine, "");
  assert.throws(() => spaceArgs(saved.sp1, ""));
});

test("the last known root and label survive, not argv, status or terminal content", () => {
  const space = { ...live[0], name: "work", named: false, tabs: [{ argv: ["something"] }] };
  const auto = remember(saved, [space], () => "/work");
  assert.deepEqual(auto.sp1, { name: "work", named: false, machine: null, folder: "/work" });
  const renamed = remember(auto, [{ ...space, name: "Alpha", named: true, folder: "/work" }], () => "/other");
  assert.equal(renamed.sp1.name, "Alpha");
  assert.equal(renamed.sp1.folder, "/work");
  assert.equal(renamed["main/sp1"], saved["main/sp1"]);
  assert.equal(remember(renamed, []), renamed);
});

test("stale, returning and offline hosts cannot launch or forget a slot", () => {
  for (const layout of ["loading", "unavailable"]) {
    assert.equal(available(saved, "main/sp1", [], [{ name: "main", layout }, machines[0]]), false);
  }
  assert.equal(available(saved, "main/sp1", [], [machines[0]]), false);
  assert.equal(available(saved, "main/sp1", live, machines), false);
  assert.equal(available(transfer(saved, "main/sp1", null), "main/sp1", [], machines), false);
});

test("reopening uses only the native reply ID, preserving color, folder and order", () => {
  const old = "main/sp1", id = "main/sp2";
  assert.equal(replyId("main", id), id);
  assert.equal(replyId("main", "sp2"), id);
  assert.equal(replyId(null, "sp2"), "sp2");
  assert.throws(() => replyId(null, id));
  assert.throws(() => replyId("remote", id));
  assert.throws(() => replyId("main", null));
  const folder = { id: "folder", on: "main", folded: true, spaces: ["main/sp3", old, "main/sp4"] };
  const root = ["sp1", folder, "remote/sp1", id];
  assert.deepEqual(replaceSlot(root, old, id), ["sp1", { ...folder, spaces: ["main/sp3", id, "main/sp4"] }, "remote/sp1"]);
  assert.deepEqual(replaceSlot(root, old, null), ["sp1", { ...folder, spaces: ["main/sp3", "main/sp4"] }, "remote/sp1", id]);
  assert.deepEqual(transfer({ [old]: "red", [id]: "blue", sp1: "green" }, old, id), { [id]: "red", sp1: "green" });
  assert.equal(transfer(saved, old, id)[id], saved[old]);
});

test("agent launches use the selected preset without replaying commands", () => {
  const agents = ["codex", "openclaw"].map(key => ({ key, installed: true, run: [key] }));
  const [codex, specialist] = groups("main", agents, ["reader"]).flatMap(g => g.rows);
  const choice = launchChoice(specialist);
  assert.deepEqual(spaceArgs(saved["main/sp1"], "/home/local", choice), {
    machine: "main", folder: "/home/local", name: "~", tab: "reader",
    argv: choice.argv,
  });
  assert.notEqual(spaceArgs(saved["main/sp1"], "/home/local", launchChoice(specialist)).argv.at(-1), choice.argv.at(-1));
  assert.equal(groups("main", agents, []).flatMap(g => g.rows).find(r => r.id === "openclaw-reader"), undefined);
  assert.equal(groups(null, agents, ["reader"]).flatMap(g => g.rows).find(r => r.id === "openclaw-reader"), undefined);
  assert.deepEqual(spaceArgs({ ...saved.sp1, folder: "/one ' two", named: false }, "/other", codex),
    { machine: "", folder: "/one ' two", argv: ["codex"] });
});
