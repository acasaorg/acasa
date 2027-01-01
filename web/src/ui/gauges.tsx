/** How full something is, without numbers: they are written beside it. */
export const MeterBar = ({ percent }: { percent: number }) => (
  <span
    aria-hidden="true"
    className="block h-1.5 overflow-hidden rounded-full bg-surface-container-highest"
  >
    <span
      className="block h-full rounded-full bg-primary"
      style={{ width: `${Number.isFinite(percent) ? Math.max(0, Math.min(100, percent)) : 0}%` }}
    />
  </span>
);

/** The last minutes as a line. */
export function MiniSparkline({ values }: { values: number[] }) {
  if (values.length < 2) return <div className="h-9" aria-hidden="true" />;
  const [width, height] = [160, 36];
  const most = Math.max(100, ...values);
  const line = values
    .map((v, i) => {
      const x = (i * width) / (values.length - 1);
      const y = height - (Math.max(0, v) / most) * (height - 6) - 3;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");
  return (
    <svg
      viewBox={`0 0 ${width} ${height}`}
      preserveAspectRatio="none"
      className="h-9 w-full"
      aria-hidden="true"
    >
      <polygon points={`0,${height} ${line} ${width},${height}`} className="fill-primary/20" />
      <polyline fill="none" strokeWidth="2" points={line} className="stroke-primary" />
    </svg>
  );
}
