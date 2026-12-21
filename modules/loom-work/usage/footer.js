import { View, div, svg } from "gpui-kit";
import { h_flex, v_flex } from "gpui-base";
import { run, theme, updates } from "herdr";

export default class Footer extends View {
  render() {
    const t = theme();
    const { app, mode } = updates();
    const update = app.ready || (app.available && !(mode === "auto" && app.downloading));
    const row = (id, icon, name, action) => h_flex().id(id).h(28).flex_none().px(8).gap(9)
      .items_center().rounded(8).cursor_pointer().text_color(id === "machine" ? t.dim : t.muted)
      .hover(s => s.bg(t.hover).text_color(t.foreground)).on_click(action)
      .when(this.narrow, el => el.relative().w(32).px(0).justify_center().tooltip(name))
      .child(svg(icon).size(14).flex_none()).when(!this.narrow, el => el.child(name));
    return v_flex().size_full().bg(t.chrome).border_t(1).border_color(t.border).px(8).pt(4).pb(8).text_size(13)
      .on_size_change(({ width }, cx) => {
        if (this.narrow !== (width < 160)) { this.narrow = width < 160; cx.notify(); }
      })
      .when(this.narrow, el => el.px(0).items_center())
      .child(row("usage", "frame/welcome/bot.svg", "Usage", () => run("mod.open", { name: "agent-usage" })))
      .child(row("settings", "mods/workspace-chrome/settings.svg", "Settings", () => run("app.settings"))
        .when(!!update, el => el.child(div().size(6).rounded_full().bg(t.accent)
          .when(this.narrow, d => d.absolute().top(5).right(6)))))
      .child(row("machine", "mods/workspace-chrome/plus.svg", "Add machine", () => run("mod.open", { name: "machine-add" })));
  }
}
