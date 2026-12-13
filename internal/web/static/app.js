// KubeBallast dashboard behaviour: drawer and copy buttons. HTMX does the rest.
(() => {
  const drawer = document.getElementById("drawer");

  // Open the drawer once its content has been swapped in.
  document.addEventListener("htmx:afterSwap", (e) => {
    if (e.detail.target.id !== "drawer-body") return;
    if (!drawer.open) drawer.showModal();
    drawer.querySelector("#drawer-title")?.focus();
  });

  // Out-of-band swaps replace the verdict chips; keep keyboard focus on the
  // chip the user just chose instead of dropping it to <body>.
  let refocus = null;
  document.addEventListener("htmx:beforeRequest", () => {
    const a = document.activeElement;
    refocus = a?.id && a.closest("#chips") ? a.id : null;
  });
  document.addEventListener("htmx:afterSettle", () => {
    if (refocus) document.getElementById(refocus)?.focus();
    refocus = null;
  });

  // Click on the backdrop closes the drawer.
  drawer.addEventListener("click", (e) => {
    if (e.target === drawer) drawer.close();
  });

  // Copy buttons: data-copy holds the exact text.
  document.addEventListener("click", async (e) => {
    const btn = e.target.closest("[data-copy]");
    if (!btn) return;
    const text = btn.dataset.copy;
    let ok = true;
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Fallback for plain-http origins other than localhost.
      const ta = Object.assign(document.createElement("textarea"), { value: text });
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.append(ta);
      ta.select();
      ok = document.execCommand("copy");
      ta.remove();
    }
    const label = btn.dataset.label ?? btn.textContent;
    btn.dataset.label = label;
    btn.textContent = ok ? "Copied" : "Copy failed, select the text";
    btn.setAttribute("aria-live", "polite");
    clearTimeout(btn._t);
    btn._t = setTimeout(() => (btn.textContent = label), 1800);
  });
})();
