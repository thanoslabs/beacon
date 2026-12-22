import { BOX, FLAME, THICK, faceShapes, faces, flameTransform, logsPath, zLetter, zzzLetters, type Mood } from "./art";

/**
 * The icon, drawn in the colour of the text around it. It is decoration:
 * whatever it sits beside says what it stands for.
 */
export function BeaconIcon({ mood = "calm", size = 24, className }: { mood?: Mood; size?: number; className?: string }) {
  const face = faceShapes(mood);
  return (
    <svg className={className} width={size} height={size} viewBox={`0 0 ${BOX} ${BOX}`} aria-hidden="true" focusable="false" data-mood={mood}>
      <g fill="none" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round">
        <path d={logsPath} strokeWidth={THICK} />
        <path d={FLAME} transform={flameTransform} strokeWidth={THICK} />
        {face.strokes !== "" && <path d={face.strokes} strokeWidth={1.8} />}
        {faces[mood].zzz && <path d={zzzLetters.map(([x, y, s]) => zLetter(x, y, s)).join("")} strokeWidth={1.2} />}
      </g>
      {face.dots.map(([cx, cy, rx, ry]) => (
        <ellipse key={`${cx} ${cy}`} cx={cx} cy={cy} rx={rx} ry={ry} fill="currentColor" />
      ))}
    </svg>
  );
}
