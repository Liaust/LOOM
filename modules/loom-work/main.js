import { View, div, svg, image } from "gpui-kit";
import { h_flex, v_flex, ScrollHandle } from "gpui-base";
import { checking, closeOverlay, exec, hc, knownAgents, machines, openOverlay, panes,
  nextCommand, props, run, spaces, theme } from "herdr";
import { actionFor, currentLaunchChoice, groups, hereArgs, launchChoice, openClawProgram, quote, readRoster, shellFolder, validTarget } from "./model.js";

const glyph = (path, size = 15) => svg(path).size(size).flex_none();

export default class Launcher extends View {
  init(_props, cx) {
    const options = props() ?? {};
    this.overlay = options.overlay;
    this.mode = options.mode ?? "tab";
    this.resume = options.resume;
    const pane = options.pane ? panes().find(p => p.pane === options.pane) : null;
    const space = spaces().find(s => options.space ? s.id === options.space : s.active);
    this.target = this.resume ? { machine: this.resume.machine } :
      { space: options.space ?? space?.id, machine: space?.machine ?? null,
      pane: options.pane, terminal: pane?.terminal, tab: pane?.tab };
    this.handle = cx.focus_handle();
    this.handle.focus();
    this.scroll = ScrollHandle.new();
    this.agents = [];
    this.roster = [];
    this.loading = true;
    if (checking()) return;
    if (!this.valid() || (this.mode !== "tab" && !pane)) {
      this.loading = false;
      this.error = "This panel changed. Reopen the menu.";
      return;
    }
    const machine = this.target.machine;
    cx.spawn(async cx => {
      try {
        this.agents = await knownAgents({ on: machine });
      } catch {
        this.failure = "Could not check installed agents.";
      }
      this.loading = false;
      if (machine === "main" && openClawProgram(this.agents)) this.loadRoster(cx);
      cx.notify();
    });
    // Optional native Herdr command bindings only act on a visible menu choice.
    cx.spawn(async cx => {
      for (;;) {
        const id = await nextCommand();
        const choice = this.rows().find(row => (row.program || row.action === "shell") && row.id === id);
        if (choice) this.choose(choice, cx);
      }
    });
  }

  valid() {
    if (this.resume) return machines().some(m => m.name === this.resume.machine && m.layout === "ready") &&
      !spaces().some(s => s.id === this.resume.id);
    return validTarget(this.target, spaces(), panes(), machines());
  }

  loadRoster(cx) {
    if (this.reading || !openClawProgram(this.agents)) return;
    this.reading = true;
    this.roster = [];
    this.rosterError = false;
    cx.spawn(async cx => {
      try {
        this.roster = await readRoster(exec);
      } catch { this.rosterError = true; }
      this.reading = false;
      cx.notify();
    });
  }

  here() {
    return this.mode === "here" && panes().some(p =>
      p.pane === this.target.pane && p.terminal === this.target.terminal && p.program?.shell && !p.status);
  }

  choose(row, cx) {
    if (!row?.action || this.busy) return;
    if (!this.valid()) {
      this.error = "The original terminal is unavailable. Reopen the menu.";
      cx.notify();
      return;
    }
    row = currentLaunchChoice(this.rows(), row);
    if (!row) return;
    if (row.action === "retry") { this.loadRoster(cx); cx.notify(); return; }
    this.busy = true;
    if (this.resume) {
      // The sidebar outlives this popup and owns the returned native ID.
      run("loom-spaces.wake-" + this.resume.ticket + "-" + row.id);
      closeOverlay(this.overlay);
      return;
    }
    row = launchChoice(row);
    if (row.action === "here") {
      cx.notify();
      cx.spawn(async cx => {
        try {
          const info = await hc(["get", this.target.terminal, "--json"]);
          const folder = info.code === 0 && shellFolder(JSON.parse(info.stdout));
          if (!folder || !this.valid() || !this.here()) throw new Error();
          const line = hereArgs(row, folder).map(quote).join(" ");
          const sent = await hc(["send", this.target.terminal, line, "--json"]);
          if (sent.code !== 0) throw new Error();
          closeOverlay(this.overlay);
          if (this.valid()) run("pane.focus", { pane: this.target.pane });
        } catch {
          this.busy = false;
          this.error = "Cannot confirm launch. Check the original shell first.";
          cx.notify();
        }
      });
      return;
    }
    closeOverlay(this.overlay);
    if (row.action === "space") run("space.new", { machine: this.target.machine ?? "" });
    else if (row.action === "new" || row.action === "open") {
      openOverlay({ mod: "worktree", kind: "dialog", width: row.action === "new" ? 460 : 560,
        height: row.action === "new" ? 280 : 480, props: { space: this.target.space,
          folder: panes().find(p => p.focused)?.cwd, action: row.action } });
    } else run(...actionFor(this.target, this.mode, row));
  }

  rows() {
    if (this.error) return [{ note: this.error }];
    const rows = [];
    const { machine, space } = this.target;
    const inside = this.here();
    const sections = groups(machine, this.agents, this.roster);
    let number = 0;
    for (const section of sections) {
      rows.push({ group: section.name });
      for (const item of section.rows) {
        ++number;
        rows.push({ ...item, action: inside ? "here" : "agent", number: number <= 9 ? String(number) : "" });
      }
    }
    if (this.loading) rows.push({ note: "Checking installed agents…" });
    else if (!sections.length) rows.push({ note: this.failure || "No agents installed here" });
    if (machine === "main" && !this.loading && !this.roster.length) {
      rows.push({ group: "OpenClaw" });
      if (!openClawProgram(this.agents)) rows.push({ note: "Native OpenClaw CLI unavailable on loom-main." });
      else if (this.reading) rows.push({ note: "Loading specialists…" });
      else if (this.rosterError) rows.push({ id: "retry", action: "retry", name: "Retry OpenClaw connection", icon: "spinner" });
      else rows.push({ note: "No agents available" });
    }
    if (this.mode !== "here") {
      rows.push({ divider: true }, { id: "shell", action: "shell", name: "Terminal", icon: "terminal" });
      if (this.mode === "tab" && !this.resume) {
        rows.push({ id: "space", action: "space", name: "New space", icon: "plus" });
        if (space) rows.push({ id: "new", action: "new", name: "New worktree…", icon: "branch" },
          { id: "open", action: "open", name: "Open worktree…", icon: "branch" });
      }
    }
    return rows;
  }

  render() {
    const t = theme();
    const rows = this.rows();
    const choices = rows.filter(r => r.action);
    const current = this.selected ? choices.find(r => r.id === this.selected) : choices.find(r => r.program) ??
      (!this.loading && this.resume ? choices.find(r => r.action === "shell") : null);
    const height = rows.reduce((h, r) => h + (r.group ? 27 : r.divider ? 11 : 34), this.resume ? 46 : 12);
    const verb = this.mode === "tab" ? "New tab" : this.mode !== "here" ? "Split " + this.mode :
      this.here() ? "This pane" : "New tab";
    const list = v_flex().id("launcher-list").min_h(0).flex_1().overflow_y_scrollbar()
      .track_scroll(this.scroll);
    if (this.resume) list.child(h_flex().h(34).flex_none().items_center().gap(8).px(9)
      .border_b(1).border_color(t.border)
      .child(div().min_w(0).flex_1().truncate().font_medium().child(this.resume.label))
      .child(div().flex_none().text_size(11.5).text_color(t.muted).child(this.resume.host)));
    for (const [i, row] of rows.entries()) {
      if (row.divider) {
        list.child(div().flex_none().h(1).mx(8).my(5).bg(t.border));
      } else if (row.group) {
        list.child(h_flex().h(27).flex_none().px(9).items_center().text_color(t.dim).text_size(11.5)
          .when(i !== 0, e => e.border_t(1).border_color(t.border))
          .child(div().font_medium().child(row.group))
          .when(row.group === "OpenClaw" && !!openClawProgram(this.agents), el => el.child(div().flex_1()).child(
            div().id("roster-reload").size(21).flex().items_center().justify_center().rounded(4)
              .cursor_pointer().tooltip("Refresh agents").hover(e => e.bg(t.hover).text_color(t.foreground))
              .on_click((_, cx) => { this.loadRoster(cx); cx.notify(); })
              .child(glyph("mods/workspace-chrome/spinner.svg", 12).when(this.reading === true, e => e.spin(900)))))
          .when(!this.resume && i === 0 && row.group !== "OpenClaw", e => e.child(div().flex_1()).child(this.busy ? "Starting…" : verb)));
      } else if (row.note) {
        list.child(div().h(34).flex_none().px(9).flex().items_center().text_size(12).text_color(t.muted)
          .child(div().truncate().child(row.note)));
      } else {
        const a = row.program;
        const icon = a?.icon ? a.tint ? glyph(a.icon, 16) : image(a.icon).size(16).flex_none()
          : glyph("mods/workspace-chrome/" + row.icon + ".svg");
        list.child(h_flex().id("launch-" + row.id).h(34).flex_none().items_center().gap(10).px(9)
          .rounded(6).cursor_pointer().when(current === row && !!this.selected, e => e.bg(t.selected))
          .hover(e => e.bg(t.hover)).on_click((_, cx) => this.choose(row, cx))
          .child(icon).child(div().flex_1().min_w(0).truncate().child(row.name))
          .child(div().text_size(11.5).text_color(t.dim).child(row.number ?? "")));
      }
    }
    return v_flex().w_full().h(Math.min(height, 500)).min_h(0).p(6).text_size(13)
      .bg(t.popover).text_color(t.foreground).track_focus(this.handle)
      .on_key_down((e, cx) => {
        if (e.modifiers.control || e.modifiers.platform || e.modifiers.alt || this.busy) return;
        if (e.key === "enter") this.choose(current, cx);
        else if (/^[1-9]$/.test(e.key)) this.choose(choices.find(r => r.number === e.key), cx);
        else if (choices.length && (e.key === "down" || e.key === "up")) {
          const index = this.selected ? choices.indexOf(current) : (e.key === "down" ? -1 : 0);
          const next = choices[(index + (e.key === "down" ? 1 : -1) + choices.length) % choices.length];
          this.selected = next.id;
          this.scroll.scroll_to_item(rows.indexOf(next));
          cx.notify();
        }
      }).child(list);
  }
}
