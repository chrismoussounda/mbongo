(() => {
  const key = "mbongo-theme";
  const modes = ["auto", "light", "dark"];
  const fr = document.documentElement.lang === "fr";
  const labels = fr
    ? { auto: "◐ Auto", light: "☀ Clair", dark: "☾ Sombre" }
    : { auto: "◐ Auto", light: "☀ Light", dark: "☾ Dark" };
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
      button.setAttribute("aria-label", fr ? `Thème : ${labels[mode].slice(2)}. Changer` : `Theme: ${labels[mode].slice(2)}. Change`);
    }
  };

  apply(saved());

  document.addEventListener("DOMContentLoaded", () => {
    apply(saved());
    for (const link of document.querySelectorAll("a[data-back]")) {
      link.href += "&back=" + encodeURIComponent(location.pathname + location.search);
    }
    const account = document.getElementById("account");
    if (account) {
      fetch("/_mbongo/auth/me", { credentials: "same-origin" })
        .then((res) => (res.status === 200 ? res.json() : null))
        .then((me) => {
          if (me) account.textContent = me.login;
        })
        .catch(() => {});
    }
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
