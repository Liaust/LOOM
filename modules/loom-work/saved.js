// Empty rows are local bookmarks for native spaces, never terminal snapshots.
// The original ID keeps same-named spaces and same-folder checkouts distinct.
export const KEY = "loom.savedSpaces";

export function remember(saved, live, folderOf) {
  let next = saved;
  for (const w of live) {
    const old = saved[w.id];
    const machine = w.machine ?? null;
    const named = Boolean(w.named);
    // A named workspace has a fixed root. An automatic one follows its first
    // terminal, just like its label. An empty path means home on that host.
    const folder = (named ? w.folder : folderOf(w)) || "";
    if (old && old.name === w.name && old.named === named &&
        old.machine === machine && old.folder === folder) continue;
    if (next === saved) next = { ...saved };
    next[w.id] = { machine, name: w.name, named, folder };
  }
  return next;
}

export function available(saved, id, live, machines) {
  const row = saved[id];
  return !!row && !live.some(w => w.id === id) &&
    machines.some(m => m.name === row.machine && m.layout === "ready");
}

export function spaceArgs(slot, home, choice) {
  const folder = slot.folder || home;
  if (!folder?.startsWith("/") || folder.includes("\0")) throw new Error("Missing absolute folder");
  return {
    machine: slot.machine ?? "", folder,
    ...(slot.named ? { name: slot.name } : {}),
    ...(choice?.specialist ? { tab: choice.name } : {}),
    ...(choice ? { argv: choice.argv } : {}),
  };
}

export function replyId(machine, value) {
  if (typeof value !== "string" || !value) throw new Error("Missing space ID");
  const id = machine && !value.includes("/") ? machine + "/" + value : value;
  const owner = id.includes("/") ? id.slice(0, id.lastIndexOf("/")) : null;
  if (owner !== machine || id.endsWith("/")) throw new Error("Wrong machine");
  return id;
}

// A redraw can admit the new space before the native command returns.
// Remove only that exact duplicate, then transfer the original slot in place.
export function replaceSlot(root, oldId, id) {
  const replace = list => id === null ? list.filter(x => x !== oldId) :
    list.filter(x => x !== id).map(x => x === oldId ? id : x);
  return replace(root).map(x => typeof x === "string" ? x : { ...x, spaces: replace(x.spaces) });
}

export function transfer(map, oldId, id) {
  const next = { ...map };
  if (id && oldId in map) next[id] = map[oldId];
  delete next[oldId];
  return next;
}

// Command names carry the native row address, not a path or a display label.
export const suffix = id => id.replace("/", "-");
