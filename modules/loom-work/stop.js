// A Core turn advances when the agent leaves "working", even on interruption.
// Keep the ticket from menu-open time; never retarget the current selection.
export function stopTarget(agent, terminals) {
  if (!agent?.address || !agent.app || agent.status !== "working") return null;
  const t = terminals.find(t => t.address === agent.address);
  if (t?.state !== "live" || !Number.isSafeInteger(t.turn) || t.turn < 0) return null;
  const { address, app } = agent;
  const id = [address.replace("/", "-"), app, t.turn].join("-");
  return { address, app, turn: t.turn, id };
}

export function stopController(hc, current) {
  const pending = new Set();
  async function get(address) {
    const result = await hc(["get", address, "--json"]);
    if (result.code !== 0) throw new Error("Terminal unavailable");
    return JSON.parse(result.stdout);
  }

  return async function stop(target) {
    if (!target) return "inactive";
    const { address, app, turn, id } = target;
    if (pending.has(address)) return "pending";
    pending.add(address);
    let sent = false;
    try {
      const live = await get(address);
      if (live.state !== "live" || live.address !== address || live.turn !== turn ||
          live.status?.app !== app || live.status.state !== "working" || current(address)?.id !== id)
        return "changed";

      // Templates cover newly created terminals. A shell already running
      // when Hermes starts can default to Escape. An OpenClaw TUI launched
      // from an existing shell must use its own Esc, regardless of template.
      const hermes = app === "loom-mina" || app === "loom-tyler";
      const key = app === "openclaw" ? "esc"
        : hermes && live.template !== "loom-herdr-" + app.slice(5) ? "ctrl+c" : null;
      sent = true;
      if (key) {
        const reply = await hc(["keys", address, key, "--json"]);
        if (reply.code !== 0) return "uncertain";
        await hc(["wait", address, "--timeout", "4", "--json"]);
      } else {
        const reply = await hc(["interrupt", address, "--timeout", "4", "--json"]);
        if (reply.code !== 0) return "uncertain";
      }

      const after = await get(address);
      if (after.state !== "live" || after.address !== address || after.status?.app !== app)
        return "uncertain";
      if (after.status.state === "working" && after.turn === turn) return "working";
      return after.turn === turn + 1 && ["idle", "done"].includes(after.status.state)
        ? "settled" : "uncertain";
    } catch {
      return sent ? "uncertain" : "unavailable";
    } finally {
      pending.delete(address);
    }
  };
}
