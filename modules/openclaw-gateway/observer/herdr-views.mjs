import { createHash } from "node:crypto";
import { execFile } from "node:child_process";
import { writeSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { pathToFileURL } from "node:url";
import { parseArgs, promisify } from "node:util";
import { followOpenClaw, gatewayUrl, sessionKey } from "./native-discovery.mjs";

const exec = promisify(execFile);

// Same UUIDv5 space label used by launcher.py when Core has no OpenClaw space.
const defaultSpace = "sp1263c2a101505a4c8a81d0135b071da6";
const localAddress = /^t[a-z0-9]+$/;

function tuiArgs(argv) {
  if (!Array.isArray(argv) || argv.some(arg => typeof arg !== "string")) return;
  if (basename(argv[0] ?? "") === "env" && argv[1] === "PI_PROGRAM_STATUS=1") {
    argv = argv.slice(2);
  }
  let command = ["node", "nodejs"].includes(basename(argv[0] ?? "")) ? 1 : 0;
  if (command === 1 && argv[command]?.startsWith("--env-file=")) command++;
  const executable = basename(argv[command] ?? "");
  if (executable === "openclaw-tui") return argv.slice(command + 1);
  if (["openclaw", "openclaw.mjs"].includes(executable) && argv[command + 1] === "tui") {
    return argv.slice(command + 2);
  }
}

const tuiOptions = {
  session: { type: "string" }, url: { type: "string" }, local: { type: "boolean" },
  token: { type: "string" }, password: { type: "string" }, "tls-fingerprint": { type: "string" },
  thinking: { type: "string" }, message: { type: "string" }, deliver: { type: "boolean" },
  "timeout-ms": { type: "string" }, "history-limit": { type: "string" },
};

export function herdrViews({ hc, client, home, report }) {
  return {
    async inspect() {
      // Use the agents login's native Core; its CLI owns normal startup.
      const server = await hc(["server", "status"]);
      if (!Number.isInteger(server?.pid) || server.pid <= 0) throw new Error("Herdr Core is unavailable");
      const list = await hc(["ls"]);
      const terminals = Array.isArray(list) ? list : list?.terminals;
      if (!Array.isArray(terminals)) throw new Error("Missing Herdr terminal list");
      const live = terminals.filter(row => row?.state === "live" &&
        typeof row.address === "string" && localAddress.test(row.address));
      const keys = new Set();
      let unknown = false;
      // Keep lookup bounded even when the Core registry is unexpectedly large.
      if (live.length > 128) throw new Error("Herdr terminal inventory exceeds lookup limit");
      for (let offset = 0; offset < live.length; offset += 8) {
        const batch = await Promise.allSettled(live.slice(offset, offset + 8).map(async row => {
          const terminal = await hc(["get", row.address]);
          if (!terminal || terminal.state !== "live") return;
          const args = tuiArgs(terminal.foreground ? terminal.foreground.argv : terminal.argv);
          if (!args && terminal.status?.app !== "openclaw") return;
          const selection = args && parseArgs({ args, options: tuiOptions, strict: false, allowPositionals: true });
          const url = selection?.values.url;
          if (selection?.values.local || (url && url !== gatewayUrl)) return;
          const positional = selection?.positionals ?? [];
          // A URL or short positional name may resolve outside this gateway.
          // Only a full positional key can identify a Personal conversation.
          const key = positional[0] ?? selection?.values.session ?? terminal.labels?.["loom.openclaw"];
          if (positional.length <= 1 && typeof key === "string" && sessionKey.test(key)) keys.add(key);
          else unknown = true;
        }));
        const failed = batch.find(result => result.status === "rejected");
        if (failed) throw failed.reason;
      }
      if (unknown) {
        report("New viewer deferred because an OpenClaw view has no exact session key");
        return { keys };
      }
      try {
        const reply = await hc(["connect"], {
          jsonrpc: "2.0", id: 1, method: "doc.get", params: { name: "herdr-app" },
        });
        const spaces = reply?.result?.value?.spaces ?? [];
        if (!reply?.result || !Array.isArray(spaces)) throw new Error("Missing Herdr space document");
        const matches = spaces.filter(space => space?.name === "OpenClaw");
        const space = matches.length === 0 ? defaultSpace : matches[0].id;
        if (matches.length > 1 || typeof space !== "string" || !/^sp[a-z0-9]+$/.test(space)) {
          throw new Error("Ambiguous Herdr space");
        }
        return { keys, space };
      } catch {
        report("New viewer deferred because the OpenClaw space could not be resolved");
        return { keys };
      }
    },
    async open(session, space) {
      const suffix = createHash("sha256").update(session.key).digest("hex").slice(0, 12);
      const name = `oc-${session.agent.slice(0, 16)}-${suffix}`;
      // The exact session is the only OpenClaw argument. Core owns the viewer.
      const result = await hc([
        "run", "--bg", "--no-parent", "--no-notify", "--name", name, "--cwd", home,
        "--label", `herdr.space=${space}`, "--label", `loom.openclaw=${session.key}`,
        "--", "env", "PI_PROGRAM_STATUS=1", client, "tui", "--session", session.key,
      ]);
      if (typeof result?.address !== "string" || !localAddress.test(result.address)) {
        throw new Error("Missing Herdr terminal confirmation");
      }
    },
  };
}

async function main(hcPath, client, home) {
  // The service discards SDK and CLI output. Only fixed diagnostic categories
  // written to its dedicated descriptor reach the journal.
  const reported = new Set();
  const report = message => {
    if (reported.has(message)) return;
    reported.add(message);
    writeSync(3, `OpenClaw discovery: ${message}\n`);
  };
  try {
    const token = (await readFile(join(process.env.CREDENTIALS_DIRECTORY, "gateway"), "utf8")).trim();
    if (!/^[0-9a-f]{64}$/.test(token)) throw new Error("Invalid gateway credential");
    const { GatewayClient } = await import("openclaw/plugin-sdk/gateway-runtime");
    // The gateway unit has its own HOME. Core belongs to the agents login.
    const env = {
      HOME: home,
      PATH: process.env.PATH,
      XDG_RUNTIME_DIR: `/run/user/${process.getuid()}`,
    };
    const hc = async (args, input) => {
      const argv = input ? args : ["--json", ...args];
      const call = exec(hcPath, argv, { cwd: home, env, timeout: 2500, maxBuffer: 1024 * 1024 });
      if (input) {
        call.child.stdin.on("error", () => {});
        call.child.stdin.end(JSON.stringify(input) + "\n");
      }
      try {
        const { stdout } = await call;
        return JSON.parse(stdout);
      } catch (error) {
        if (args[0] === "get" && error.code === 3) return null;
        throw error;
      }
    };
    const views = herdrViews({ hc, client, home, report });
    followOpenClaw(GatewayClient, token, views, report);
  } catch {
    report("Observer could not start");
    process.exitCode = 1;
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  await main(...process.argv.slice(2));
}
