import { describe, expect, it } from "vitest";
import { THICK } from "../../app/beacon/art";
import {
  COLOURS,
  FRAME,
  Part,
  STOKES,
  blinking,
  gaze,
  palette,
  particlesFor,
  sample,
  sceneFor,
  settle,
  sparksOf,
  step,
  stepSparks,
  type Points,
} from "./particles";

/** The same numbers every time. */
function seeded(seed = 1): () => number {
  let s = seed;
  return () => {
    s = (s * 16807) % 2147483647;
    return (s - 1) / 2147483646;
  };
}

/** A mask of width by height with the given pixels opaque. */
function mask(width: number, height: number, opaque: [number, number][]): Uint8ClampedArray {
  const data = new Uint8ClampedArray(width * height * 4);
  for (const [x, y] of opaque) {
    data[(y * width + x) * 4 + 3] = 255;
  }
  return data;
}

const scene = sceneFor(600, 360);

function points(over: Partial<Points> = {}): Points {
  return { [Part.Flame]: [], [Part.Log]: [], [Part.Eye]: [], [Part.Mouth]: [], ...over };
}

describe("the scene", () => {
  it("fits the drawing to the height, centred, and pushes within a line's thickness", () => {
    expect(scene.scale).toBeCloseTo(360 / 62);
    expect(scene.faceX).toBeCloseTo(300);
    expect(scene.reach).toBeCloseTo(THICK * scene.scale);
    expect(scene.flameTop).toBeLessThan(scene.faceY);
    expect(scene.faceY).toBeLessThan(scene.flameBase);
  });
});

describe("sampling", () => {
  it("takes the opaque pixels on the grid of the step, row by row", () => {
    const random = () => 0;
    expect(sample(mask(6, 4, [[0, 0], [3, 0], [3, 3], [1, 1]]), 6, 4, 3, random)).toEqual([0, 0, 3, 0, 3, 3]);
  });

  it("refuses a size that is not whole pixels, which would shear every row", () => {
    expect(() => sample(new Uint8ClampedArray(400), 10.5, 10, 2, Math.random)).toThrow(/cannot be sampled/);
    expect(() => sample(new Uint8ClampedArray(10), 10, 10, 2, Math.random)).toThrow(/cannot be sampled/);
  });
});

describe("particles", () => {
  it("are ordered by colour, and start scattered unless they were there before", () => {
    const random = seeded();
    const p = particlesFor(points({ [Part.Flame]: [300, 200, 300, 60], [Part.Log]: [100, 300], [Part.Eye]: [290, 180] }), scene, random);
    expect(p.count).toBe(4);
    expect([...p.colour]).toEqual([...p.colour].sort((a, b) => a - b));
    expect(Math.max(...p.colour)).toBeLessThan(COLOURS);
    // The flame's foot is drawn darker than its tip, which comes first.
    expect(p.part[0]).toBe(Part.Flame);
    expect(p.homeY[0]).toBe(200);

    const again = particlesFor(points({ [Part.Flame]: [300, 200, 300, 60], [Part.Log]: [100, 300], [Part.Eye]: [290, 180] }), scene, random, p);
    expect([...again.x]).toEqual([...p.x]);
  });

  it("settle at home, still, for reduced motion", () => {
    const p = particlesFor(points({ [Part.Log]: [100, 300, 120, 300] }), scene, seeded());
    settle(p);
    expect([...p.x]).toEqual([100, 120]);
    expect([...p.y]).toEqual([300, 300]);
    expect([...p.vx, ...p.vy].every((v) => v === 0)).toBe(true);
  });

  it("are pushed away by the pointer within a line's thickness, and not beyond", () => {
    const p = particlesFor(points({ [Part.Log]: [100, 300, 200, 300] }), scene, seeded());
    settle(p);
    const near = { x: 100 + scene.reach / 2, y: 300, present: true };
    step(p, scene, 0, near, 0, "calm");
    // The near one moves away from the pointer, to the left.
    expect(p.x[0]).toBeLessThan(100);
    // The far one, beyond the reach, stays home.
    expect(p.x[1]).toBe(200);
    expect(p.y[1]).toBe(300);
  });

  it("return home once the pointer has gone", () => {
    const p = particlesFor(points({ [Part.Log]: [100, 300] }), scene, seeded());
    for (let i = 0; i < 600; i++) {
      step(p, scene, i * FRAME, { x: 0, y: 0, present: false }, 0, "calm");
    }
    expect(p.x[0]).toBeCloseTo(100, 1);
    expect(p.y[0]).toBeCloseTo(300, 1);
  });

  it("of the flame flicker most at the tip, and rise when stoked", () => {
    const tip = scene.flameTop + 2;
    const foot = scene.flameBase - 1;
    const p = particlesFor(points({ [Part.Flame]: [300, tip, 300, foot] }), scene, seeded());
    // The foot is darker, so it comes first.
    const [f, t] = p.homeY[0] === tip ? [1, 0] : [0, 1];
    const sway = (stoke: number) => {
      settle(p);
      let most = { tip: 0, foot: 0 };
      for (let i = 0; i < 240; i++) {
        step(p, scene, i * FRAME, { x: 0, y: 0, present: false }, stoke, "calm");
        most = { tip: Math.max(most.tip, Math.abs((p.x[t] ?? 0) - 300)), foot: Math.max(most.foot, Math.abs((p.x[f] ?? 0) - 300)) };
      }
      return most;
    };
    const calm = sway(0);
    expect(calm.tip).toBeGreaterThan(calm.foot * 5);
    expect(sway(1).tip).toBeGreaterThan(calm.tip);
    settle(p);
    step(p, scene, 0, { x: 0, y: 0, present: false }, 1, "calm");
    expect(p.y[t]).toBeLessThan(tip);
  });
});

describe("the face", () => {
  it("looks towards the pointer, within bounds, and ahead without one", () => {
    expect(gaze({ x: 0, y: 0, present: false }, scene)).toEqual({ x: 0, y: 0 });
    expect(gaze({ x: scene.faceX + 1000, y: scene.faceY - 1000, present: true }, scene)).toEqual({ x: 6, y: -4 });
    expect(gaze({ x: scene.faceX + 40, y: scene.faceY, present: true }, scene)).toEqual({ x: 1, y: 0 });
  });

  it("blinks only when its eyes are open", () => {
    expect(blinking("calm", 0.05)).toBe(true);
    expect(blinking("calm", 1)).toBe(false);
    expect(blinking("calm", 4.35)).toBe(true);
    expect(blinking("sleep", 0.05)).toBe(false);
    expect(blinking("fire", 0.05)).toBe(false);
  });

  it("closes its eyes for a blink", () => {
    const p = particlesFor(points({ [Part.Eye]: [scene.faceX, scene.faceY - 10] }), scene, seeded());
    settle(p);
    step(p, scene, 0.05, { x: 0, y: 0, present: false }, 0, "calm");
    expect(p.y[0]).toBeGreaterThan(scene.faceY - 10);
  });
});

describe("sparks", () => {
  it("come from a fixed pool, rise and fade", () => {
    const s = sparksOf(8);
    const random = seeded(7);
    for (let i = 0; i < 200; i++) {
      stepSparks(s, scene, i * FRAME, 1, "fire", random);
    }
    expect(s.x.length).toBe(8);
    const alive = [...s.life].filter((life) => life > 0);
    expect(alive.length).toBeGreaterThan(0);
    expect([...s.y].some((y) => y < scene.flameTop)).toBe(true);
  });

  it("come more often in an incident than in sleep", () => {
    const count = (mood: "sleep" | "fire") => {
      const s = sparksOf(512);
      const random = seeded(3);
      for (let i = 0; i < 20; i++) {
        stepSparks(s, scene, i * FRAME, 0, mood, random);
      }
      return [...s.life].filter((life) => life > 0).length;
    };
    expect(count("fire")).toBeGreaterThan(count("sleep"));
  });
});

describe("the palette", () => {
  it("has a colour for every particle at every step of stoking, made once", () => {
    const colours = palette();
    expect(colours).toHaveLength(STOKES);
    for (const row of colours) {
      expect(row).toHaveLength(COLOURS);
      for (const colour of row) {
        expect(colour).toMatch(/^rgba\(\d+,\d+,\d+,0\.\d+\)$/);
      }
    }
  });

  it("is grey when Beacon cannot see the alerts", () => {
    const greys = palette(true);
    expect(greys).toHaveLength(STOKES);
    for (const row of greys) {
      expect(row).toHaveLength(COLOURS);
      for (const colour of row) {
        const [r, g, b] = (/^rgba\((\d+),(\d+),(\d+),/.exec(colour) ?? []).slice(1);
        expect(r).toBe(g);
        expect(g).toBe(b);
      }
    }
    expect(palette()[0]?.[0]).not.toBe(greys[0]?.[0]);
  });
});
