"use client";

// A hand-written SVG line chart (no chart library, like plantie's TrendChart). One metric
// per chart: the line is the bucket average, the band behind it the bucket's min–max.
// Buckets without readings are simply missing in the API answer; the line breaks there
// instead of pretending the value was constant.

export interface ChartPoint {
  t: number; // bucket start, ms
  avg: number;
  min: number;
  max: number;
}

const W = 320;
const H = 86;
const PAD_TOP = 8;
const PAD_BOTTOM = 14;

export function LineChart({
  points,
  from,
  to,
  bucketMs,
  color,
  format,
  band,
  xLabels,
}: {
  points: ChartPoint[];
  from: number;
  to: number;
  bucketMs: number;
  color: string;
  format: (value: number) => string;
  band?: { lo: number; hi: number }; // the plant's ideal range, drawn as a faint stripe
  xLabels?: [string, string]; // what the left and the right edge of the time axis stand for
}) {
  const axis = (
    <>
      <line x1="0" y1={H - PAD_BOTTOM} x2={W} y2={H - PAD_BOTTOM} stroke="#e7ebe3" strokeWidth="1" />
      {xLabels ? (
        <>
          <text x="2" y={H - 3} fontSize="9" fill="#8b948a">
            {xLabels[0]}
          </text>
          <text x={W - 2} y={H - 3} fontSize="9" fill="#8b948a" textAnchor="end">
            {xLabels[1]}
          </text>
        </>
      ) : null}
    </>
  );
  if (points.length === 0) {
    return (
      <svg viewBox={`0 0 ${W} ${H}`} style={{ width: "100%", display: "block" }}>
        {axis}
      </svg>
    );
  }

  let lo = Math.min(...points.map((p) => p.min));
  let hi = Math.max(...points.map((p) => p.max));
  if (hi - lo < 1) {
    lo -= 0.5;
    hi += 0.5;
  }
  const pad = (hi - lo) * 0.12;
  lo -= pad;
  hi += pad;

  // The middle of the bucket, kept a little inside the frame so a dot at the edge stays whole.
  const x = (t: number) => Math.min(W - 3, Math.max(3, ((t + bucketMs / 2 - from) / (to - from)) * W));
  const y = (v: number) => PAD_TOP + (1 - (v - lo) / (hi - lo)) * (H - PAD_TOP - PAD_BOTTOM);

  // Split into runs of adjacent buckets.
  const runs: ChartPoint[][] = [];
  for (const p of points) {
    const run = runs[runs.length - 1];
    if (run && p.t - run[run.length - 1].t <= bucketMs * 1.5) run.push(p);
    else runs.push([p]);
  }

  const stripe =
    band && band.hi > lo && band.lo < hi ? { top: y(Math.min(band.hi, hi)), bottom: y(Math.max(band.lo, lo)) } : null;

  return (
    <svg viewBox={`0 0 ${W} ${H}`} style={{ width: "100%", display: "block" }}>
      {stripe ? <rect x="0" y={stripe.top} width={W} height={Math.max(0, stripe.bottom - stripe.top)} fill={color} opacity="0.07" /> : null}
      {runs.map((run, i) => {
        if (run.length === 1) {
          return <circle key={i} cx={x(run[0].t)} cy={y(run[0].avg)} r="2.6" fill={color} />;
        }
        const upper = run.map((p) => `${x(p.t).toFixed(1)},${y(p.max).toFixed(1)}`);
        const lower = [...run].reverse().map((p) => `${x(p.t).toFixed(1)},${y(p.min).toFixed(1)}`);
        const line = run.map((p) => `${x(p.t).toFixed(1)},${y(p.avg).toFixed(1)}`).join(" ");
        return (
          <g key={i}>
            <polygon points={[...upper, ...lower].join(" ")} fill={color} opacity="0.16" />
            <polyline points={line} fill="none" stroke={color} strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
          </g>
        );
      })}
      {axis}
      <text x="2" y={PAD_TOP + 8} fontSize="9" fill="#8b948a">
        {format(hi - pad)}
      </text>
      <text x="2" y={H - PAD_BOTTOM - 3} fontSize="9" fill="#8b948a">
        {format(lo + pad)}
      </text>
    </svg>
  );
}
