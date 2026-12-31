/** Marks whatever is being scrolled with .scrolling until it has been still a moment. */
export function showScrollbarsWhileScrolling() {
  // How much room a scrollbar takes (0 when they float), so layouts can allow for it.
  const probe = document.createElement("div");
  probe.style.cssText = "position:absolute;width:50px;height:50px;overflow:scroll;visibility:hidden";
  document.body.append(probe);
  document.documentElement.style.setProperty("--scrollbar", `${probe.offsetWidth - probe.clientWidth}px`);
  probe.remove();

  const timers = new WeakMap<Element, number>();
  document.addEventListener("scroll", (e) => {
    const el = e.target instanceof Element ? e.target : document.documentElement;
    el.classList.add("scrolling");
    clearTimeout(timers.get(el));
    timers.set(el, window.setTimeout(() => el.classList.remove("scrolling"), 900));
  }, { capture: true, passive: true });
}
