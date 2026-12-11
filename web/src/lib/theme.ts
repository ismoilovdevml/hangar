import { useSyncExternalStore } from 'react';

/** The colour theme a user picks: follow the system, or always Dawn (light) or Dusk (dark). */
export type ThemePref = 'system' | 'dawn' | 'dusk';

const KEY = 'hangar:theme';
const DARK = '(prefers-color-scheme: dark)';
const listeners = new Set<() => void>();
// The choice made in this tab: it holds when the browser keeps no storage.
let chosen: ThemePref | null = null;

function systemDark(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(DARK).matches;
}

export function readThemePref(): ThemePref {
  if (chosen) return chosen;
  try {
    const v = window.localStorage.getItem(KEY);
    return v === 'dawn' || v === 'dusk' ? v : 'system';
  } catch {
    return 'system';
  }
}

/** The theme in effect for pref. */
export function resolveTheme(pref: ThemePref): 'dawn' | 'dusk' {
  if (pref === 'system') return systemDark() ? 'dusk' : 'dawn';
  return pref;
}

function apply(pref: ThemePref) {
  const root = document.documentElement;
  if (resolveTheme(pref) === 'dusk') root.dataset.theme = 'dusk';
  else delete root.dataset.theme;
}

/** Stores pref (in this browser) and puts it into effect. */
export function setThemePref(pref: ThemePref) {
  chosen = pref;
  try {
    if (pref === 'system') window.localStorage.removeItem(KEY);
    else window.localStorage.setItem(KEY, pref);
  } catch {
    // Private mode without storage: the choice lasts until the tab closes.
  }
  apply(pref);
  listeners.forEach((l) => l());
}

/**
 * Applies the stored theme before the first render and follows the system
 * setting while the preference is "system". Called once at start-up.
 */
export function initTheme() {
  apply(readThemePref());
  if (typeof window.matchMedia !== 'function') return;
  window.matchMedia(DARK).addEventListener('change', () => {
    const pref = readThemePref();
    if (pref === 'system') apply(pref);
    listeners.forEach((l) => l());
  });
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => listeners.delete(l);
}

/** The stored preference, kept current across components. */
export function useThemePref(): ThemePref {
  return useSyncExternalStore(subscribe, readThemePref, () => 'system');
}

const NEXT: Record<ThemePref, ThemePref> = { system: 'dawn', dawn: 'dusk', dusk: 'system' };
export const nextThemePref = (p: ThemePref) => NEXT[p];
export const THEME_LABEL: Record<ThemePref, string> = { system: 'System', dawn: 'Light', dusk: 'Dark' };
