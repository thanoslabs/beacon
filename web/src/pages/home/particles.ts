// The particles of the fire on the home page: where they belong, how they
// move, and how they are drawn. Nothing here touches the page; Fire.tsx
// owns the canvas and calls these. Each frame works on typed arrays that
// are made once per layout, so that a frame allocates nothing.
import { BASE, BOX, FACE_X, FACE_Y, FLAME_TOP, THICK, faces, type Mood } from "../../app/beacon/art";

/** What a particle belongs to, which decides how it moves and its colour. */
export const Part = { Flame: 0, Log: 1, Eye: 2, Mouth: 3 } as const;
export type Part = (typeof Part)[keyof typeof Part];

/** An element of a typed array; the index is always in range here. */
function at(array: Float32Array | Uint8Array | Uint8ClampedArray, i: number): number {
  return array[i] ?? 0;
}

/** Where the drawing sits in a canvas of some size, in CSS pixels. */
export interface Scene {
  width: number;
  height: number;
  /** CSS pixels per unit of the drawing's box. */
  scale: number;
  /** Where the box's origin is. */
  originX: number;
  originY: number;
  /** The middle of the face, the foot and the top of the flame. */
  faceX: number;
  faceY: number;
  flameBase: number;
  flameTop: number;
  /** How near the pointer pushes particles away: the thickness of a line. */
  reach: number;
}

/** The drawing is 62 units tall in the canvas, centred across. */
export function sceneFor(width: number, height: number): Scene {
  const scale = height / 62;
  const originX = width / 2 - (BOX / 2) * scale;
  const originY = -scale;
  return {
    width,
    height,
    scale,
    originX,
    originY,
    faceX: originX + FACE_X * scale,
    faceY: originY + FACE_Y * scale,
    flameBase: originY + BASE * scale,
    flameTop: originY + FLAME_TOP * scale,
    reach: THICK * scale,
  };
}

/**
 * The points of a mask where it is opaque enough, every step pixels, each
 * moved by up to 1.5 pixels so that the grid does not show. alpha is the
 * data of an ImageData of width by height, whose sizes are whole pixels: a
 * fractional width would shear every row.
 */
export function sample(alpha: Uint8ClampedArray, width: number, height: number, step: number, random: () => number, threshold = 90): number[] {
  if (!Number.isInteger(width) || !Number.isInteger(height) || alpha.length < width * height * 4) {
    throw new Error(`a mask of ${width} by ${height} pixels cannot be sampled from ${alpha.length} bytes`);
  }
  const out: number[] = [];
  for (let y = 0; y < height; y += step) {
    for (let x = 0; x < width; x += step) {
      if (at(alpha, (y * width + x) * 4 + 3) > threshold) {
        out.push(x + random() * 1.5, y + random() * 1.5);
      }
    }
  }
  return out;
}

/** The particles, as parallel arrays. */
export interface Particles {
  count: number;
  part: Uint8Array;
  /** Where each belongs, and where it is. */
  homeX: Float32Array;
  homeY: Float32Array;
  x: Float32Array;
  y: Float32Array;
  vx: Float32Array;
  vy: Float32Array;
  /** A fixed random number per particle: its size and its shade. */
  shade: Float32Array;
  /** Which colour of the palette it is drawn in. */
  colour: Uint8Array;
}

/** The points of each part, as x, y pairs. */
export type Points = Record<Part, readonly number[]>;

/**
 * Makes the particles for the points. A particle that existed before keeps
 * where it was, so that a new layout flows into place; a new one starts
 * scattered around its home. The particles are ordered by colour, so that a
 * frame changes the fill style as seldom as it can.
 */
export function particlesFor(points: Points, scene: Scene, random: () => number, before?: Particles): Particles {
  const parts = [Part.Flame, Part.Log, Part.Eye, Part.Mouth] as const;
  const count = parts.reduce<number>((n, part) => n + points[part].length / 2, 0);
  const order: { part: Part; x: number; y: number; shade: number; colour: number }[] = [];
  for (const part of parts) {
    const list = points[part];
    for (let i = 0; i + 1 < list.length; i += 2) {
      const shade = random();
      const x = list[i] ?? 0;
      const y = list[i + 1] ?? 0;
      order.push({ part, x, y, shade, colour: colourOf(part, y, shade, scene) });
    }
  }
  order.sort((a, b) => a.colour - b.colour);
  const p: Particles = {
    count,
    part: new Uint8Array(count),
    homeX: new Float32Array(count),
    homeY: new Float32Array(count),
    x: new Float32Array(count),
    y: new Float32Array(count),
    vx: new Float32Array(count),
    vy: new Float32Array(count),
    shade: new Float32Array(count),
    colour: new Uint8Array(count),
  };
  order.forEach((o, i) => {
    p.part[i] = o.part;
    p.homeX[i] = o.x;
    p.homeY[i] = o.y;
    p.shade[i] = o.shade;
    p.colour[i] = o.colour;
    if (before !== undefined && i < before.count) {
      p.x[i] = at(before.x, i);
      p.y[i] = at(before.y, i);
    } else {
      p.x[i] = o.x + (random() - 0.5) * 300;
      p.y[i] = o.y + (random() - 0.5) * 300;
    }
  });
  return p;
}

/** Puts every particle at home, still: the drawing as it is at rest. */
export function settle(p: Particles): void {
  p.x.set(p.homeX);
  p.y.set(p.homeY);
  p.vx.fill(0);
  p.vy.fill(0);
}

/** How high a point is in the flame: 0 at its foot, 1 at its top. */
export function lift(y: number, scene: Scene): number {
  return Math.max(0, Math.min(1, (scene.flameBase - y) / (scene.flameBase - scene.flameTop)));
}

/** Where the pointer is, in the canvas's CSS pixels, when it is near. */
export interface Pointer {
  x: number;
  y: number;
  present: boolean;
}

/** One frame is a sixtieth of a second. */
export const FRAME = 1 / 60;

/** How long a blink lasts, and how often one comes, in seconds. */
export const BLINK = { every: 4.3, lasts: 0.14 } as const;

/** Whether the eyes are shut for a blink at time t. */
export function blinking(mood: Mood, t: number): boolean {
  return faces[mood].blinks && t % BLINK.every < BLINK.lasts;
}

/**
 * How far the eyes look towards the pointer, in CSS pixels, written into
 * out, which a frame reuses.
 */
export function gaze(pointer: Pointer, scene: Scene, out: { x: number; y: number } = { x: 0, y: 0 }): { x: number; y: number } {
  out.x = pointer.present ? Math.max(-6, Math.min(6, (pointer.x - scene.faceX) / 40)) : 0;
  out.y = pointer.present ? Math.max(-4, Math.min(4, (pointer.y - scene.faceY) / 50)) : 0;
  return out;
}

const look = { x: 0, y: 0 };

/**
 * Moves every particle one frame: the flame sways most at its tips and rises
 * when stoked, the eyes look at the pointer and blink, and anything within a
 * line's thickness of the pointer is pushed away. Each particle is pulled
 * home on a spring.
 */
export function step(p: Particles, scene: Scene, t: number, pointer: Pointer, stoke: number, mood: Mood): void {
  const wobble = mood === "fire" ? 1.3 : 1;
  gaze(pointer, scene, look);
  const shut = blinking(mood, t);
  const reach = scene.reach;
  const reach2 = reach * reach;
  for (let i = 0; i < p.count; i++) {
    const part = at(p.part, i);
    const homeX = at(p.homeX, i);
    const homeY = at(p.homeY, i);
    let x = at(p.x, i);
    let y = at(p.y, i);
    let vx = at(p.vx, i);
    let vy = at(p.vy, i);
    let tx = homeX;
    let ty = homeY;
    if (part === Part.Eye || part === Part.Mouth) {
      tx += look.x;
      ty += look.y;
      if (shut && part === Part.Eye) {
        ty = scene.faceY + look.y + (homeY - scene.faceY) * 0.15;
      }
    } else if (part === Part.Flame) {
      const h = lift(homeY, scene);
      tx += Math.sin(t * 3 + homeY * 0.04) * (h * h * 9) * wobble * (1 + stoke);
      ty += Math.sin(t * 4.2 + homeX * 0.04) * h * 3 * wobble - stoke * 22 * h;
    }
    if (pointer.present) {
      const dx = x - pointer.x;
      const dy = y - pointer.y;
      const d2 = dx * dx + dy * dy;
      if (d2 < reach2 && d2 > 0) {
        const d = Math.sqrt(d2);
        const force = (1 - d / reach) * (part === Part.Flame ? 3 : 1.3);
        vx += (dx / d) * force;
        vy += (dy / d) * force - (part === Part.Flame ? 0.5 : 0);
      }
    }
    vx = (vx + (tx - x) * 0.04) * 0.85;
    vy = (vy + (ty - y) * 0.04) * 0.85;
    x += vx;
    y += vy;
    p.vx[i] = vx;
    p.vy[i] = vy;
    p.x[i] = x;
    p.y[i] = y;
  }
}

/** Sparks: a fixed pool of x, y, vx, vy and life, reused forever. */
export interface Sparks {
  capacity: number;
  x: Float32Array;
  y: Float32Array;
  vx: Float32Array;
  vy: Float32Array;
  life: Float32Array;
}

export function sparksOf(capacity: number): Sparks {
  return {
    capacity,
    x: new Float32Array(capacity),
    y: new Float32Array(capacity),
    vx: new Float32Array(capacity),
    vy: new Float32Array(capacity),
    life: new Float32Array(capacity),
  };
}

/** How likely a spark is to leave the flame, each try, by mood. */
export const sparkRate: Readonly<Record<Mood, number>> = { sleep: 0.15, calm: 0.4, fire: 0.7, unknown: 0.08 };

/** Starts new sparks at the top of the flame and moves the others up. */
export function stepSparks(s: Sparks, scene: Scene, t: number, stoke: number, mood: Mood, random: () => number): void {
  const tries = 2 + stoke * 10;
  let free = 0;
  for (let n = 0; n < tries; n++) {
    if (random() >= sparkRate[mood]) {
      continue;
    }
    while (free < s.capacity && at(s.life, free) > 0) {
      free++;
    }
    if (free === s.capacity) {
      break;
    }
    s.x[free] = scene.faceX + (random() - 0.5) * scene.scale * 16;
    s.y[free] = scene.flameTop + scene.scale * 4;
    s.vy[free] = -0.8 - random() * 1.8;
    s.vx[free] = (random() - 0.5) * 0.6;
    s.life[free] = 1;
  }
  for (let i = 0; i < s.capacity; i++) {
    const life = at(s.life, i);
    if (life <= 0) {
      continue;
    }
    const y = at(s.y, i);
    s.x[i] = at(s.x, i) + at(s.vx, i) + Math.sin(t * 5 + y * 0.05) * 0.4;
    s.y[i] = y + at(s.vy, i);
    s.life[i] = life - 0.012;
  }
}

// The palette. A colour is an index into it, worked out once per particle:
// flames by their height and shade, logs and the face by their shade. The
// strokes of the fire add a little yellow to the flames, in a few steps.

/** How many heights of flame, shades and steps of stoking have a colour. */
export const HEIGHTS = 12;
export const SHADES = 4;
export const STOKES = 4;

const flameColours = HEIGHTS;
const logColours = SHADES;
const faceColours = SHADES;
/** The number of colours a particle can have. */
export { at };
export const COLOURS = flameColours + logColours + faceColours;

export function colourOf(part: Part, homeY: number, shade: number, scene: Scene): number {
  const s = Math.min(SHADES - 1, Math.floor(shade * SHADES));
  switch (part) {
    case Part.Flame:
      return Math.min(HEIGHTS - 1, Math.floor(lift(homeY, scene) * HEIGHTS));
    case Part.Log:
      return flameColours + s;
    default:
      return flameColours + logColours + s;
  }
}

/**
 * The fill styles, by step of stoking and colour. Made once. grey is the
 * fire of a Beacon that cannot see the alerts: the same light, without its
 * colour, so that nobody takes it for a fire that burns as it should.
 */
export function palette(grey = false): string[][] {
  const style = (r: number, g: number, b: number, a: number) => {
    if (grey) {
      const l = Math.round((0.3 * r + 0.59 * g + 0.11 * b) * 0.72);
      return `rgba(${l},${l},${l},${a})`;
    }
    return `rgba(${Math.round(r)},${Math.round(g)},${Math.round(b)},${a})`;
  };
  const out: string[][] = [];
  for (let k = 0; k < STOKES; k++) {
    const stoke = k / (STOKES - 1);
    const row: string[] = [];
    for (let h = 0; h < HEIGHTS; h++) {
      const height = (h + 0.5) / HEIGHTS;
      row.push(style(255, 70 + 150 * height + stoke * 30, 25 + 90 * height * height, 0.95));
    }
    for (let s = 0; s < SHADES; s++) {
      const shade = (s + 0.5) / SHADES;
      row.push(style(205 + shade * 40, 135 + shade * 30, 70, 0.9));
    }
    for (let s = 0; s < SHADES; s++) {
      const shade = (s + 0.5) / SHADES;
      row.push(style(255, 236 + shade * 19, 200 + shade * 40, 0.95));
    }
    out.push(row);
  }
  return out;
}

/** Which row of the palette a strength of stoking uses. */
export function stokeStep(stoke: number): number {
  return Math.max(0, Math.min(STOKES - 1, Math.round(stoke * (STOKES - 1))));
}

/** The size of a particle's square, in CSS pixels. */
export function sizeOf(part: Part, shade: number): number {
  return part === Part.Eye || part === Part.Mouth ? 1.8 : 1.5 + shade * 0.8;
}
