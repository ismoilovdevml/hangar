import { QueryClient } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';
import { browseKeys } from './browse';
import { catalogKeys } from './catalog';
import { applyLiveEvent, batchedInvalidate } from './events';
import { findingKeys } from './findings';
import { queryKeys } from './hooks';
import { createSseParser, openEventStream, type SseMessage, type StreamStatus } from './sse';
import type { LiveEvent, Page, UpstreamHealth } from './types';
import { recentComponents, upstreams } from '../mocks/data';

describe('SSE parser', () => {
  it('handles chunks split anywhere, CRLF, comments, multi-line data and sticky ids', () => {
    const got: SseMessage[] = [];
    const p = createSseParser((m) => got.push(m));
    const stream = ': ping\r\nretry: 2500\r\n\r\nid: 41\r\nevent: component.published\r\ndata: {"a":\r\ndata: 1}\r\n\r\nevent: upstream.status\ndata: {}\n\n';
    for (let i = 0; i < stream.length; i += 3) p.push(stream.slice(i, i + 3));
    expect(got).toEqual([
      { id: '41', event: 'component.published', data: '{"a":\n1}' },
      { id: '41', event: 'upstream.status', data: '{}' },
    ]);
    expect(p.retry).toBe(2500);
    expect(p.lastEventId).toBe('41');
  });

  it('does not dispatch a message without data', () => {
    const got: SseMessage[] = [];
    const p = createSseParser((m) => got.push(m));
    p.push('event: x\n\nid: 9\n\n');
    expect(got).toEqual([]);
    expect(p.lastEventId).toBe('9');
  });
});

function streamResponse(text: string, status = 200): Response {
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      c.enqueue(new TextEncoder().encode(text));
      c.close();
    },
  });
  return new Response(body, { status, headers: { 'Content-Type': 'text/event-stream' } });
}

describe('openEventStream', () => {
  it('reconnects after the stream ends and resumes with Last-Event-ID', async () => {
    const calls: (string | null)[] = [];
    const responses = [
      () => streamResponse('id: 7\nevent: component.published\ndata: {"n":1}\n\n'),
      () => new Response('{"code":"unavailable"}', { status: 503 }),
      () => streamResponse('id: 8\nevent: component.published\ndata: {"n":2}\n\n'),
    ];
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, init?: RequestInit) => {
      calls.push(new Headers(init?.headers).get('Last-Event-ID'));
      const next = responses.shift();
      return next ? next() : new Promise<Response>(() => {});
    });
    const messages: string[] = [];
    const statuses: StreamStatus[] = [];
    const close = openEventStream({
      url: '/api/v1/events',
      fetchImpl: fetchImpl as unknown as typeof fetch,
      retryMs: 1,
      onMessage: (m) => messages.push(m.data),
      onStatus: (s) => statuses.push(s),
    });
    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(4));
    close();
    expect(messages).toEqual(['{"n":1}', '{"n":2}']);
    expect(calls).toEqual([null, '7', '7', '8']);
    expect(statuses).toContain('reconnecting');
  });

  it('stops and reports a 401 instead of retrying', async () => {
    const fetchImpl = vi.fn(async () => new Response('{}', { status: 401 }));
    const onUnauthorized = vi.fn();
    const statuses: StreamStatus[] = [];
    openEventStream({
      url: '/api/v1/events',
      fetchImpl: fetchImpl as unknown as typeof fetch,
      retryMs: 1,
      onMessage: () => {},
      onStatus: (s) => statuses.push(s),
      onUnauthorized,
    });
    await vi.waitFor(() => expect(onUnauthorized).toHaveBeenCalledOnce());
    await new Promise((r) => setTimeout(r, 20));
    expect(fetchImpl).toHaveBeenCalledOnce();
    expect(statuses.at(-1)).toBe('closed');
  });
});

describe('applyLiveEvent', () => {
  it('refetches what lists packages after component events and updates upstreams in place', () => {
    const qc = new QueryClient();
    const recent = recentComponents();
    qc.setQueryData<Page<UpstreamHealth>>(queryKeys.upstreamHealth('today'), { items: upstreams, next_cursor: null });
    const keysAfter = (event: LiveEvent) => {
      const keys: unknown[] = [];
      applyLiveEvent(qc, event, (k) => keys.push(k));
      return keys;
    };

    const published = keysAfter({ type: 'component.published', data: { ...recent[0]!, id: 'c_new', name: 'fresh' } });
    for (const key of [['metrics', 'overview'], queryKeys.repositories, catalogKeys.components, catalogKeys.search, browseKeys.all, findingKeys.all]) {
      expect(published).toContainEqual(key);
    }
    expect(keysAfter({ type: 'component.deleted', data: { id: recent[2]!.id } })).toEqual(published);
    const quarantined = keysAfter({ type: 'component.quarantined', data: { id: recent[1]!.id, name: 'x', version: '1' } });
    expect(quarantined).toEqual(expect.arrayContaining([catalogKeys.search, findingKeys.all, ['metrics', 'overview']]));

    const npm = upstreams[1]!;
    const invalidated = keysAfter({ type: 'upstream.status', data: { name: npm.name, url: npm.url, state: 'healthy', previous: 'slow' } });
    const up = qc.getQueryData<Page<UpstreamHealth>>(queryKeys.upstreamHealth('today'))!.items;
    // The new state is applied; the recorded latency stays.
    expect(up.find((u) => u.name === 'npmjs-proxy')).toMatchObject({ state: 'healthy', latency_ms: npm.latency_ms });
    expect(up).toHaveLength(upstreams.length);
    expect(invalidated).toContainEqual(queryKeys.upstreams);
    expect(invalidated).toContainEqual(queryKeys.systemStatus);
  });
});

describe('live invalidation', () => {
  it('sends the Overview counters to the slow lane and leaves task progress to the cache', () => {
    const qc = new QueryClient();
    const calls: [unknown, boolean | undefined][] = [];
    applyLiveEvent(qc, { type: 'component.published', data: { ...recentComponents()[0]!, id: 'c_new' } }, (k, slow) => calls.push([k, slow]));
    expect(calls).toContainEqual([['metrics', 'overview'], true]);
    expect(calls).toContainEqual([catalogKeys.search, undefined]);

    const keys: unknown[] = [];
    applyLiveEvent(qc, { type: 'task.progress', data: { task_id: 't', run_id: 'r', progress: 40 } } as LiveEvent, (k) => keys.push(k));
    expect(keys).toEqual([]);
  });

  it('refetches once per key after a jittered delay, and only marks queries stale in a hidden tab', () => {
    vi.useFakeTimers();
    try {
      const qc = new QueryClient();
      const spy = vi.spyOn(qc, 'invalidateQueries').mockResolvedValue();
      const b = batchedInvalidate(qc, 2_000, 2_000, () => 0.5);
      b.invalidate(['a']);
      b.invalidate(['a']);
      b.invalidate(['b']);
      vi.advanceTimersByTime(2_999);
      expect(spy).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
      expect(spy.mock.calls.map((c) => c[0])).toEqual([
        { queryKey: ['a'], refetchType: 'active' },
        { queryKey: ['b'], refetchType: 'active' },
      ]);

      spy.mockClear();
      const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true);
      b.invalidate(['a']);
      vi.advanceTimersByTime(3_000);
      expect(spy).toHaveBeenCalledWith({ queryKey: ['a'], refetchType: 'none' });
      hidden.mockRestore();
    } finally {
      vi.useRealTimers();
    }
  });
});
