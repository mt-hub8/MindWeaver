"use strict";

// Navigation changes presentation only. Application requests, selected scopes,
// pending answers and their invalidation rules stay with the panels.
function bindWorkspaceNavigation() {
  const labels = { contexts: "项目上下文", find: "找原文", library: "资料库", ask: "基于资料回答", settings: "设置" };
  const panels = Array.from(document.querySelectorAll("[data-workspace-view]"));
  const buttons = Array.from(document.querySelectorAll("[data-view]"));
  for (const button of buttons) {
    button.addEventListener("click", () => {
      const view = button.dataset.view;
      if (!Object.hasOwn(labels, view)) return;
      for (const panel of panels) panel.hidden = panel.dataset.workspaceView !== view;
      for (const nav of buttons) {
        if (nav.dataset.view === view) nav.setAttribute("aria-current", "page");
        else nav.removeAttribute("aria-current");
      }
      document.getElementById("workspace-location").textContent = `工作台 / ${labels[view]}`;
      const target = button.dataset.focus && document.getElementById(button.dataset.focus);
      if (target && !target.disabled) target.focus();
      else if (!button.closest(".sidebar")) {
        const main = document.getElementById("main");
        main.focus({ preventScroll: true });
        main.scrollIntoView({ behavior: "instant", block: "start" });
      }
    });
  }
}
