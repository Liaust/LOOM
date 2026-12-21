import { div, image, svg } from "gpui-kit";
import { h_flex, v_flex } from "gpui-base";
import { closeOverlay } from "herdr";
import Hermes from "./hermes/main.js";
import OpenClaw from "./openclaw.js";

const tabs = [
  ["records", "Codex & Claude"],
  ["hermes", "Hermes"],
  ["openclaw", "OpenClaw"],
];

export default class Providers {
  constructor(owner) {
    this.owner = owner;
    this.current = "records";
    this.hermes = new Hermes();
    this.openclaw = new OpenClaw();
  }

  select(key, cx) {
    this.current = key;
    if (key === "hermes") this.hermes.show(cx);
    if (key === "openclaw") this.openclaw.show(cx);
    if (key === "records") this.owner.tick(cx);
    cx.notify();
  }

  refresh(cx) {
    const view = this.current === "records" ? this.owner : this[this.current];
    cx.spawn(async cx => view.collect(cx));
  }

  command(c, cx) {
    if (tabs.some(([key]) => key === c)) this.select(c, cx);
    else if (c === "refresh") this.refresh(cx);
    else if (this.current === "hermes") this.hermes.command(c, cx);
    else if (this.current === "openclaw") this.openclaw.command(c, cx);
    else return false;
    return true;
  }

  header(t) {
    const owner = this.owner;
    const busy = this.current === "records" ? owner.busy : this[this.current].busy;
    const bar = h_flex().flex_none().h(48).px(18).gap(6).items_center().border_b(1).border_color(t.border)
      .child(div().mr(12).font_semibold().text_size(15).child("Usage"));
    for (const [key, name] of tabs) {
      const active = this.current === key;
      bar.child(h_flex().id("usage-" + key).h(29).px(10).gap(7).items_center().rounded(6).cursor_pointer()
        .text_size(12.5).text_color(active ? t.foreground : t.muted)
        .when(active, el => el.bg(t.selected).font_medium())
        .when(!active, el => el.hover(s => s.bg(t.hover).text_color(t.foreground)))
        .when(key === "hermes", el => el.child(svg("icons/hermes.svg").size(14)))
        .when(key === "openclaw", el => el.child(image("mods/loom-work/openclaw.svg").size(16)))
        .on_click((_, cx) => this.select(key, cx)).child(name));
    }
    bar.child(div().flex_1());
    if (this.current === "records") {
      if (busy || owner.snap?.at) {
        const time = owner.snap && new Date(owner.snap.at);
        const part = n => String(n).padStart(2, "0");
        bar.child(div().min_w(0).truncate().text_size(11.5).text_color(t.dim)
          .child(busy ? "Refreshing…" : `Updated ${part(time.getHours())}:${part(time.getMinutes())}`));
      }
      bar.child(div().id("usage-names").px(7).py(4).rounded(5).cursor_pointer().text_size(11.5)
        .text_color(t.muted).hover(s => s.bg(t.hover)).on_click(() => owner.flipNames())
        .child(owner.hidden() ? "Show names" : "Hide names"));
    }
    const button = (key, tip, icon, click) => div().id(key).size(27).flex().items_center().justify_center()
      .cursor_pointer().rounded(5).text_color(t.muted).hover(s => s.bg(t.hover).text_color(t.foreground))
      .tooltip(tip).on_click(click).child(icon);
    bar.child(button("usage-refresh", busy ? "Refreshing…" : "Refresh usage",
      busy ? svg("mods/workspace-chrome/spinner.svg").size(14).spin(900) : svg("mods/agent-usage/refresh.svg").size(14),
      (_, cx) => { if (!busy) this.refresh(cx); }));
    if (owner.overlay) bar.child(button("usage-close", "Close", svg("mods/pane/close.svg").size(14),
      (_, cx) => { cx.stop_propagation(); closeOverlay(owner.overlay); }));
    return bar;
  }

  render(t, cx) {
    return v_flex().size_full().min_h(0).bg(t.popover).text_color(t.foreground).text_size(13)
      .track_focus(this.owner.handle)
      .on_key_down((e, cx) => {
        if (e.key === "escape" && this.owner.overlay) {
          cx.stop_propagation();
          closeOverlay(this.owner.overlay);
        } else if (e.key === "r" && !e.modifiers?.platform && !e.modifiers?.control) {
          cx.stop_propagation();
          this.refresh(cx);
        }
      })
      .child(this.header(t)).child(this[this.current].render(cx));
  }
}
