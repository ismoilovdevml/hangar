import type { SVGProps } from 'react';
import { FORMAT_META } from '../lib/format';
import { GENERIC_ICONS, MARKS } from '../lib/formatMarks';

export interface FormatIconProps extends Omit<SVGProps<SVGSVGElement>, 'children' | 'color'> {
  /** Any format name; unknown formats get the neutral icon. */
  format: string;
  /** Square size in px (default 18). */
  size?: number;
  /** `brand` paints the mark in its brand colour, `current` uses the text colour. */
  tone?: 'brand' | 'current';
  /**
   * Accessible name. Defaults to the format's display name; pass `null` when a
   * visible label sits next to the icon, so it is not read twice.
   */
  label?: string | null;
}

/** Recognisable mark for a package format, with a neutral fallback. */
export function FormatIcon({ format, size = 18, tone = 'brand', label, className, ...rest }: FormatIconProps) {
  const key = format.toLowerCase();
  const mark = MARKS[key];
  const name = label === undefined ? (FORMAT_META[key as keyof typeof FORMAT_META]?.label ?? format) : label;
  const a11y = name ? { role: 'img', 'aria-label': name } : { 'aria-hidden': true as const };
  const classes = ['format-icon', mark && tone === 'brand' ? `format-icon--brand-${key}` : '', className ?? ''].filter(Boolean).join(' ');
  if (mark) {
    return (
      <svg width={size} height={size} viewBox="0 0 24 24" className={classes} focusable="false" {...a11y} {...rest}>
        <path d={mark.path} fill={tone === 'brand' ? mark.color : 'currentColor'} />
      </svg>
    );
  }
  const stroke = { stroke: 'currentColor', strokeWidth: 1.7, strokeLinecap: 'round', strokeLinejoin: 'round', fill: 'none' } as const;
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" className={`${classes} format-icon--generic`} focusable="false" {...a11y} {...rest}>
      {GENERIC_ICONS[key === 'raw' ? 'raw' : 'package'].map((d) => (
        <path key={d} d={d} {...stroke} />
      ))}
    </svg>
  );
}

/** The format's mark followed by its display name, for table cells and summaries. */
export function FormatName({ format, size = 16 }: { format: string; size?: number }) {
  const name = FORMAT_META[format.toLowerCase() as keyof typeof FORMAT_META]?.label ?? format;
  return (
    <span className="format-label">
      <FormatIcon format={format} size={size} label={null} />
      {name}
    </span>
  );
}
