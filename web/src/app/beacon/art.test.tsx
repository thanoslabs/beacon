/// <reference types="node" />
import { render } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { BeaconIcon } from "./BeaconIcon";
import { drawFace, faceShapes, iconSvg, inks, moods, tabInk, type Pen } from "./art";
import { faviconPaths } from "./mood";

const publicDir = resolve(import.meta.dirname, "../../../public");

describe("the icon files", () => {
  // scripts/icons.ts writes them; run it after changing the drawing.
  it.each(moods)("of %s are the drawing as it is", (mood) => {
    expect(readFileSync(resolve(publicDir, `.${faviconPaths[mood]}`), "utf8")).toBe(iconSvg(mood, tabInk(mood)));
  });

  it("are grey when Beacon cannot see the alerts, and orange otherwise", () => {
    expect(iconSvg("unknown", tabInk("unknown"))).toContain(inks.unknown);
    expect(iconSvg("unknown", tabInk("unknown"))).not.toContain(inks.tab);
    expect(tabInk("calm")).toBe(inks.tab);
  });

  it("are line art only: no fill but the eyes and mouth, and no text", () => {
    for (const mood of moods) {
      const svg = iconSvg(mood, inks.tab);
      expect(svg).not.toContain("<text");
      expect(svg).not.toContain("<rect");
      expect(svg.match(/fill="(?!none)[^"]+"/g)?.length ?? 0).toBe(faceShapes(mood).dots.length);
    }
  });
});

describe("the faces", () => {
  it("are u u with an o asleep, two dots and a smile when calm, > o < in an incident, and neutral when unknown", () => {
    expect(faceShapes("unknown").dots.map(([, , rx]) => rx)).toEqual([1.2, 1.2]);
    expect(faceShapes("unknown").strokes).toMatch(/h4\.8$/);
    expect(faceShapes("sleep").strokes).toMatch(/q2\.4 3\.4 4\.8 0.*q2\.4 3\.4 4\.8 0/);
    expect(faceShapes("sleep").dots).toHaveLength(1);
    expect(faceShapes("calm").dots).toHaveLength(2);
    expect(faceShapes("calm").strokes).toMatch(/q2\.4 2\.2 4\.8 0$/);
    expect(faceShapes("fire").strokes).toContain("l3.6 2.6l-3.6 2.6");
    expect(faceShapes("fire").dots).toHaveLength(1);
  });

  it("are drawn on a canvas as in the icon", () => {
    const calls: string[] = [];
    const pen: Pen = {
      beginPath: () => calls.push("begin"),
      moveTo: () => calls.push("move"),
      lineTo: () => calls.push("line"),
      quadraticCurveTo: () => calls.push("curve"),
      ellipse: () => calls.push("ellipse"),
      stroke: () => calls.push("stroke"),
      fill: () => calls.push("fill"),
    };
    drawFace(pen, "fire", "eyes");
    expect(calls).toEqual(["begin", "move", "line", "line", "move", "line", "line", "stroke"]);
    calls.length = 0;
    drawFace(pen, "calm", "eyes");
    expect(calls).toEqual(["begin", "move", "ellipse", "move", "ellipse", "fill"]);
    calls.length = 0;
    drawFace(pen, "calm", "mouth");
    expect(calls).toEqual(["begin", "move", "curve", "stroke"]);
    calls.length = 0;
    drawFace(pen, "unknown", "mouth");
    expect(calls).toEqual(["begin", "move", "line", "stroke"]);
  });

  it("show in the icon of the app, which is decoration", () => {
    const { container } = render(<BeaconIcon mood="sleep" />);
    const svg = container.querySelector("svg");
    expect(svg).toHaveAttribute("aria-hidden", "true");
    expect(svg).toHaveAttribute("data-mood", "sleep");
  });
});
