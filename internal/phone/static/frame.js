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
