import { afterEach, describe, expect, it, vi } from 'vitest';
import { readThemePref, setThemePref } from './theme';

describe('theme preference', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setThemePref('system');
  });

  it('holds for the tab when the browser keeps no storage', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError');
    });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError');
    });
    setThemePref('dusk');
    expect(readThemePref()).toBe('dusk');
    expect(document.documentElement.dataset.theme).toBe('dusk');
  });
});
