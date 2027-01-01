/** A round shape with soft bumps. The more of them, the calmer it looks. */
function outline(bumps: number, depth: number): string {
  const points = Array.from({ length: 180 }, (_, i) => {
    const turn = (i / 180) * 2 * Math.PI;
    const far = 46 * (1 - depth + depth * Math.cos(bumps * turn));
    return `${(50 + far * Math.sin(turn)).toFixed(1)} ${(50 - far * Math.cos(turn)).toFixed(1)}`;
  });
  return `M${points.join("L")}Z`;
}

const outlines = [outline(8, 0.05), outline(4, 0.09), outline(12, 0.035), outline(6, 0.07)];

/** Decoration behind an icon. It never moves. */
export const Shape = ({ kind, className }: { kind: number; className: string }) => (
  <svg viewBox="0 0 100 100" aria-hidden="true" className={className} fill="currentColor">
    <path d={outlines[kind % outlines.length]} />
  </svg>
);
