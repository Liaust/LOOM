const CLIENT = "openclaw";
const AGENT = /^[a-z0-9][a-z0-9_-]{0,63}$/;
const SESSION = /^agent:([a-z0-9][a-z0-9_-]{0,63}):[^\s\p{Cc}]{1,512}$/u;
const SHELLS = new Set(["sh", "bash", "zsh", "dash", "ksh", "fish"]);
const COMPANY = "/srv/loom/boxes/company";

export function openClawProgram(agents) {
  return agents.find(a => a.key === CLIENT && a.installed && Array.isArray(a.run) && a.run[0] === CLIENT);
}

export function currentLaunchChoice(rows, choice) {
  if (!choice?.action) return undefined;
  return rows.find(row => row.id === choice.id && row.action === choice.action);
}

export async function readRoster(exec) {
  const result = await exec(CLIENT, ["gateway", "call", "agents.list", "--expect-url", "ws://127.0.0.1:18891",
    "--json", "--timeout", "10000"],
    { on: "main", timeout: 20000 });
  if (result.code !== 0) throw new Error("Could not read the OpenClaw roster.");
  const { agents } = JSON.parse(result.stdout);
  if (!Array.isArray(agents)) throw new Error("Missing OpenClaw roster.");
  return [...new Set(agents.map(row => row?.id).filter(id => typeof id === "string" && AGENT.test(id)))];
}

export function launchChoice(choice) {
  if (!choice?.specialist) return choice;
  if (typeof choice.specialist !== "string" || !AGENT.test(choice.specialist)) {
    throw new Error("Invalid OpenClaw agent ID.");
  }
  // The key identifies a conversation. It is not a credential.
  const suffix = Array.from({ length: 3 }, () =>
    Math.floor(Math.random() * 0x100000000).toString(16).padStart(8, "0")).join("");
  return { ...choice, argv: ["env", "PI_PROGRAM_STATUS=1", CLIENT, "tui", "--session",
    `agent:${choice.specialist}:herdr-${suffix}`] };
}

export function terminalSpecialist(labels, argv) {
  const label = SESSION.exec(labels?.["loom.openclaw"] ?? "")?.[1];
  if (!Array.isArray(argv) || argv.some(arg => typeof arg !== "string")) return label;
  if (argv.at(-3) === "/etc/loom-herdr/openclaw") {
    const [action, target] = argv.slice(-2);
    if (action === "new" && AGENT.test(target)) return target;
    if (action === "resume") return SESSION.exec(target)?.[1];
  }
  const basename = path => path?.split("/").at(-1);
  if (basename(argv[0]) === "env" && argv[1] === "PI_PROGRAM_STATUS=1") {
    argv = argv.slice(2);
  }
  let command = ["node", "nodejs"].includes(basename(argv[0])) ? 1 : 0;
  if (command === 1 && argv[command]?.startsWith("--env-file=")) command++;
  const executable = basename(argv[command]);
  let args;
  if (executable === "openclaw-tui") args = argv.slice(command + 1);
  else if ([CLIENT, "openclaw.mjs"].includes(executable) && argv[command + 1] === "tui") {
    args = argv.slice(command + 2);
  }
  if (!args) return label;
  const at = args.indexOf("--session");
  const key = at >= 0 ? args[at + 1] : args.find(arg => arg.startsWith("--session="))?.slice(10);
  return SESSION.exec(key ?? "")?.[1] ?? label;
}

export function groups(machine, agents, roster) {
  const installed = key => agents.find(a => a.key === key && a.installed && Array.isArray(a.run) && a.run.length);
  const preset = (key, name) => {
    const program = installed(key);
    return program ? [{ id: key, name, program, argv: program.run }] : [];
  };
  const sections = [{ name: "General", rows: preset("codex", "Codex") }];
  if (machine === "main") {
    sections.push({ name: "Hermes", rows: [...preset("loom-mina", "MINA"), ...preset("loom-tyler", "Tyler")] });
    const program = openClawProgram(agents);
    if (program) sections.push({ name: "OpenClaw", rows: roster.filter(id => AGENT.test(id)).map(id => ({
      id: "openclaw-" + id, name: id === "main" ? "Personal" : id, program,
      specialist: id,
    })) });
  }
  return sections.filter(s => s.rows.length);
}

// A popup belongs to the original space and pane, not whatever has focus later.
export function validTarget(target, spaces, panes, machines) {
  if (!machines.some(m => m.name === target.machine && m.layout === "ready")) return false;
  if (!target.space) return !target.pane && target.machine === null && !spaces.some(s => s.active);
  const space = spaces.find(s => s.id === target.space && s.machine === target.machine);
  if (!space || !space.active) return false;
  if (!target.pane) return true;
  return space.tabs.some(t => t.id === target.tab && t.active) && panes.some(p =>
    p.pane === target.pane && p.tab === target.tab && p.terminal === target.terminal);
}

export function shellFolder(info) {
  const f = info?.foreground;
  const scripted = f?.argv?.slice(1).some(a => !a.startsWith("-") || /^-[^-]*c/.test(a) || a === "--command");
  if (info?.state !== "live" || !f?.cwd || !SHELLS.has(f.name?.replace(/^-/, "")) ||
      scripted || f.pid !== info.pid || info.status || /[\x00-\x1f\x7f]/.test(f.cwd)) return null;
  return f.cwd;
}

export function hereArgs(choice, folder) {
  if (choice.id === "codex") return [...choice.argv, "--cd", folder];
  const company = folder === COMPANY || folder.startsWith(COMPANY + "/");
  if ((choice.id === "loom-mina" && !company) || (choice.id === "loom-tyler" && company))
    return [...choice.argv, "--in", folder];
  // Other profiles and native OpenClaw sessions start in their own workspaces.
  return choice.argv;
}

export const quote = value => "'" + value.replace(/'/g, "'\\''") + "'";

export function actionFor(target, mode, choice) {
  const argv = choice?.argv;
  if (mode === "down" || mode === "right") return ["pane.split", { direction: mode, pane: target.pane, argv }];
  const name = choice?.specialist ? choice.name : undefined;
  if (!target.space) return ["space.new", { machine: "", tab: name, argv }];
  return ["tab.new", { space: target.space, name, argv }];
}
