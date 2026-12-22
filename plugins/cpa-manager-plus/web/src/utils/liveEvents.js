export const LIVE_EVENTS_KEY = Symbol('cpa-manager-plus:live-events');

function defaultIsHidden() {
  return typeof document !== 'undefined' && Boolean(document.hidden);
}

/**
 * Single shared HTTP long-polling client & domain pub/sub bus for CPA Manager Plus.
 * Keeps at most one in-flight /events/wait request per visible tab, aborts cleanly
 * when hidden or unmounted, and routes domain change events to active views.
 */
export function createLiveEventBus({
  endpoint,
  getHeaders,
  fetchImpl = (...args) => fetch(...args),
  timeoutSeconds = 20,
  isHidden = defaultIsHidden,
  onAuthError = null,
  initialBackoffMs = 1000,
  maxBackoffMs = 15000,
} = {}) {
  const listeners = new Set();
  let lastSeq = 0;
  let enabled = false;
  let active = false;
  let loopToken = 0;
  let abortController = null;
  let retryTimer = null;

  function clearRetryTimer() {
    if (retryTimer != null) {
      clearTimeout(retryTimer);
      retryTimer = null;
    }
  }

  function abortInFlight() {
    if (abortController) {
      try {
        abortController.abort();
      } catch {
        // ignore abort errors
      }
      abortController = null;
    }
  }

  function sleep(ms, myToken) {
    return new Promise((resolve) => {
      clearRetryTimer();
      retryTimer = setTimeout(() => {
        retryTimer = null;
        resolve(myToken === loopToken);
      }, ms);
    });
  }

  function notifyListeners(payload) {
    const domains = Array.isArray(payload?.domains) ? payload.domains : [];
    const domainSet = new Set(domains);
    const isReset = Boolean(payload?.reset);
    for (const entry of [...listeners]) {
      if (isReset || entry.domains === null || domains.some((d) => entry.domains.has(d))) {
        try {
          entry.fn({
            domains,
            domainSet,
            reset: isReset,
            revision: payload?.revision || null,
          });
        } catch {
          // isolate subscriber failures from breaking the live loop
        }
      }
    }
  }

  function stopLoop() {
    loopToken += 1;
    active = false;
    clearRetryTimer();
    abortInFlight();
  }

  function startLoop() {
    if (!enabled || isHidden() || active) return;
    stopLoop();
    const myToken = loopToken;
    active = true;
    let backoffMs = initialBackoffMs;

    const run = async () => {
      try {
        while (myToken === loopToken && enabled && !isHidden()) {
          const controller = typeof AbortController === 'function' ? new AbortController() : null;
          abortController = controller;
          const sep = endpoint.includes('?') ? '&' : '?';
          const url = `${endpoint}${sep}since=${encodeURIComponent(String(lastSeq || 0))}&timeout=${encodeURIComponent(String(timeoutSeconds))}`;
          let res;
          let aborted = false;
          try {
            res = await fetchImpl(url, {
              method: 'GET',
              headers: typeof getHeaders === 'function' ? getHeaders() : { Accept: 'application/json' },
              cache: 'no-store',
              signal: controller ? controller.signal : undefined,
            });
          } catch (err) {
            aborted = Boolean(err && err.name === 'AbortError');
            res = null;
          } finally {
            if (abortController === controller) abortController = null;
          }

          if (myToken !== loopToken || aborted) return;

          if (!res) {
            const delay = backoffMs;
            backoffMs = Math.min(backoffMs * 2, maxBackoffMs);
            const stillAlive = await sleep(delay, myToken);
            if (!stillAlive) return;
            continue;
          }

          if (res.status === 401 || res.status === 403) {
            enabled = false;
            stopLoop();
            if (typeof onAuthError === 'function') onAuthError(res.status);
            return;
          }

          let payload = null;
          try {
            const text = await res.text();
            payload = text ? JSON.parse(text) : null;
          } catch {
            payload = null;
          }

          if (myToken !== loopToken) return;

          if (!res.ok || !payload || typeof payload !== 'object') {
            const delay = backoffMs;
            backoffMs = Math.min(backoffMs * 2, maxBackoffMs);
            const stillAlive = await sleep(delay, myToken);
            if (!stillAlive) return;
            continue;
          }

          backoffMs = initialBackoffMs;
          const nextSeq = Number(payload?.revision?.seq || 0);
          if (Number.isFinite(nextSeq) && nextSeq > 0) {
            lastSeq = nextSeq;
          }

          if (payload.reason === 'busy') {
            const delay = Math.max(500, Number(payload.retry_after_ms) || 2000);
            const stillAlive = await sleep(delay, myToken);
            if (!stillAlive) return;
            continue;
          }

          if (payload.reason === 'shutdown') {
            const stillAlive = await sleep(1500, myToken);
            if (!stillAlive) return;
            continue;
          }

          if (payload.changed) {
            notifyListeners(payload);
          }
        }
      } finally {
        if (myToken === loopToken) {
          active = false;
        }
      }
    };

    void run();
  }

  return {
    setRevision(seq) {
      const n = Number(seq || 0);
      if (Number.isFinite(n) && n > lastSeq) {
        lastSeq = n;
      }
    },
    getRevision() {
      return lastSeq;
    },
    subscribe(domains, fn) {
      if (typeof fn !== 'function') return () => {};
      const entry = {
        domains: Array.isArray(domains) && domains.length > 0 ? new Set(domains) : null,
        fn,
      };
      listeners.add(entry);
      return () => {
        listeners.delete(entry);
      };
    },
    start() {
      enabled = true;
      startLoop();
    },
    stop() {
      enabled = false;
      stopLoop();
    },
    handleVisibilityChange() {
      if (!enabled) return;
      if (isHidden()) {
        stopLoop();
      } else {
        startLoop();
      }
    },
    isActive() {
      return active;
    },
  };
}
