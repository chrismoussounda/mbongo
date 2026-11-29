(() => {
  const key = "mbongo-theme";
  const modes = ["auto", "light", "dark"];
  const labels = { auto: "◐ Auto", light: "☀ Light", dark: "☾ Dark" };
  const root = document.documentElement;

  const saved = () => {
    try {
      const m = localStorage.getItem(key);
      return modes.includes(m) ? m : "auto";
    } catch {
      return "auto";
    }
  };

  const apply = (mode) => {
    if (mode === "auto") delete root.dataset.theme;
    else root.dataset.theme = mode;
    const button = document.getElementById("theme");
    if (button) {
      button.textContent = labels[mode];
      button.setAttribute("aria-label", `Theme: ${mode}. Change`);
    }
  };

  apply(saved());

  document.addEventListener("DOMContentLoaded", () => {
    apply(saved());
    const button = document.getElementById("theme");
    if (!button) return;
    button.hidden = false;
    button.addEventListener("click", () => {
      const next = modes[(modes.indexOf(saved()) + 1) % modes.length];
      try {
        localStorage.setItem(key, next);
      } catch {}
      apply(next);
    });
  });
})();
