// Pointer parallax for the hero's 3D stage. Without JS, or with reduced
// motion, the scene simply stays at its resting angle.
(() => {
  const stage = document.querySelector(".stage");
  if (!stage || matchMedia("(prefers-reduced-motion: reduce)").matches) return;
  if (!matchMedia("(hover: hover) and (pointer: fine)").matches) return;

  let frame = 0;
  window.addEventListener("pointermove", (e) => {
    cancelAnimationFrame(frame);
    frame = requestAnimationFrame(() => {
      const x = e.clientX / innerWidth - 0.5; // -0.5 .. 0.5
      const y = e.clientY / innerHeight - 0.5;
      stage.style.setProperty("--tilt-x", (-y * 8).toFixed(2) + "deg");
      stage.style.setProperty("--tilt-y", (x * 12).toFixed(2) + "deg");
    });
  });
  document.addEventListener("pointerleave", () => {
    stage.style.setProperty("--tilt-x", "0deg");
    stage.style.setProperty("--tilt-y", "0deg");
  });
})();
