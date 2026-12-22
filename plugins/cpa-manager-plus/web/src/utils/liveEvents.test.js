import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createLiveEventBus } from './liveEvents.js';

function jsonResp(body, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    async text() {
      return JSON.stringify(body);
    },
  };
}

describe('createLiveEventBus', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('syncs baseline seq and dispatches domain-scoped change events', async () => {
    const calls = [];
    let resolveSecond;
    const fetchImpl = vi.fn((url) => {
      calls.push(url);
      if (calls.length === 1) {
        return Promise.resolve(jsonResp({ changed: false, reason: 'sync', revision: { seq: 5 } }));
      }
      if (calls.length === 2) {
        return new Promise((resolve) => {
          resolveSecond = resolve;
        });
      }
      return new Promise(() => {});
    });

    const bus = createLiveEventBus({
      endpoint: '/v0/management/cpa-manager-plus/events/wait',
      getHeaders: () => ({ Authorization: 'Bearer test' }),
      fetchImpl,
      isHidden: () => false,
    });

    const usageCb = vi.fn();
    const pricesCb = vi.fn();
    bus.subscribe(['usage'], usageCb);
    bus.subscribe(['prices'], pricesCb);

    bus.start();
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    expect(calls[0]).toContain('since=0');
    expect(calls[1]).toContain('since=5');
    expect(usageCb).not.toHaveBeenCalled();

    resolveSecond(jsonResp({
      changed: true,
      reason: 'changed',
      domains: ['usage'],
      revision: { seq: 8, usage_seq: 8 },
    }));
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    expect(usageCb).toHaveBeenCalledTimes(1);
    expect(pricesCb).not.toHaveBeenCalled();
    expect(bus.getRevision()).toBe(8);

    bus.stop();
    expect(bus.isActive()).toBe(false);
  });

  it('pauses on hidden visibility and resumes on visible', async () => {
    let hidden = false;
    const signals = [];
    const fetchImpl = vi.fn((_url, opts) => {
      signals.push(opts.signal);
      return new Promise((_resolve, reject) => {
        opts.signal?.addEventListener('abort', () => {
          const err = new Error('aborted');
          err.name = 'AbortError';
          reject(err);
        });
      });
    });

    const bus = createLiveEventBus({
      endpoint: '/events/wait',
      fetchImpl,
      isHidden: () => hidden,
    });

    bus.start();
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(bus.isActive()).toBe(true);

    hidden = true;
    bus.handleVisibilityChange();
    await Promise.resolve();
    expect(signals[0].aborted).toBe(true);
    expect(bus.isActive()).toBe(false);

    hidden = false;
    bus.handleVisibilityChange();
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    expect(bus.isActive()).toBe(true);

    bus.stop();
  });

  it('stops on 401 auth errors and calls onAuthError', async () => {
    const onAuthError = vi.fn();
    const fetchImpl = vi.fn(() => Promise.resolve(jsonResp({ error: 'unauthorized' }, 401)));

    const bus = createLiveEventBus({
      endpoint: '/events/wait',
      fetchImpl,
      isHidden: () => false,
      onAuthError,
    });

    bus.start();
    await Promise.resolve();
    await Promise.resolve();

    expect(onAuthError).toHaveBeenCalledWith(401);
    expect(bus.isActive()).toBe(false);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('backs off on busy responses and resumes after retry_after_ms', async () => {
    let count = 0;
    const fetchImpl = vi.fn(() => {
      count += 1;
      if (count === 1) {
        return Promise.resolve(jsonResp({
          changed: false,
          reason: 'busy',
          retry_after_ms: 1500,
          revision: { seq: 3 },
        }));
      }
      return new Promise(() => {});
    });

    const bus = createLiveEventBus({
      endpoint: '/events/wait',
      fetchImpl,
      isHidden: () => false,
    });

    bus.start();
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
    expect(fetchImpl).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(1500);
    expect(fetchImpl).toHaveBeenCalledTimes(2);

    bus.stop();
  });
});
