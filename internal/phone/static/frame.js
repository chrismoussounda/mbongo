(() => {
  const main = document.querySelector("[data-events]");
  if (!main) return;
  const fr = document.documentElement.lang === "fr";
  const framed = window.parent !== window;

  const tell = () => {
    if (!framed) return;
    const open = Boolean(main.querySelector(".ussd"));
    window.parent.postMessage({ type: "mbongo:prompt", open, height: Math.ceil(main.getBoundingClientRect().height) }, main.dataset.origin);
  };

  const countdowns = () => {
    for (const el of main.querySelectorAll("[data-left]")) {
      if (!el.dataset.until) el.dataset.until = Date.now() + Number(el.dataset.left) * 1000;
      const left = Math.max(0, Math.round((Number(el.dataset.until) - Date.now()) / 1000));
      const clock = `${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}`;
      el.textContent = left > 0 ? (fr ? `encore ${clock}` : `${clock} left`) : fr ? "expiré" : "expired";
      if (left === 0) {
        for (const button of el.closest(".ussd").querySelectorAll("button")) button.disabled = true;
      }
    }
  };

  // The page can recolour the frame in place. Values pass the same narrow checks as on the server
  // (appearance.go); the rest is dropped. The forms keep it, so an answer reloads with the new look.
  const props = { colorPrimary: "--accent", colorBackground: "--screen", colorText: "--ink", fontFamily: "--font", borderRadius: "--radius" };
  const color = /^(#([0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})|(rgba?|hsla?)\(([0-9.,%/ ]|deg){1,60}\))$/;
  const valid = {
    fontFamily: /^[A-Za-z0-9 ,-]{1,100}$/,
    borderRadius: /^[0-9]{1,2}(\.[0-9]{1,2})?px$/,
  };
  let look = main.dataset.appearance || "";
  const keepLook = () => {
    if (!look) return;
    for (const input of main.querySelectorAll('input[name="appearance"]')) input.value = look;
    for (const form of main.querySelectorAll("form")) {
      if (!form.querySelector('input[name="appearance"]')) {
        const input = document.createElement("input");
        Object.assign(input, { type: "hidden", name: "appearance", value: look });
        form.prepend(input);
      }
    }
  };
  const restyle = (appearance) => {
    if (!appearance || typeof appearance !== "object") return;
    const root = document.documentElement.style;
    let kept = {};
    try {
      kept = JSON.parse(look || "{}") || {};
    } catch {}
    if (appearance.theme === "light" || appearance.theme === "dark") {
      root.setProperty("color-scheme", appearance.theme);
      kept.theme = appearance.theme;
    }
    const vars = appearance.variables && typeof appearance.variables === "object" ? appearance.variables : {};
    for (const [name, prop] of Object.entries(props)) {
      const value = vars[name];
      if (typeof value !== "string" || !(valid[name] || color).test(value)) continue;
      root.setProperty(prop, value);
      (kept.variables ??= {})[name] = value;
    }
    if (!kept.theme && !kept.variables) return;
    look = JSON.stringify(kept);
    keepLook();
  };
  if (framed) {
    window.addEventListener("message", (event) => {
      if (event.source !== window.parent || event.origin !== main.dataset.origin) return;
      if (event.data?.type === "mbongo:appearance") restyle(event.data.appearance);
    });
  }

  const refresh = async () => {
    const res = await fetch(location.href, { cache: "no-store" });
    if (!res.ok) {
      main.replaceChildren();
      tell();
      return;
    }
    const next = new DOMParser().parseFromString(await res.text(), "text/html").querySelector("[data-events]");
    const prompt = main.querySelector("#prompt");
    const fresh = next?.querySelector("#prompt");
    // A prompt on screen keeps its countdown: only its queue line follows, unless another prompt replaced it.
    if (prompt && fresh && prompt.dataset.tx !== fresh.dataset.tx) prompt.replaceWith(fresh);
    else if (prompt && fresh) {
      prompt.querySelector(".queue")?.remove();
      const queue = fresh.querySelector(".queue");
      if (queue) prompt.querySelector(".ussd")?.append(queue);
    }
    keepLook();
    countdowns();
    tell();
  };

  new ResizeObserver(tell).observe(main);
  new EventSource(main.dataset.events).addEventListener("change", () => {
    refresh().catch(() => {});
  });
  countdowns();
  tell();
  setInterval(countdowns, 1000);
})();
