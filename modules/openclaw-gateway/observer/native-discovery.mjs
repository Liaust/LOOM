export const gatewayUrl = "ws://127.0.0.1:18891";
const listParams = {
  activeOnly: true,
  excludeSubagents: true,
  excludeCron: true,
  includeGlobal: false,
  includeUnknown: false,
  includeLastMessage: false,
  includeDerivedTitles: false,
};
export const sessionKey = /^agent:([a-z0-9][a-z0-9_-]{0,63}):([^\s\p{Cc}]{1,512})$/u;

function activeSession(row) {
  const key = typeof row?.key === "string" && sessionKey.exec(row.key);
  if (!key || key[1] !== row.agentId || ["default", "global", "main"].includes(row.agentId) ||
      /^(subagent|acp|cron|hook|heartbeat)(:|$)/.test(key[2]) ||
      typeof row.sessionId !== "string" || !row.sessionId || row.hasActiveRun !== true) return;
  const runs = Array.isArray(row.activeRunIds)
    ? row.activeRunIds.filter(id => typeof id === "string" && id.length > 0) : [];
  if (runs.length) return { key: row.key, agent: row.agentId, id: row.sessionId, runs };
}

function activeSessions(list) {
  if (!Array.isArray(list?.sessions)) throw new Error("Missing session snapshot");
  return list.sessions.map(activeSession).filter(Boolean);
}

// One snapshot at a time. Notices without complete run metadata still carry
// enough information to invalidate the snapshot. No timer or chat feed.
export function observeSessions({ request, inspect, open, report }) {
  let connection = 0;
  let connected = false;
  let subscribe = false;
  let refresh = false;
  let work;
  let handled = new Map();

  async function drain() {
    while (connected && refresh) {
      const current = connection;
      const isCurrent = () => connected && current === connection;
      refresh = false;
      let sessions;
      try {
        if (subscribe) {
          const result = await request("sessions.subscribe", {
            ...listParams, includeMessageBodies: false,
          });
          if (!isCurrent()) continue;
          if (result?.subscribed !== true) throw new Error("Missing subscription confirmation");
          subscribe = false;
          sessions = activeSessions(result.list ?? await request("sessions.list", listParams));
        } else {
          sessions = activeSessions(await request("sessions.list", listParams));
        }
      } catch {
        if (isCurrent()) report("OpenClaw session metadata unavailable");
        continue;
      }
      if (!isCurrent()) continue;

      // Keep run IDs across gateway disconnects and missed notices. Only a
      // fresh native snapshot can retire a handled ID.
      const previous = handled;
      handled = new Map();
      const pending = sessions.flatMap(session => {
        const identity = JSON.stringify([session.key, session.id]);
        const ids = new Set(session.runs.filter(id => previous.get(identity)?.has(id)));
        handled.set(identity, ids);
        return session.runs.some(id => !ids.has(id)) ? [{ session, ids }] : [];
      });
      if (!pending.length) continue;

      let views;
      try {
        views = await inspect();
      } catch {
        if (isCurrent()) report("Herdr terminal inventory unavailable");
        continue;
      }
      for (const { session, ids } of pending) {
        if (!isCurrent()) break;
        if (views.keys.has(session.key)) {
          for (const id of session.runs) ids.add(id);
          continue;
        }
        if (!views.space) continue;

        // Core inspection can take longer than the turn. Recheck the exact
        // native conversation, physical session and run before opening a view.
        let currentSession;
        try {
          const result = await request("sessions.describe", { key: session.key, agentId: session.agent });
          currentSession = activeSession(result?.session);
        } catch {
          if (isCurrent()) report("OpenClaw session metadata unavailable");
          continue;
        }
        if (!isCurrent()) break;
        if (currentSession?.key !== session.key || currentSession.id !== session.id ||
            !currentSession.runs.some(id => session.runs.includes(id) && !ids.has(id))) continue;

        // Core may open a terminal before its reply fails. Remember the attempt
        // for the active run so a missed receipt or closed view cannot replay it.
        for (const id of currentSession.runs) ids.add(id);
        views.keys.add(session.key);
        try {
          await open(currentSession, views.space);
        } catch {
          if (isCurrent()) report("Herdr terminal opening was unconfirmed");
        }
      }
    }
  }

  function wake() {
    refresh = true;
    work ??= Promise.resolve().then(drain).finally(() => {
      work = undefined;
      if (connected && refresh) return wake();
    });
    return work;
  }

  return {
    connected() {
      connection++;
      connected = true;
      subscribe = true;
      return wake();
    },
    disconnected() {
      connected = false;
    },
    gap() {
      if (connected) {
        connection++;
        return wake();
      }
    },
    event(event) {
      if (connected && event?.event === "sessions.changed") return wake();
    },
  };
}

export function followOpenClaw(GatewayClient, token, views, report) {
  const observer = observeSessions({
    ...views, report, request: (method, params) => gateway.request(method, params, { timeoutMs: 5000 }),
  });
  const gateway = new GatewayClient({
    url: gatewayUrl, token, clientName: "cli", mode: "cli", scopes: ["operator.read"],
    deviceIdentity: null,
    onHelloOk: () => { void observer.connected(); },
    onEvent: event => { void observer.event(event); },
    onGap: () => { void observer.gap(); },
    onClose: observer.disconnected,
    onReconnectPaused: () => report("OpenClaw gateway reconnect paused"),
  });
  gateway.start();
}
