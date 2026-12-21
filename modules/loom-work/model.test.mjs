import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { herdrViews } from "../openclaw-gateway/observer/herdr-views.mjs";
import { actionFor, currentLaunchChoice, groups, hereArgs, launchChoice, quote, readRoster, shellFolder, terminalSpecialist, validTarget } from "./model.js";

const programs = ["codex", "loom-mina", "loom-tyler", "openclaw"].map(key =>
  ({ key, installed: true, run: key === "codex" ? ["codex", "--no-daemon"] : [key] }));
const sections = groups("main", programs, ["main", "reader"]);
const [codex, mina, tyler, personal, reader] = sections.flatMap(s => s.rows);

test("only installed presets; OpenClaw and Hermes never follow a shell to another host", () => {
  assert.deepEqual(sections.map(s => s.name), ["General", "Hermes", "OpenClaw"]);
  assert.deepEqual(sections.flatMap(s => s.rows.map(a => a.name)), ["Codex", "MINA", "Tyler", "Personal", "reader"]);
  assert.equal(personal.specialist, "main");
  assert.equal(reader.argv, undefined);
  for (const host of [null, "loom-vps"]) {
    assert.deepEqual(groups(host, programs, ["reader"]), [sections[0]]);
  }
  assert.deepEqual(groups("main", [{ ...programs[0], installed: false }], []), []);
  const legacy = { ...programs[3], run: ["/etc/loom-herdr/openclaw"] };
  assert.deepEqual(groups("main", [legacy], ["reader"]), []);
  assert.deepEqual(groups("main", [{ ...programs[3], installed: false }], ["reader"]), []);
});

test("the native roster projects only unique valid agent IDs and keeps an empty roster empty", async () => {
  const call = agents => readRoster(async (...args) => {
    assert.deepEqual(args, ["openclaw", ["gateway", "call", "agents.list", "--expect-url", "ws://127.0.0.1:18891",
      "--json", "--timeout", "10000"],
      { on: "main", timeout: 20000 }]);
    return { code: 0, stdout: JSON.stringify({ agents }) };
  });
  assert.deepEqual(await call([{ id: "reader", profile: "/private/work" }, { id: "reader" },
    { id: "a:b" }, null, { id: "main" }, { id: "2_field_guide_with_a_long_name" }]),
  ["reader", "main", "2_field_guide_with_a_long_name"]);
  assert.deepEqual(await call([]), []);
  await assert.rejects(call({}));
  await assert.rejects(readRoster(async () => ({ code: 127, stdout: '{"agents":[{"id":"reader"}]}' })));
});

test("an obsolete menu selection cannot launch a withdrawn profile or change its launch target", () => {
  const choice = { id: "openclaw-reader", action: "here", name: "Reader" };
  assert.equal(currentLaunchChoice([], choice), undefined);
  assert.equal(currentLaunchChoice([{...choice, action:"agent"}], choice), undefined);
  const fresh = {...choice, name:"Research reader"};
  assert.equal(currentLaunchChoice([fresh], choice), fresh);
});

const target = { space: "s1", tab: "t1", pane: "p1", terminal: "main/t1", machine: "main" };
const space = { id: "s1", active: true, machine: "main", tabs: [{ id: "t1", active: true }] };
const machine = { name: "main", layout: "ready" };

test("refuse a stale selector, switching machines, a changed terminal or a background tab", () => {
  const valid = (t = target, s = space, m = machine) => validTarget(t, [s], [target], [m]);
  assert.ok(valid());
  assert.equal(valid({ ...target, terminal: "main/t9" }), false);
  assert.equal(valid(target, { ...space, machine: "loom-vps" }), false);
  assert.equal(valid(target, { ...space, active: false }), false);
  assert.equal(valid(target, { ...space, tabs: [{ id: "t1", active: false }] }), false);
  assert.equal(valid(target, space, { ...machine, layout: "loading" }), false);
});

test("normal tab and split actions keep the exact space and do not send a task", () => {
  const first = launchChoice(reader), second = launchChoice(reader);
  assert.deepEqual(first.argv.slice(0, -1), ["env", "PI_PROGRAM_STATUS=1", "openclaw", "tui", "--session"]);
  assert.match(first.argv.at(-1), /^agent:reader:herdr-[a-f0-9]{24}$/);
  assert.notEqual(first.argv.at(-1), second.argv.at(-1));
  assert.throws(() => launchChoice({ specialist: "a:b" }));
  assert.deepEqual(actionFor(target, "tab", first), ["tab.new", { space: "s1", name: "reader", argv: first.argv }]);
  assert.deepEqual(actionFor(target, "down", second), ["pane.split", { direction: "down", pane: "p1", argv: second.argv }]);
  assert.deepEqual(actionFor(target, "right", codex), ["pane.split", { direction: "right", pane: "p1", argv: codex.argv }]);
  assert.equal(actionFor(target, "down")[1].argv, undefined);
  assert.equal(actionFor({ machine: null }, "tab", codex)[0], "space.new");
});

test("recognize native launch and foreground argv, delegated labels and existing launcher terminals", () => {
  const key = launchChoice(reader).argv.at(-1);
  assert.equal(terminalSpecialist({}, ["openclaw", "tui", "--session", key]), "reader");
  assert.equal(terminalSpecialist({}, ["/bin/node", "/app/openclaw.mjs", "tui", "--session=" + key]), "reader");
  assert.equal(terminalSpecialist({}, ["openclaw-tui", "--session", key]), "reader");
  assert.equal(terminalSpecialist({}, launchChoice(reader).argv), "reader");
  assert.equal(terminalSpecialist({}, ["/bin/node", "--env-file=/fixture/config", "/app/openclaw",
    "tui", "--session", key]), "reader");
  assert.equal(terminalSpecialist({ "loom.openclaw": "agent:research:independent-conversation" }, ["bash"]), "research");
  assert.equal(terminalSpecialist({}, ["/etc/loom-herdr/openclaw", "new", "reader"]), "reader");
  assert.equal(terminalSpecialist({}, ["/etc/loom-herdr/openclaw", "resume", "agent:reader:herdr-aabbccddeeff"]), "reader");
  assert.equal(terminalSpecialist({}, ["openclaw", "tui", "--session", "reader"]), undefined);
  assert.equal(terminalSpecialist({}, ["shell", "--session", key]), undefined);
});

test("discovery recognizes both exact keys from intentional starts of the same specialist", async () => {
  const [first, second] = [launchChoice(reader), launchChoice(reader)];
  const terminals = { t1: first.argv, t2: second.argv };
  const views = herdrViews({ hc: async ([cmd, arg]) => {
    if (cmd === "server") return { pid: 1 };
    if (cmd === "ls") return Object.keys(terminals).map(address => ({ address, state: "live" }));
    if (cmd === "get") return { state: "live", status: { app: "openclaw" }, foreground: { argv: terminals[arg] } };
    if (cmd === "connect") return { result: { value: { spaces: [] } } };
    throw new Error("Unexpected operation: " + cmd);
  } });
  assert.deepEqual((await views.inspect()).keys, new Set([first.argv.at(-1), second.argv.at(-1)]));
});

test("an existing pane needs its own foreground interactive shell", () => {
  const prompt = { pid: 7, name: "bash", cwd: "/tmp/folder", argv: ["/bin/bash"] };
  const info = { pid: 7, state: "live", foreground: prompt };
  assert.equal(shellFolder(info), prompt.cwd);
  for (const change of [{ pid: 8 }, { name: "codex" }, { argv: ["bash", "-lc", "sleep"] }, { cwd: "a\nb" }])
    assert.equal(shellFolder({ ...info, foreground: { ...prompt, ...change } }), null);
  assert.equal(shellFolder({ ...info, status: "working" }), null);
  assert.equal(shellFolder({ ...info, state: "finished" }), null);
  assert.equal(shellFolder(null), null);
});

test("honor profile roots, quote folders literally, retain Codex flags", () => {
  const folder = "/srv/loom/boxes/company/Example";
  assert.deepEqual(hereArgs(tyler, folder), [...tyler.program.run, "--in", folder]);
  assert.deepEqual(hereArgs(tyler, "/srv/loom/boxes/company-copy"), tyler.program.run);
  assert.deepEqual(hereArgs(mina, folder), mina.program.run);
  assert.deepEqual(hereArgs(mina, "/tmp"), [...mina.program.run, "--in", "/tmp"]);
  assert.deepEqual(hereArgs(codex, "/tmp"), ["codex", "--no-daemon", "--cd", "/tmp"]);
  assert.equal(quote("a'b $HOME"), "'a'\\''b $HOME'");
  const specialist = launchChoice(reader);
  assert.equal(hereArgs(specialist, "/tmp").map(quote).join(" "),
    `'env' 'PI_PROGRAM_STATUS=1' 'openclaw' 'tui' '--session' '${specialist.argv.at(-1)}'`);
});

test("GUI keeps the profile launcher; direct Core templates send no prompt", () => {
  for (const [agent, name] of [[mina, "loom-herdr-mina"], [tyler, "loom-herdr-tyler"]]) {
    for (const mode of ["tab", "right", "down"])
      assert.deepEqual(actionFor(target, mode, agent)[1].argv, agent.program.run);
    const source = readFileSync(new URL("./templates/" + name + ".md", import.meta.url), "utf8");
    const [_, header, body] = source.trim().split("---");
    assert.equal(body, "");
    assert.ok(header.includes('command: exec "$HOME/.local/bin/' + name + '"\n'));
    assert.match(header, /^stop: ctrl\+c$/m);
  }
});
