// Draws the fire of the home page on a canvas, frame after frame. It owns
// no React state: Fire.tsx makes one, tells it the size, the mood and where
// the pointer is, and starts and stops it.
import { BASE, FLAME, FLAME_SCALE, FLAME_SCALE_X, LOGS, THICK, drawFace, faces, type Mood } from "../../app/beacon/art";
import {
  FRAME,
  Part,
  STOKES,
  at,
  palette,
  particlesFor,
  settle,
  sample,
  sceneFor,
  sizeOf,
  sparksOf,
  step,
  stepSparks,
  stokeStep,
  type Particles,
  type Pointer,
  type Points,
  type Scene,
  type Sparks,
} from "./particles";

/** The most device pixels per CSS pixel that are drawn. */
export const MAX_PIXEL_RATIO = 2;

/** At most this many frames are caught up after a pause in the page. */
const MAX_CATCH_UP = 3;

export class FireRenderer {
  private readonly canvas: HTMLCanvasElement;
  private readonly context: CanvasRenderingContext2D;
  private readonly random: () => number;
  private mood: Mood = "calm";
  private still = false;
  private scene: Scene = sceneFor(1, 1);
  private ratio = 1;
  private particles: Particles | undefined;
  private readonly sparks: Sparks = sparksOf(256);
  private readonly colours = palette();
  private readonly greys = palette(true);
  private glows: CanvasGradient[] = [];
  private zzzFont = "";
  private readonly pointer: Pointer = { x: 0, y: 0, present: false };
  private stoke = 0;
  private t = 0;
  private frame = 0;
  private last = 0;
  private lag = 0;

  constructor(canvas: HTMLCanvasElement, context: CanvasRenderingContext2D, random: () => number = Math.random) {
    this.canvas = canvas;
    this.context = context;
    this.random = random;
  }

  /**
   * Places the drawing in a canvas of this size in CSS pixels, at this many
   * device pixels each. The sizes are made whole first: the mask that the
   * particles are sampled from must have whole pixels.
   */
  resize(width: number, height: number, devicePixelRatio: number): void {
    const w = Math.max(1, Math.floor(width));
    const h = Math.max(1, Math.floor(height));
    const ratio = Math.min(MAX_PIXEL_RATIO, Math.max(1, devicePixelRatio || 1));
    if (this.particles !== undefined && w === this.scene.width && h === this.scene.height && ratio === this.ratio) {
      return;
    }
    this.ratio = ratio;
    this.canvas.width = Math.round(w * this.ratio);
    this.canvas.height = Math.round(h * this.ratio);
    this.scene = sceneFor(w, h);
    this.layout();
  }

  /** Changes the face; the flame stays as it is, but for its colour when unknown. */
  setMood(mood: Mood): void {
    if (mood === this.mood) {
      return;
    }
    this.mood = mood;
    this.layout();
  }

  /** Still draws the drawing at rest and nothing moves, for reduced motion. */
  setStill(still: boolean): void {
    this.still = still;
    if (still) {
      this.stop();
      if (this.particles !== undefined) {
        settle(this.particles);
      }
      this.sparks.life.fill(0);
      this.stoke = 0;
      this.draw();
    }
  }

  /** Where the pointer is, in the canvas's CSS pixels, or that it is away. */
  point(x: number, y: number, present: boolean): void {
    this.pointer.x = x;
    this.pointer.y = y;
    this.pointer.present = present;
  }

  /** A click: the fire flares up, and settles again. */
  stokeUp(): void {
    if (!this.still) {
      this.stoke = 1;
    }
  }

  start(): void {
    if (this.still || this.frame !== 0) {
      return;
    }
    this.last = performance.now();
    this.lag = 0;
    this.frame = requestAnimationFrame(this.tick);
  }

  stop(): void {
    if (this.frame !== 0) {
      cancelAnimationFrame(this.frame);
      this.frame = 0;
    }
  }

  get running(): boolean {
    return this.frame !== 0;
  }

  private readonly tick = (now: number): void => {
    // The physics runs at sixty steps a second whatever the display's rate.
    this.lag = Math.min(this.lag + (now - this.last) / 1000, MAX_CATCH_UP * FRAME);
    this.last = now;
    while (this.lag >= FRAME) {
      this.advance();
      this.lag -= FRAME;
    }
    this.draw();
    this.frame = requestAnimationFrame(this.tick);
  };

  private advance(): void {
    if (this.particles === undefined) {
      return;
    }
    this.t += FRAME;
    this.stoke *= 0.965;
    step(this.particles, this.scene, this.t, this.pointer, this.stoke, this.mood);
    stepSparks(this.sparks, this.scene, this.t, this.stoke, this.mood, this.random);
  }

  /** Samples the line art and the face into the particles' homes. */
  private layout(): void {
    const { width, height } = this.scene;
    const mask = document.createElement("canvas");
    mask.width = width;
    mask.height = height;
    const pen = mask.getContext("2d", { willReadFrequently: true });
    if (pen === null) {
      return;
    }
    const scene = this.scene;
    const draw = (stepSize: number, trace: () => void): number[] => {
      pen.setTransform(1, 0, 0, 1, 0, 0);
      pen.clearRect(0, 0, width, height);
      pen.translate(scene.originX, scene.originY);
      pen.scale(scene.scale, scene.scale);
      trace();
      return sample(pen.getImageData(0, 0, width, height).data, width, height, stepSize, this.random);
    };
    const points: Points = {
      [Part.Flame]: draw(3, () => {
        pen.translate(32, BASE);
        pen.scale(FLAME_SCALE_X, FLAME_SCALE);
        pen.translate(-32, -BASE);
        pen.lineWidth = THICK;
        pen.lineJoin = "round";
        pen.stroke(new Path2D(FLAME));
      }),
      [Part.Log]: draw(3, () => {
        pen.lineWidth = THICK;
        pen.lineCap = "round";
        pen.beginPath();
        for (const [x1, y, x2] of LOGS) {
          pen.moveTo(x1, y);
          pen.lineTo(x2, y);
        }
        pen.stroke();
      }),
      [Part.Eye]: draw(2, () => {
        this.facePen(pen);
        drawFace(pen, this.mood, "eyes");
      }),
      [Part.Mouth]: draw(2, () => {
        this.facePen(pen);
        drawFace(pen, this.mood, "mouth");
      }),
    };
    this.particles = particlesFor(points, scene, this.random, this.particles);
    this.glows = [];
    // The glow fades out before the nearest edge, so the canvas has none.
    const edge = Math.max(11, Math.min(scene.faceX, scene.width - scene.faceX, scene.faceY, scene.height - scene.faceY));
    for (let k = 0; k < STOKES; k++) {
      const stoke = k / (STOKES - 1);
      const glow = this.context.createRadialGradient(scene.faceX, scene.faceY, 10, scene.faceX, scene.faceY, Math.min(edge, 240 + stoke * 90));
      if (this.mood === "unknown") {
        glow.addColorStop(0, `rgba(150,150,150,${0.1 + stoke * 0.1})`);
        glow.addColorStop(1, "rgba(150,150,150,0)");
      } else {
        glow.addColorStop(0, `rgba(255,130,40,${0.18 + stoke * 0.18 + (this.mood === "fire" ? 0.1 : 0)})`);
        glow.addColorStop(1, "rgba(255,120,30,0)");
      }
      this.glows.push(glow);
    }
    this.zzzFont = `700 ${Math.round(scene.scale * 2.2)}px ui-monospace, monospace`;
    if (this.still) {
      settle(this.particles);
      this.draw();
    }
  }

  private facePen(pen: CanvasRenderingContext2D): void {
    pen.lineWidth = 1.7;
    pen.lineCap = "round";
    pen.lineJoin = "round";
  }

  /** Draws the frame as things are. */
  draw(): void {
    const c = this.context;
    const p = this.particles;
    const { width, height, scale, faceX, faceY } = this.scene;
    c.setTransform(this.ratio, 0, 0, this.ratio, 0, 0);
    c.globalCompositeOperation = "source-over";
    c.globalAlpha = 1;
    c.clearRect(0, 0, width, height);
    const k = stokeStep(this.stoke);
    const glow = this.glows[k];
    if (glow !== undefined) {
      c.fillStyle = glow;
      c.fillRect(0, 0, width, height);
    }
    if (p === undefined) {
      return;
    }
    c.globalCompositeOperation = "lighter";
    const grey = this.mood === "unknown";
    const colours = (grey ? this.greys : this.colours)[k] ?? [];
    let current = -1;
    for (let i = 0; i < p.count; i++) {
      const colour = at(p.colour, i);
      if (colour !== current) {
        c.fillStyle = colours[colour] ?? "#fff";
        current = colour;
      }
      const size = sizeOf(at(p.part, i) as Part, at(p.shade, i));
      c.fillRect(at(p.x, i), at(p.y, i), size, size);
    }
    const s = this.sparks;
    c.fillStyle = grey ? "rgb(170,170,170)" : "rgb(255,200,120)";
    for (let i = 0; i < s.capacity; i++) {
      const life = at(s.life, i);
      if (life > 0) {
        c.globalAlpha = life;
        c.fillRect(at(s.x, i), at(s.y, i), 1.6, 1.6);
      }
    }
    c.globalAlpha = 1;
    c.globalCompositeOperation = "source-over";
    if (faces[this.mood].zzz) {
      c.fillStyle = "rgba(255,210,122,0.9)";
      c.font = this.zzzFont;
      for (let i = 0; i < 3; i++) {
        // At rest, the letters stand where the icon has them.
        const along = this.still ? (i + 0.5) / 3 : (this.t * 0.35 + i / 3) % 1;
        c.globalAlpha = this.still ? 0.9 : Math.sin(along * Math.PI);
        c.fillText("z", faceX + scale * 9 + along * scale * 10, faceY - scale * 6 - along * scale * 12);
      }
      c.globalAlpha = 1;
    }
  }
}
