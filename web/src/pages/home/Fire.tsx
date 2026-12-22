import { useEffect, useRef } from "react";
import type { Mood } from "../../app/beacon/art";
import { FireRenderer } from "./renderer";

const reducedMotion = "(prefers-reduced-motion: reduce)";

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
    const resize = () => {
      const box = element.getBoundingClientRect();
      fire.resize(box.width, box.height, window.devicePixelRatio);
    };
    const onMotion = () => {
      fire.setStill(motion?.matches === true);
      run();
    };
    // The eyes follow the pointer anywhere on the page; only what is within
    // a line's thickness of it is pushed.
    const onPointer = (event: PointerEvent) => {
      const box = element.getBoundingClientRect();
      fire.point(event.clientX - box.left, event.clientY - box.top, true);
    };
    const onAway = () => fire.point(0, 0, false);
    const onClick = () => fire.stokeUp();

    resize();
    fire.setStill(motion?.matches === true);
    run();
    const resizes = typeof ResizeObserver === "function" ? new ResizeObserver(resize) : null;
    resizes?.observe(element);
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
    document.documentElement.addEventListener("pointerleave", onAway);
    element.addEventListener("click", onClick);
    return () => {
      fire.stop();
      renderer.current = null;
      resizes?.disconnect();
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
