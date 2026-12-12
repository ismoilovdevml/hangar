import { followHashLinks, openHashLink } from './boot';

function fakeWindow(hash: string) {
  const replaceState = vi.fn();
  return { loc: { hash } as Location, history: { replaceState } as unknown as History, replaceState };
}

describe('openHashLink', () => {
  it('turns a hash link into the path under the base', () => {
    const w = fakeWindow('#/repositories?type=proxy');
    openHashLink('/hangar/demo/', w.loc, w.history);
    expect(w.replaceState).toHaveBeenCalledWith(null, '', '/hangar/demo/repositories?type=proxy');
  });

  it('opens the overview for "#/"', () => {
    const w = fakeWindow('#/');
    openHashLink('/hangar/demo/', w.loc, w.history);
    expect(w.replaceState).toHaveBeenCalledWith(null, '', '/hangar/demo/');
  });

  it('leaves in-page anchors alone', () => {
    const w = fakeWindow('#endpoints-title');
    openHashLink('/hangar/demo/', w.loc, w.history);
    expect(w.replaceState).not.toHaveBeenCalled();
  });
});

describe('followHashLinks', () => {
  it('turns a later hash link into the path and tells the router', () => {
    const replaceState = vi.fn();
    const listeners: Record<string, () => void> = {};
    const dispatched: string[] = [];
    const win = {
      location: { hash: '' } as Location,
      history: { replaceState, state: null } as unknown as History,
      addEventListener: (type: string, fn: () => void) => (listeners[type] = fn),
      dispatchEvent: (e: Event) => dispatched.push(e.type),
    } as unknown as Window;
    followHashLinks('/hangar/demo/', win);
    (win.location as { hash: string }).hash = '#/vulnerabilities';
    listeners.hashchange!();
    expect(replaceState).toHaveBeenCalledWith(null, '', '/hangar/demo/vulnerabilities');
    expect(dispatched).toEqual(['popstate']);
    (win.location as { hash: string }).hash = '#section';
    listeners.hashchange!();
    expect(dispatched).toEqual(['popstate']);
  });
});
