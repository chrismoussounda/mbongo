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

  // A second click or Enter would send the form again: money added twice, two tokens.
  document.addEventListener("submit", (event) => {
    const form = event.target;
    if (form.method !== "post") return;
    if (form.dataset.sent) {
      event.preventDefault();
      return;
    }
    // Not disabled: a disabled submitter would drop its name and value from the form.
    form.dataset.sent = "1";
    for (const button of form.querySelectorAll("button")) button.setAttribute("aria-busy", "true");
  });

  window.addEventListener("pageshow", (event) => {
    if (!event.persisted) return;
    for (const form of document.querySelectorAll("form[data-sent]")) {
      delete form.dataset.sent;
      for (const button of form.querySelectorAll("button")) button.removeAttribute("aria-busy");
    }
  });

  document.addEventListener("DOMContentLoaded", () => {
    apply(saved());
    for (const link of document.querySelectorAll("a[data-back]")) {
      link.href += "&back=" + encodeURIComponent(location.pathname + location.search);
    }
    for (const form of document.querySelectorAll("form[data-operator-from]")) {
      const from = form.elements[form.dataset.operatorFrom];
      const sync = () => {
        const operator = from.value.split(" ")[0];
        for (const el of form.querySelectorAll("[data-operator]")) {
          const off = !el.dataset.operator.split(" ").includes(operator);
          el.hidden = off;
          el.disabled = off;
        }
        for (const select of form.querySelectorAll("select")) {
          const chosen = select.selectedOptions[0];
          if (chosen && (chosen.disabled || chosen.closest("optgroup")?.disabled)) select.selectedIndex = 0;
        }
      };
      from.addEventListener("change", sync);
      sync();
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
