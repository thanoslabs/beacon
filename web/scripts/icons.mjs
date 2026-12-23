// Writes the icon files of public/ from the drawing in src/app/beacon/art.ts:
// an SVG favicon for each mood, PNG favicons for browsers that take no SVG,
// and the icon of a home screen. Run it after changing the drawing:
//
//   node scripts/icons.mjs
//
// The PNGs are drawn by the Chromium of Playwright (npx playwright install
// chromium). A test keeps the SVGs equal to the drawing.
import { writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { chromium } from "@playwright/test";
import { iconSvg, inks, moods, tabInk } from "../src/app/beacon/art.ts";

const publicDir = resolve(import.meta.dirname, "../public");
const files = { sleep: "icons/beacon-sleep.svg", calm: "favicon.svg", fire: "icons/beacon-fire.svg", unknown: "icons/beacon-unknown.svg" };

for (const mood of moods) {
  writeFileSync(resolve(publicDir, files[mood]), iconSvg(mood, tabInk(mood)));
}

const pngs = [
  { file: "favicon-16.png", size: 16, svg: iconSvg("calm", inks.tab) },
  { file: "favicon-32.png", size: 32, svg: iconSvg("calm", inks.tab) },
  // A home screen puts its own corners on the icon, and shows no transparency.
  { file: "apple-touch-icon.png", size: 180, svg: iconSvg("calm", inks.dark, "#14110d") },
];
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  for (const { file, size, svg } of pngs) {
    await page.setViewportSize({ width: size, height: size });
    const sized = svg.replace("<svg ", `<svg width="${size}" height="${size}" `);
    await page.setContent(`<!doctype html><html><body style="margin:0;background:transparent">${sized}</body></html>`);
    await page.screenshot({ path: resolve(publicDir, file), omitBackground: true, clip: { x: 0, y: 0, width: size, height: size } });
  }
} finally {
  await browser.close();
}
