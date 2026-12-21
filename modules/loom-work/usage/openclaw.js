import { div } from "gpui-kit";
import { h_flex, v_flex } from "gpui-base";
import { appHome, exec, machines, readTextFile, theme } from "herdr";
import { tokens } from "./hermes/model.js";

const periods = { "7d": "7 days", "30d": "30 days", "90d": "90 days" };
const caption = (t, value) => div().text_size(11.5).text_color(t.muted).child(value);
const day = d => d.slice(5).replace("-", "/");

export default class OpenClaw {
  constructor() {
    this.range = "7d";
    this.reports = new Map();
    this.pending = new Set();
    this.errors = new Map();
  }

  get busy() { return this.pending.has(this.range); }

  show(cx) {
    const saved = this.reports.get(this.range);
    if (!saved || saved.refreshing || Date.now() - saved.at > 60000) cx.spawn(async cx => this.collect(cx));
  }

  command(range, cx) {
    if (!Object.hasOwn(periods, range)) return;
    this.range = range;
    this.show(cx);
    cx.notify();
  }

  async collect(cx) {
    const range = this.range;
    if (this.busy) return;
    this.pending.add(range);
    this.errors.delete(range);
    cx.notify();
    try {
      if (!machines().some(m => m.name === "main" && m.layout === "ready")) throw new Error();
      const script = await readTextFile(appHome() + "/mods/agent-usage/usage.py");
      if (!script) throw new Error();
      const result = await exec("/run/current-system/sw/bin/python3", ["-I", "-B", "-c", script, range],
        { on: "main", timeout: 50000 });
      if (result.code === 127) {
        this.errors.set(range, "Native OpenClaw CLI unavailable on loom-main.");
        return;
      }
      if (result.code !== 0) throw new Error();
      const report = JSON.parse(result.stdout);
      this.reports.set(range, { ...report, at: Date.now() });
    } catch {
      this.errors.set(range, "OpenClaw usage is unavailable on loom-main.");
    } finally {
      this.pending.delete(range);
      cx.notify();
    }
  }

  chart(t, report) {
    const bars = h_flex().flex_none().h(104).gap(3).items_end();
    const daily = new Map(report.daily.map(d => [d.date, d]));
    const peak = Math.max(1, ...report.daily.map(d => d.tokens));
    const data = v_flex().flex_none().p(16).gap(12).rounded(8).border(1).border_color(t.border).bg(t.background)
      .child(h_flex().items_center().child(div().font_semibold().child("Daily tokens"))
        .child(div().flex_1()).child(caption(t, "Gateway time")));
    const end = Date.parse(report.through);
    for (let ms = Date.parse(report.from); ms <= end; ms += 86400000) {
      const date = new Date(ms).toISOString().slice(0, 10);
      const n = daily.get(date)?.tokens ?? 0;
      bars.child(v_flex().id("tokens-" + date).h_full().flex_1().min_w(0).justify_end()
        .tooltip(`${date}  ·  ${tokens(n)} tokens`)
        .child(div().h(n ? Math.max(3, 104 * n / peak) : 1).rounded(3)
          .bg(n ? t.accent : t.border)));
    }
    return data.child(bars).child(h_flex().justify_between()
      .child(caption(t, day(report.from))).child(caption(t, day(report.through))));
  }

  breakdown(t, label, values, total) {
    const panel = v_flex().flex_1().min_w(0).gap(12).p(16).rounded(8).border(1).border_color(t.border)
      .bg(t.background).child(div().font_semibold().child(label));
    for (const row of [...values].sort((a, b) => b.tokens - a.tokens)) {
      const fraction = Math.min(row.tokens / Math.max(1, total), 1);
      panel.child(v_flex().gap(6).child(h_flex().gap(8).items_center()
        .child(div().flex_1().truncate().child(row.name === "main" ? "Personal" : row.name))
        .child(caption(t, tokens(row.tokens))))
        .child(h_flex().h(4).bg(t.border).rounded(2)
          .child(div().h(4).flex_basis(0).flex_grow(100 * fraction).rounded(2).bg(t.accent))
          .child(div().h(4).flex_basis(0).flex_grow(100 * (1 - fraction)))));
    }
    return panel;
  }

  render() {
    const t = theme();
    const report = this.reports.get(this.range);
    const error = this.errors.get(this.range);
    const row = h_flex().flex_none().items_center().gap(6);
    for (const [range, title] of Object.entries(periods)) {
      row.child(div().id("period-" + range).px(10).py(6).rounded(6).cursor_pointer().text_size(12)
        .bg(range === this.range ? t.selected : t.background).hover(e => e.bg(t.hover))
        .on_click((_, cx) => this.command(range, cx)).child(title));
    }
    const body = v_flex().id("openclaw-usage-body").flex_1().min_h(0).overflow_y_scroll()
      .p(22).gap(16).child(row.child(div().flex_1()).child(caption(t, "OpenClaw  ·  loom-main")));
    if (error) body.child(div().text_color(t.blocked).child(error + (report ? " Showing last successful read." : "")));
    if (!report) return this.busy ? body.child(caption(t, "Reading agent usage…")) : body;
    if (report.refreshing) body.child(caption(t, "The gateway is still counting sessions. Refresh for the latest totals."));
    if (!report.sessions) return report.refreshing ? body : body.child(caption(t, "No recorded OpenClaw sessions for this period."));
    const { totals, messages } = report;
    const card = (name, value, detail) => v_flex().flex_1().min_w(0).gap(6).p(14).rounded(8)
      .border(1).border_color(t.border).bg(t.background).child(caption(t, name))
      .child(div().text_size(24).font_semibold().child(value)).child(caption(t, detail));
    return body.child(h_flex().flex_none().gap(12)
      .child(card("Recorded tokens", tokens(totals.totalTokens), tokens(totals.cacheRead + totals.cacheWrite) + " cached"))
      .child(card("Input", tokens(totals.input), tokens(totals.output) + " output"))
      .child(card("Sessions", String(report.sessions), `${report.agents.length} active agent${report.agents.length === 1 ? "" : "s"}`))
      .child(card("Replies", String(messages.assistant), `${messages.toolCalls} tool calls · ${messages.errors} errors`)))
      .child(this.chart(t, report))
      .child(h_flex().flex_none().items_start().gap(12)
        .child(this.breakdown(t, "Agents", report.agents, totals.totalTokens))
        .child(this.breakdown(t, "Models", report.models, totals.totalTokens)))
      .child(caption(t, "Recorded activity includes cached context. It is not a separate subscription allowance."));
  }
}
