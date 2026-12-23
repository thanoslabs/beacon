import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Fire } from "./Fire";

const points: [number, number][] = [];

vi.mock("./renderer", () => ({
  FireRenderer: class {
    resize() {}
    setMood() {}
    setStill() {}
    point(x: number, y: number, present: boolean) {
      if (present) {
        points.push([x, y]);
      }
    }
    stokeUp() {}
    start() {}
    stop() {}
  },
}));

// The observers of the page, to be told of changes by the test.
const observers: { callback: ResizeObserverCallback; targets: Element[] }[] = [];

class FakeResizeObserver {
  private entry: { callback: ResizeObserverCallback; targets: Element[] };
  constructor(callback: ResizeObserverCallback) {
    this.entry = { callback, targets: [] };
    observers.push(this.entry);
  }
  observe(target: Element) {
    this.entry.targets.push(target);
  }
  unobserve() {}
  disconnect() {
    this.entry.targets = [];
  }
}

function resized(target: Element) {
  for (const { callback, targets } of observers) {
    if (targets.includes(target)) {
      callback([], {} as ResizeObserver);
    }
  }
}

describe("the fire", () => {
  beforeEach(() => {
    points.length = 0;
    observers.length = 0;
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({} as CanvasRenderingContext2D);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("follows the pointer from where the canvas is after the column moves it, and reads no layout on a move", () => {
    let top = 100;
    const measure = vi.spyOn(HTMLCanvasElement.prototype, "getBoundingClientRect").mockImplementation(() => new DOMRect(10, top, 300, 300));
    const { container } = render(
      <div className="home">
        <Fire mood="calm" />
        <p>The mood</p>
      </div>,
    );
    // jsdom's events have no pageX and pageY: they are set as at no scroll.
    const move = (y: number) => {
      const event = new MouseEvent("pointermove", { clientX: 60, clientY: y });
      Object.defineProperties(event, { pageX: { value: 60 }, pageY: { value: y } });
      window.dispatchEvent(event);
    };
    move(150);
    expect(points.at(-1)).toEqual([50, 50]);

    // Something under the canvas grows, and the column centres again: the
    // canvas moves up by 40 pixels without changing its size.
    top = 60;
    const sentence = container.querySelector("p");
    if (sentence === null) {
      throw new Error("no sentence");
    }
    act(() => resized(sentence));
    move(150);
    expect(points.at(-1)).toEqual([50, 90]);

    // A move of the pointer asks for no layout.
    const before = measure.mock.calls.length;
    move(160);
    move(170);
    expect(measure.mock.calls.length).toBe(before);
  });

  it("measures again when something comes into the column", async () => {
    let top = 100;
    vi.spyOn(HTMLCanvasElement.prototype, "getBoundingClientRect").mockImplementation(() => new DOMRect(10, top, 300, 300));
    const { container } = render(
      <div className="home">
        <Fire mood="calm" />
      </div>,
    );
    top = 20;
    await act(async () => {
      container.querySelector(".home")?.append(document.createElement("p"));
      await Promise.resolve();
    });
    const event = new MouseEvent("pointermove");
    Object.defineProperties(event, { pageX: { value: 60 }, pageY: { value: 150 } });
    window.dispatchEvent(event);
    expect(points.at(-1)).toEqual([50, 130]);
  });
});
