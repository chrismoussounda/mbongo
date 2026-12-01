(() => {
  const base = document.currentScript?.src || location.href;

  window.Mbongo = {
    phone(link, options = {}) {
      const src = new URL(link, base);
      if (options.lang) src.searchParams.set("lang", options.lang);
      if (options.appearance) src.searchParams.set("appearance", JSON.stringify(options.appearance));
      const frame = document.createElement("iframe");
      frame.src = src.href;
      frame.title = options.title || "Mbongo";
      frame.hidden = true;
      Object.assign(frame.style, {
        position: "fixed",
        right: "1rem",
        bottom: "1rem",
        width: "min(24rem, calc(100vw - 2rem))",
        height: "14rem",
        border: "0",
        borderRadius: "1rem",
        boxShadow: "0 0.75rem 2rem rgb(0 0 0 / 0.35)",
        zIndex: "2147483647",
      });

      const listen = (event) => {
        if (event.origin !== src.origin || event.source !== frame.contentWindow) return;
        const message = event.data;
        if (!message || message.type !== "mbongo:prompt") return;
        frame.hidden = !message.open;
        if (message.height > 0) frame.style.height = `${Math.min(message.height, window.innerHeight - 32)}px`;
        options.onChange?.(Boolean(message.open));
      };
      window.addEventListener("message", listen);
      document.body.append(frame);

      return {
        frame,
        close() {
          window.removeEventListener("message", listen);
          frame.remove();
        },
        setAppearance(appearance) {
          frame.contentWindow?.postMessage({ type: "mbongo:appearance", appearance }, src.origin);
        },
      };
    },
  };
})();
