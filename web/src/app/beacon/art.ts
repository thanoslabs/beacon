// The drawing of Beacon: a fire on three logs, drawn as thick lines only,
// with a face in the flame. It is the app icon, the favicon and what the
// particles of the home page are placed on, so it is written once, here, in
// the units of a 64 by 64 box.

/**
 * How Beacon feels about the alerts. Only the face changes with it, apart
 * from unknown: when the app cannot see the alerts, the fire is grey too, so
 * that nobody takes it for all quiet.
 */
export type Mood = "sleep" | "calm" | "fire" | "unknown";

export const moods: readonly Mood[] = ["sleep", "calm", "fire", "unknown"];

/** The side of the box that the drawing is in. */
export const BOX = 64;

/** The thickness of every line: the flame's outline and each log. */
export const THICK = 3.4;

/** Where the flame stands: the bottom of its outline. */
export const BASE = 40;

/** How tall the flame is drawn, as a part of its full height. */
export const FLAME_SCALE = 0.85;

/** The outline of the flame, before FLAME_SCALE. */
export const FLAME = "M30 3C34 9 40 13 40 20C42 17 44 15 45 12C49 18 52 24 52 29C52 36 45 40 32 40C19 40 12 36 12 29C12 24 15 19 18 15C19 19 21 21 23 22C22 14 26 9 30 3Z";

/** One line per log: where it starts, its height, and where it ends. */
export const LOGS: readonly (readonly [x1: number, y: number, x2: number])[] = [
  [11, 43.8, 53],
  [15.5, 49.6, 48.5],
  [10, 55.4, 54],
];

/** How far each eye is from the middle. */
export const EYE_DX = 8.6;

/** The middle of the face, across. */
export const FACE_X = 32;

/** The height of the eyes, which follows the flame's height. */
export const FACE_Y = BASE - 9 * FLAME_SCALE - 0.5;

/** The top of the flame, where sparks leave it. */
export const FLAME_TOP = BASE - 37 * FLAME_SCALE;

/** The flame is narrowed a little less than it is shortened. */
export const FLAME_SCALE_X = 0.92 + 0.08 * FLAME_SCALE;

export interface Face {
  /** Closed is "u u", round is two dots, squeezed is "> <", dot two small dots. */
  eyes: "closed" | "round" | "squeezed" | "dot";
  /** A small round "o", a smile, or a flat line. */
  mouth: "o" | "smile" | "flat";
  /** Whether a "zzz" drifts up beside the flame. */
  zzz: boolean;
  /** Whether the eyes blink now and then. */
  blinks: boolean;
}

export const faces: Readonly<Record<Mood, Face>> = {
  sleep: { eyes: "closed", mouth: "o", zzz: true, blinks: false },
  calm: { eyes: "round", mouth: "smile", zzz: false, blinks: true },
  fire: { eyes: "squeezed", mouth: "o", zzz: false, blinks: false },
  unknown: { eyes: "dot", mouth: "flat", zzz: false, blinks: false },
};

/** The radius of round eyes, and of the small dots of a neutral face. */
const EYE_R = 1.8;
const DOT_R = 1.2;

/** The transform of the flame, as SVG writes it. */
export const flameTransform = `translate(32 ${BASE}) scale(${round(FLAME_SCALE_X)} ${FLAME_SCALE}) translate(-32 -${BASE})`;

/** The path of the logs, as SVG writes it. */
export const logsPath = LOGS.map(([x1, y, x2]) => `M${x1} ${y}H${x2}`).join("");

const mouthY = FACE_Y + 3.2;

/** The parts of a face, as SVG paths and shapes, in the units of the box. */
export interface FaceShapes {
  /** Lines, drawn with a stroke. */
  strokes: string;
  /** Round eyes and an "o" mouth, filled: each is cx, cy, rx, ry. */
  dots: readonly (readonly [number, number, number, number])[];
}

export function faceShapes(mood: Mood): FaceShapes {
  const face = faces[mood];
  const strokes: string[] = [];
  const dots: [number, number, number, number][] = [];
  const left = FACE_X - EYE_DX;
  const right = FACE_X + EYE_DX;
  switch (face.eyes) {
    case "closed":
      for (const x of [left, right]) {
        strokes.push(`M${round(x - 2.4)} ${round(FACE_Y - 1)}q2.4 3.4 4.8 0`);
      }
      break;
    case "squeezed":
      strokes.push(`M${round(left - 2)} ${round(FACE_Y - 2.6)}l3.6 2.6l-3.6 2.6`, `M${round(right + 2)} ${round(FACE_Y - 2.6)}l-3.6 2.6l3.6 2.6`);
      break;
    case "round":
    case "dot": {
      const r = face.eyes === "round" ? EYE_R : DOT_R;
      dots.push([left, FACE_Y, r, r], [right, FACE_Y, r, r]);
      break;
    }
  }
  switch (face.mouth) {
    case "smile":
      strokes.push(`M29.6 ${round(mouthY)}q2.4 2.2 4.8 0`);
      break;
    case "flat":
      strokes.push(`M29.6 ${round(mouthY + 0.6)}h4.8`);
      break;
    case "o":
      dots.push([FACE_X, mouthY + 0.4, 1.8, 2.1]);
      break;
  }
  return { strokes: strokes.join(""), dots };
}

/** Where the letters of a "zzz" stand in the icon: x, y and size. */
export const zzzLetters: readonly (readonly [number, number, number])[] = [
  [44, 15, 7],
  [49, 10, 5.5],
  [53, 6.5, 4.5],
];

/**
 * A drawing that traces paths. A CanvasRenderingContext2D is one; so is a
 * Path2D, apart from the strokes.
 */
export interface Pen {
  beginPath(): void;
  moveTo(x: number, y: number): void;
  lineTo(x: number, y: number): void;
  quadraticCurveTo(cpx: number, cpy: number, x: number, y: number): void;
  ellipse(x: number, y: number, rx: number, ry: number, rotation: number, start: number, end: number): void;
  stroke(): void;
  fill(): void;
}

/** Draws one part of the face in the units of the box, as the icon has it. */
export function drawFace(pen: Pen, mood: Mood, part: "eyes" | "mouth"): void {
  const face = faces[mood];
  pen.beginPath();
  if (part === "eyes") {
    for (const side of [-1, 1]) {
      const x = FACE_X + side * EYE_DX;
      switch (face.eyes) {
        case "closed":
          pen.moveTo(x - 2.4, FACE_Y - 1);
          pen.quadraticCurveTo(x, FACE_Y + 2.4, x + 2.4, FACE_Y - 1);
          break;
        case "squeezed": {
          // The point of each ">" and "<" faces the middle.
          const outer = x + side * 2;
          pen.moveTo(outer, FACE_Y - 2.6);
          pen.lineTo(x - side * 1.6, FACE_Y);
          pen.lineTo(outer, FACE_Y + 2.6);
          break;
        }
        case "round":
        case "dot": {
          const r = face.eyes === "round" ? EYE_R : DOT_R;
          pen.moveTo(x + r, FACE_Y);
          pen.ellipse(x, FACE_Y, r, r, 0, 0, Math.PI * 2);
          break;
        }
      }
    }
    if (face.eyes === "round" || face.eyes === "dot") {
      pen.fill();
    } else {
      pen.stroke();
    }
    return;
  }
  switch (face.mouth) {
    case "o":
      pen.moveTo(FACE_X + 1.8, mouthY + 0.4);
      pen.ellipse(FACE_X, mouthY + 0.4, 1.8, 2.1, 0, 0, Math.PI * 2);
      pen.fill();
      break;
    case "smile":
      pen.moveTo(29.6, mouthY);
      pen.quadraticCurveTo(32, mouthY + 2.2, 34.4, mouthY);
      pen.stroke();
      break;
    case "flat":
      pen.moveTo(29.6, mouthY + 0.6);
      pen.lineTo(34.4, mouthY + 0.6);
      pen.stroke();
      break;
  }
}

/** The colours of the icon. */
export const inks = {
  /** On a light background. */
  light: "#c2541a",
  /** On a dark background. */
  dark: "#ff9a3c",
  /** In a browser tab, which may be either. */
  tab: "#e8691f",
  /** In a browser tab, when the app cannot see the alerts. */
  unknown: "#8a8580",
} as const;

/** The ink of the favicon of a mood. */
export function tabInk(mood: Mood): string {
  return mood === "unknown" ? inks.unknown : inks.tab;
}

/**
 * The icon as an SVG document: the favicons are these, written to files by
 * scripts/icons.ts and kept equal by a test. background, when given, fills a
 * rounded square behind the lines, as an icon on a home screen needs.
 */
export function iconSvg(mood: Mood, ink: string, background?: string): string {
  const face = faceShapes(mood);
  const line = `fill="none" stroke="${ink}" stroke-width="${THICK}" stroke-linecap="round" stroke-linejoin="round"`;
  const parts = [
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${BOX} ${BOX}">`,
    background === undefined ? "" : `<rect width="${BOX}" height="${BOX}" rx="14" fill="${background}"/>`,
    `<path d="${logsPath}" ${line}/>`,
    `<path d="${FLAME}" transform="${flameTransform}" ${line}/>`,
    face.strokes === "" ? "" : `<path d="${face.strokes}" fill="none" stroke="${ink}" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>`,
    ...face.dots.map(([cx, cy, rx, ry]) => `<ellipse cx="${round(cx)}" cy="${round(cy)}" rx="${rx}" ry="${ry}" fill="${ink}"/>`),
    faces[mood].zzz ? zzzPaths(ink) : "",
    "</svg>",
  ];
  return parts.join("") + "\n";
}

/**
 * The "zzz" of the icon as lines rather than text, so that it looks the same
 * whatever fonts the device has.
 */
function zzzPaths(ink: string): string {
  const d = zzzLetters.map(([x, y, size]) => zLetter(x, y, size)).join("");
  return `<path d="${d}" fill="none" stroke="${ink}" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round"/>`;
}

/** A "z" whose baseline starts at x, y, size tall. */
export function zLetter(x: number, y: number, size: number): string {
  const w = round(size * 0.62);
  const h = round(size * 0.62);
  return `M${x} ${round(y - h)}h${w}l-${w} ${h}h${w}`;
}

function round(n: number): number {
  return Math.round(n * 1000) / 1000;
}
