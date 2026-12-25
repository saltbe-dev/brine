// Icons from the Brine design pass (24 grid, 1.75 stroke). Static strings only.
import type { CSSProperties } from "react";

const PATHS = {
  search: `<circle cx="11" cy="11" r="6.5"/><path d="m20 20-4.2-4.2"/>`,
  globe: `<circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17M12 3.5c2.4 2.4 3.5 5.2 3.5 8.5s-1.1 6.1-3.5 8.5c-2.4-2.4-3.5-5.2-3.5-8.5S9.6 5.9 12 3.5z"/>`,
  bulb: `<path d="M9 18h6M10 21h4M12 3a6 6 0 0 0-3.6 10.8c.7.6 1.1 1.4 1.1 2.2h5c0-.8.4-1.6 1.1-2.2A6 6 0 0 0 12 3z"/>`,
  telescope: `<path d="m4 14 12.5-6.5 1.8 3.5L5.8 17.5z"/><path d="m16.5 7.5 2.6-1.4 1.8 3.5-2.6 1.4M10 15.5 7.5 21M11 15l3 6"/>`,
  sliders: `<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>`,
  chat: `<path d="M5 5.5h14a1.5 1.5 0 0 1 1.5 1.5v8.5a1.5 1.5 0 0 1-1.5 1.5h-7.5L7 20.5v-3.5H5A1.5 1.5 0 0 1 3.5 15.5V7A1.5 1.5 0 0 1 5 5.5z"/><path d="M8 10h8M8 13h5"/>`,
  upload: `<path d="M12 15.5V4.5M7.5 9 12 4.5 16.5 9M5 15v3.5a1.5 1.5 0 0 0 1.5 1.5h11a1.5 1.5 0 0 0 1.5-1.5V15"/>`,
  hand: `<path d="M8 12.5V6.5a1.5 1.5 0 0 1 3 0v5M11 11V5a1.5 1.5 0 0 1 3 0v6M14 11V6.5a1.5 1.5 0 0 1 3 0v7c0 4-2.5 7-6.5 7-2.5 0-4-1.2-5.5-3.5l-2-3.2a1.4 1.4 0 0 1 2.3-1.6L8 14"/>`,
  spark: `<path d="M12 3v5M12 16v5M3 12h5M16 12h5M6.3 6.3l2.5 2.5M15.2 15.2l2.5 2.5M17.7 6.3l-2.5 2.5M8.8 15.2l-2.5 2.5"/>`,
  broom: `<path d="M14 4l6 6M12.5 5.5l6 6-3 3-6-6zM9.5 8.5 4 14c-1 1-1 4 1 6 3-1 4-2 5-2l5.5-3.5"/>`,
  folder: `<path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.2h7a2 2 0 0 1 2 2v7.8a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z"/>`,
  "chev-r": `<path d="m9.5 6 6 6-6 6"/>`,
  "chev-d": `<path d="m6 9.5 6 6 6-6"/>`,
  "chev-l": `<path d="m14.5 6-6 6 6 6"/>`,
  repo: `<path d="M6 3.5h12.5v14H7a2 2 0 0 0-2 2V5.5a2 2 0 0 1 1-2zM5 19.5a2 2 0 0 0 2 2h11.5v-4"/><path d="M9.5 7.5h5"/>`,
  trash: `<path d="M4.5 6.5h15M9.5 6.5v-2.5h5v2.5M6.5 6.5l.8 13h9.4l.8-13M10 10.5v5.5M14 10.5v5.5"/>`,
  gear: `<circle cx="12" cy="12" r="3"/><path d="M12 2.8v2.4M12 18.8v2.4M21.2 12h-2.4M5.2 12H2.8M18.5 5.5l-1.7 1.7M7.2 16.8l-1.7 1.7M18.5 18.5l-1.7-1.7M7.2 7.2 5.5 5.5"/>`,
  plus: `<path d="M12 5v14M5 12h14"/>`,
  term: `<rect x="3" y="4.5" width="18" height="15" rx="2.5"/><path d="m7.5 10 3 2.5-3 2.5M13 15h3.5"/>`,
  pause: `<path d="M8.5 5.5v13M15.5 5.5v13"/>`,
  play: `<path d="M7.5 5.2v13.6L18.5 12z"/>`,
  stop: `<rect x="6" y="6" width="12" height="12" rx="2"/>`,
  branch: `<circle cx="7" cy="5.5" r="2"/><circle cx="7" cy="18.5" r="2"/><circle cx="17" cy="8.5" r="2"/><path d="M7 7.5v9M17 10.5c0 3.5-4 3-8 5"/>`,
  more: `<circle cx="5.5" cy="12" r="1.1" fill="currentColor"/><circle cx="12" cy="12" r="1.1" fill="currentColor"/><circle cx="18.5" cy="12" r="1.1" fill="currentColor"/>`,
  x: `<path d="m6.5 6.5 11 11M17.5 6.5l-11 11"/>`,
  check: `<path d="m5 12.5 4.5 4.5L19 7.5"/>`,
  "arrow-up": `<path d="M12 19.5v-15M6 10.5l6-6 6 6"/>`,
  phone: `<rect x="7" y="2.5" width="10" height="19" rx="2.5"/><path d="M11 18.5h2"/>`,
  net: `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.8 3 2.8 15 0 18M12 3c-2.8 3-2.8 15 0 18"/>`,
  user: `<circle cx="12" cy="8.5" r="3.5"/><path d="M5 20c.5-4 3.5-5.5 7-5.5s6.5 1.5 7 5.5"/>`,
  disk: `<ellipse cx="12" cy="6.5" rx="7.5" ry="3"/><path d="M4.5 6.5v11c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3v-11M4.5 12c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3"/>`,
  palette: `<path d="M12 3a9 9 0 1 0 0 18c1.5 0 2-1 2-2 0-1.5-1-1.5-1-3s1-2 2.5-2H18a3 3 0 0 0 3-3c0-4.5-4-8-9-8z"/><circle cx="8" cy="10" r="1" fill="currentColor"/><circle cx="12" cy="7.5" r="1" fill="currentColor"/><circle cx="16" cy="10" r="1" fill="currentColor"/>`,
  lock: `<rect x="5" y="10.5" width="14" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/>`,
  qr: `<rect x="4" y="4" width="6" height="6" rx="1"/><rect x="14" y="4" width="6" height="6" rx="1"/><rect x="4" y="14" width="6" height="6" rx="1"/><path d="M14 14h2.5v2.5H14zM18 18h2v2h-2zM20 14v1.5M14 20h1.5"/>`,
  copy: `<rect x="8.5" y="8.5" width="11" height="11" rx="2"/><path d="M15.5 8.5V6.5a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2"/>`,
  ext: `<path d="M13.5 4.5h6v6M19.5 4.5l-8.5 8.5M10 6.5H6.5a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2V14"/>`,
  menu: `<path d="M4 7h16M4 12h16M4 17h16"/>`,
  restore: `<path d="M4.5 12a7.5 7.5 0 1 0 2.3-5.4M4.5 4.5v4h4"/>`,
  side: `<rect x="3.5" y="4.5" width="17" height="15" rx="2.5"/><path d="M9.5 4.5v15"/>`,
  layers: `<path d="m12 4 8.5 4.5L12 13 3.5 8.5zM3.5 12.5 12 17l8.5-4.5M3.5 16.5 12 21l8.5-4.5"/>`,
  shield: `<path d="M12 3 5 5.5v6c0 4.5 3 7.5 7 9.5 4-2 7-5 7-9.5v-6z"/>`,
  cloud: `<path d="M7 18.5a4 4 0 0 1-.5-8 5.5 5.5 0 0 1 10.7 1.2A3.5 3.5 0 0 1 17 18.5z"/>`,
  monitor: `<rect x="3" y="4.5" width="18" height="12" rx="2"/><path d="M9 20h6M12 16.5V20"/>`,
  wifi: `<path d="M3.5 9.5a12.5 12.5 0 0 1 17 0M6.5 13a8 8 0 0 1 11 0M9.5 16.2a3.8 3.8 0 0 1 5 0"/><circle cx="12" cy="19" r=".8" fill="currentColor"/>`,
  key: `<circle cx="8" cy="15.5" r="3.5"/><path d="m10.5 13 8.5-8.5M16 7.5l2.5 2.5M13.5 10l2 2"/>`,
  info: `<circle cx="12" cy="12" r="9"/><path d="M12 11v5.5M12 7.8h.01"/>`,
  warn: `<path d="M12 4 2.8 19.5h18.4zM12 10v4.5M12 17h.01"/>`,
  clock: `<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>`,
  refresh: `<path d="M19.5 12a7.5 7.5 0 0 1-13 5M4.5 12a7.5 7.5 0 0 1 13-5M17.5 3.5V7H14M6.5 20.5V17H10"/>`,
  home: `<path d="M4 11 12 4l8 7v8.5a1 1 0 0 1-1 1h-4.5V14h-5v6.5H5a1 1 0 0 1-1-1z"/>`,
  paste: `<rect x="5.5" y="5" width="13" height="16" rx="2"/><path d="M9 5V3.5h6V5M9 11h6M9 15h4"/>`,
  eye: `<path d="M2.8 12S6 5.5 12 5.5 21.2 12 21.2 12 18 18.5 12 18.5 2.8 12 2.8 12z"/><circle cx="12" cy="12" r="2.8"/>`,
  back: `<path d="M14.5 5.5 8 12l6.5 6.5"/>`,
  chevron: `<path d="m9.5 6 6 6-6 6"/>`,
  bell: `<path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 2h-15zM10 20.5a2 2 0 0 0 4 0"/>`,
  "bell-off": `<path d="M8.2 5.9A6 6 0 0 1 18 11v4M6 11v5.5l-1.5 2H17M10 20.5a2 2 0 0 0 4 0M4 4l16 16"/>`,
  memory: `<path d="M12 3.5a6 6 0 0 0-3.5 10.9v2.6h7v-2.6A6 6 0 0 0 12 3.5zM9.5 20.5h5"/>`,
  file: `<path d="M7 3.5h7l4.5 4.5v11a1.5 1.5 0 0 1-1.5 1.5H7A1.5 1.5 0 0 1 5.5 19V5A1.5 1.5 0 0 1 7 3.5z"/><path d="M13.5 3.5V8.5h5"/>`,
  cursor: `<path d="M5.5 3.5 19 10l-6 1.8L10.2 18z"/><path d="m13.2 12 5.3 5.3"/>`,
  // Vicent's mark in one color (its colored one is VicentLogo), drawn at the
  // others' size and stroke.
  vicent: `<polygon points="12,3.17 19.65,7.58 19.65,16.42 12,20.83 4.35,16.42 4.35,7.58"/><path d="M4.35 7.58 8.48 9.97M19.65 7.58 15.52 9.97M12 20.83V16.06"/><polygon points="8.48,9.97 15.52,9.97 12,16.06" fill="currentColor"/>`,
  pin: `<path d="M9 3.5h6l-1 5.5 3 3v1.5H7V12l3-3zM12 13.5v7"/>`,
} as const;

export type IconName = keyof typeof PATHS;

export function Icon({
  name,
  size = 16,
  stroke = 1.75,
  className,
  style,
}: {
  name: IconName;
  size?: number;
  stroke?: number;
  className?: string;
  style?: CSSProperties;
}) {
  return (
    <svg
      viewBox="0 0 24 24"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={stroke}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
      className={className}
      style={{ flex: "none", ...style }}
      dangerouslySetInnerHTML={{ __html: PATHS[name] }}
    />
  );
}

export const PasteIcon = ({ width = 16 }: { width?: number; height?: number }) => <Icon name="paste" size={width} />;
