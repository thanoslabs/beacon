import { useEffect, useRef } from "react";
import type { Mood } from "../../app/beacon/art";
import { FireRenderer } from "./renderer";

const reducedMotion = "(prefers-reduced-motion: reduce)";

/**
 * How long the size must stay the same, after a change that followed
 * another closely, before the particles are placed again: placing them
 * samples a mask, which is too much for every step of a drag. Meanwhile
 * the canvas is stretched as it was.
 */
export const RESIZE_SETTLE = 150;

/**
 * The fire of the home page, in particles. It is decoration: hidden from
 * assistive technology, and the page says in words what its face shows. It
 * runs only while it can be seen, stands still for a person who asks for
 * less motion, and the page works without it, as where a canvas is missing.
 */
export function Fire({ mood }: { mood: Mood }) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const renderer = useRef<FireRenderer | null>(null);

  useEffect(() => {
    const element = canvas.current;
    const context = element?.getContext("2d") ?? null;
    if (element === null || context === null) {
      return;
    }
    const fire = new FireRenderer(element, context);
    renderer.current = fire;
    let onScreen = true;

    const motion = typeof window.matchMedia === "function" ? window.matchMedia(reducedMotion) : null;
    const run = () => {
      if (onScreen && document.visibilityState === "visible" && motion?.matches !== true) {
        fire.start();
      } else {
        fire.stop();
      }
    };
    // Where the canvas is on the page, measured when the layout changes, so
    // that a move of the pointer asks the browser for no layout.
    let left = 0;
    let top = 0;
    const measure = () => {
      const box = element.getBoundingClientRect();
      left = box.left + window.scrollX;
      top = box.top + window.scrollY;
      return box;
    };
    const resize = () => {
      const box = measure();
      fire.resize(box.width, box.height, window.devicePixelRatio);
    };
    // The first change after a pause is placed at once, as when a phone
    // turns; the changes that follow it closely, as in a drag, are placed
    // once they pause.
    let settling = 0;
    let behind = false;
    const resizeSoon = () => {
      measure();
      if (settling === 0) {
        resize();
      } else {
        behind = true;
      }
      window.clearTimeout(settling);
      settling = window.setTimeout(() => {
        settling = 0;
        if (behind) {
          behind = false;
          resize();
        }
      }, RESIZE_SETTLE);
    };
    // A move to a screen of another density, or a zoom, changes the ratio
    // without changing the size: a query for the ratio in force says so.
    let ratio: MediaQueryList | null = null;
    const onRatio = () => {
      watchRatio();
      resize();
    };
    const watchRatio = () => {
      ratio?.removeEventListener("change", onRatio);
      ratio = typeof window.matchMedia === "function" ? window.matchMedia(`(resolution: ${window.devicePixelRatio}dppx)`) : null;
      ratio?.addEventListener("change", onRatio);
    };
    const onMotion = () => {
      fire.setStill(motion?.matches === true);
      run();
    };
    // The eyes follow the pointer anywhere on the page; only what is within
    // a line's thickness of it is pushed.
    const onPointer = (event: PointerEvent) => {
      fire.point(event.pageX - left, event.pageY - top, true);
    };
    const onAway = () => fire.point(0, 0, false);
    const onClick = () => fire.stokeUp();

    resize();
    watchRatio();
    fire.setStill(motion?.matches === true);
    run();
    // The renderer does nothing for a size it has already placed, such as
    // the one the observer reports first.
    const resizes = typeof ResizeObserver === "function" ? new ResizeObserver(resizeSoon) : null;
    resizes?.observe(element);
    // The canvas moves without changing its size when what is around it
    // does, as when the results of a search open or a sentence grows a
    // link and the column centres again: the column and everything in it
    // are watched, and so is what comes into it, so that the place is
    // measured again then, and never on a move of the pointer.
    const column = element.parentElement;
    const moves = typeof ResizeObserver === "function" ? new ResizeObserver(() => measure()) : null;
    const watchColumn = () => {
      if (column === null || moves === null) {
        return;
      }
      moves.disconnect();
      moves.observe(column);
      for (const child of column.children) {
        if (child !== element) {
          moves.observe(child);
        }
      }
    };
    watchColumn();
    const arrivals =
      column !== null && typeof MutationObserver === "function"
        ? new MutationObserver(() => {
            watchColumn();
            measure();
          })
        : null;
    if (column !== null) {
      arrivals?.observe(column, { childList: true });
    }
    const sight =
      typeof IntersectionObserver === "function"
        ? new IntersectionObserver((entries) => {
            onScreen = entries.some((entry) => entry.isIntersecting);
            run();
          })
        : null;
    sight?.observe(element);
    motion?.addEventListener("change", onMotion);
    document.addEventListener("visibilitychange", run);
    window.addEventListener("pointermove", onPointer, { passive: true });
    window.addEventListener("resize", measure);
    document.documentElement.addEventListener("pointerleave", onAway);
    element.addEventListener("click", onClick);
    return () => {
      fire.stop();
      renderer.current = null;
      window.clearTimeout(settling);
      ratio?.removeEventListener("change", onRatio);
      window.removeEventListener("resize", measure);
      resizes?.disconnect();
      moves?.disconnect();
      arrivals?.disconnect();
      sight?.disconnect();
      motion?.removeEventListener("change", onMotion);
      document.removeEventListener("visibilitychange", run);
      window.removeEventListener("pointermove", onPointer);
      document.documentElement.removeEventListener("pointerleave", onAway);
      element.removeEventListener("click", onClick);
    };
  }, []);

  useEffect(() => {
    renderer.current?.setMood(mood);
  }, [mood]);

  return <canvas ref={canvas} className="fire" aria-hidden="true" data-mood={mood} />;
}
