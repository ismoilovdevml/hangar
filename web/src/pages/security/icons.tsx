import type { SVGProps } from 'react';

type IconProps = SVGProps<SVGSVGElement> & { size?: number };

const s = { stroke: 'currentColor', strokeWidth: 1.7, strokeLinecap: 'round', strokeLinejoin: 'round' } as const;

/** A gauge: the security posture at a glance. */
export const IconGauge = ({ size = 18, ...p }: IconProps) => (
  <svg width={size} height={size} viewBox="0 0 24 24" fill="none" aria-hidden="true" focusable="false" {...p}>
    <path d="M4 16.5a8 8 0 1 1 16 0" {...s} />
    <path d="M12 16.5 15.5 10" {...s} />
    <circle cx="12" cy="16.5" r="1.3" {...s} />
    <path d="M6.6 11.2 7.8 12M17.4 11.2 16.2 12M12 8.5v1.4" {...s} />
  </svg>
);
