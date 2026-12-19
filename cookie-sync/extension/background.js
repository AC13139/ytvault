"use strict";

// Native Messaging host registered by scripts/install-*.{sh,ps1}.
const HOST_NAME = "com.cookiesync.host";
const PERIODIC_ALARM = "cookie-sync-periodic";
const DEBOUNCE_ALARM = "cookie-sync-debounce";

// Periodic fallback interval. Can be overridden without editing this file by
// running in the extension console:
//   chrome.storage.local.set({ syncIntervalMinutes: 15 })
const DEFAULT_SYNC_INTERVAL_MINUTES = 30;
// Coalesce bursts of cookies.onChanged into at most one write per minute.
const MIN_SYNC_INTERVAL_MS = 60 * 1000;
const QUERY_DOMAINS = ["youtube.com", "google.com"];

const hasBrowserNamespace =
  typeof globalThis.browser !== "undefined" && Boolean(globalThis.browser.runtime);
const ext = hasBrowserNamespace ? globalThis.browser : globalThis.chrome;

let syncInFlight = null;
let pendingSync = false;

function callApi(fn, thisArg, ...args) {
  if (hasBrowserNamespace) {
    return fn.apply(thisArg, args);
  }
  return new Promise((resolve, reject) => {
    fn.apply(thisArg, [
      ...args,
      (result) => {
        const lastError = chrome.runtime.lastError;
        if (lastError) {
          reject(new Error(lastError.message));
        } else {
          resolve(result);
        }
      },
    ]);
  });
}

function storageGet(keys) {
  return callApi(ext.storage.local.get, ext.storage.local, keys);
}

function storageSet(values) {
  return callApi(ext.storage.local.set, ext.storage.local, values);
}

async function createAlarm(name, info) {
  const result = ext.alarms.create(name, info);
  if (result && typeof result.then === "function") {
    await result;
  }
}

async function clearAlarm(name) {
  try {
    await callApi(ext.alarms.clear, ext.alarms, name);
  } catch (_) {
    // Best effort: a leftover one-shot alarm is harmless.
  }
}

function isRelevantDomain(domain) {
  if (!domain) {
    return false;
  }
  const d = String(domain).toLowerCase().replace(/^\./, "");
  return (
    d === "youtube.com" ||
    d.endsWith(".youtube.com") ||
    d === "google.com" ||
    d.endsWith(".google.com")
  );
}

async function getSyncIntervalMinutes() {
  const stored = await storageGet({ syncIntervalMinutes: null });
  const n = Number(stored.syncIntervalMinutes);
  if (!Number.isFinite(n) || n <= 0) {
    return DEFAULT_SYNC_INTERVAL_MINUTES;
  }
  return Math.max(1, Math.min(1440, n));
}

async function ensurePeriodicAlarm() {
  const minutes = await getSyncIntervalMinutes();
  await createAlarm(PERIODIC_ALARM, { periodInMinutes: minutes });
}

async function getLastSyncAt() {
  const stored = await storageGet({ lastSyncAt: 0 });
  const n = Number(stored.lastSyncAt);
  return Number.isFinite(n) ? n : 0;
}

async function detectSource() {
  const ua = (globalThis.navigator && globalThis.navigator.userAgent) || "";
  if (ua.includes("Firefox/")) {
    return "firefox";
  }
  if (ua.includes("Edg/")) {
    return "edge";
  }
  if (globalThis.navigator && globalThis.navigator.brave) {
    try {
      if (await globalThis.navigator.brave.isBrave()) {
        return "brave";
      }
    } catch (_) {
      // Brave exposes the API on http pages only; treat as chromium.
    }
  }
  return "chromium";
}

async function getProfileTag() {
  const stored = await storageGet({ profileTag: "" });
  return typeof stored.profileTag === "string" ? stored.profileTag : "";
}

async function collectCookies() {
  const byKey = new Map();
  for (const domain of QUERY_DOMAINS) {
    let list;
    try {
      list = await callApi(ext.cookies.getAll, ext.cookies, { domain });
    } catch (err) {
      console.warn(
        "[cookie-sync] cookies.getAll failed:",
        err && err.message ? err.message : err,
      );
      continue;
    }
    for (const c of list || []) {
      if (!c || !c.name) {
        continue;
      }
      // Netscape format cannot represent CHIPS/partitioned cookies; skip them
      // so they do not shadow the unpartitioned login cookies.
      if (c.partitionKey && c.partitionKey.topLevelSite) {
        continue;
      }
      // Netscape cookies.txt has no store/first-party columns; keep one
      // record per (domain, path, name) so duplicate lines cannot shadow the
      // current login cookie.
      const key = [c.domain || "", c.path || "/", c.name].join("|");
      if (byKey.has(key)) {
        continue;
      }
      const includeSubdomains =
        typeof c.hostOnly === "boolean"
          ? !c.hostOnly
          : String(c.domain || "").startsWith(".");
      byKey.set(key, {
        domain: c.domain || "",
        include_subdomains: includeSubdomains,
        path: c.path || "/",
        secure: Boolean(c.secure),
        expires_utc:
          typeof c.expirationDate === "number" ? Math.floor(c.expirationDate) : 0,
        name: c.name,
        value: typeof c.value === "string" ? c.value : "",
        http_only: Boolean(c.httpOnly),
      });
    }
  }
  return Array.from(byKey.values());
}

async function syncNow() {
  if (syncInFlight) {
    return syncInFlight;
  }
  syncInFlight = (async () => {
    const startedAt = Date.now();
    try {
      const cookies = await collectCookies();
      const message = {
        source: await detectSource(),
        profile_tag: await getProfileTag(),
        cookies,
      };
      // Record the attempt before calling the host so failures are throttled
      // by the same minimum interval instead of hammering the host.
      await storageSet({ lastSyncAt: startedAt });
      const result = await callApi(
        ext.runtime.sendNativeMessage,
        ext.runtime,
        HOST_NAME,
        message,
      );
      const summary = {
        at: new Date(startedAt).toISOString(),
        ok: Boolean(result && result.ok),
        status: result && result.status ? String(result.status) : "unknown",
        cookie_count:
          result && typeof result.cookie_count === "number" ? result.cookie_count : 0,
        error_code: result && result.error_code ? String(result.error_code) : "",
      };
      await storageSet({ lastResult: summary });
      if (summary.ok) {
        console.info("[cookie-sync] sync:", summary.status, "cookies=", summary.cookie_count);
      } else {
        console.warn("[cookie-sync] sync failed:", summary.error_code, summary.status);
      }
      return result;
    } catch (err) {
      const message = err && err.message ? err.message : String(err);
      console.warn("[cookie-sync] native host error:", message);
      try {
        await storageSet({
          lastResult: {
            at: new Date(startedAt).toISOString(),
            ok: false,
            status: "error",
            error_code: "native_error",
          },
        });
      } catch (_) {
        // Ignore storage errors during failure reporting.
      }
      return null;
    } finally {
      await clearAlarm(DEBOUNCE_ALARM);
    }
  })();
  try {
    return await syncInFlight;
  } finally {
    syncInFlight = null;
    if (pendingSync) {
      pendingSync = false;
      try {
        await maybeSync();
      } catch (err) {
        console.warn(
          "[cookie-sync] trailing sync scheduling failed:",
          err && err.message ? err.message : err,
        );
      }
    }
  }
}

async function maybeSync() {
  if (syncInFlight) {
    // A cookie changed while an export was already running; schedule a
    // trailing retry once that export finishes so the change is not lost
    // until the next periodic alarm.
    pendingSync = true;
    return syncInFlight;
  }
  const now = Date.now();
  const lastSyncAt = await getLastSyncAt();
  if (now - lastSyncAt < MIN_SYNC_INTERVAL_MS) {
    const when = Math.max(lastSyncAt + MIN_SYNC_INTERVAL_MS, now + 1000);
    await createAlarm(DEBOUNCE_ALARM, { when });
    return null;
  }
  return syncNow();
}

async function setup(syncOnStart) {
  try {
    await ensurePeriodicAlarm();
  } catch (err) {
    console.warn(
      "[cookie-sync] failed to create periodic alarm:",
      err && err.message ? err.message : err,
    );
  }
  if (syncOnStart) {
    await maybeSync();
  }
}

function handleAlarm(alarm) {
  if (!alarm || (alarm.name !== PERIODIC_ALARM && alarm.name !== DEBOUNCE_ALARM)) {
    return;
  }
  maybeSync();
}

function handleCookieChanged(changeInfo) {
  const cookie = changeInfo && changeInfo.cookie;
  if (!cookie || !isRelevantDomain(cookie.domain)) {
    return;
  }
  maybeSync();
}

ext.runtime.onInstalled.addListener(() => {
  setup(true);
});

ext.runtime.onStartup.addListener(() => {
  setup(true);
});

ext.alarms.onAlarm.addListener(handleAlarm);
ext.cookies.onChanged.addListener(handleCookieChanged);

// Manual trigger for verification/troubleshooting from the service-worker
// DevTools console: cookieSyncNow().
globalThis.cookieSyncNow = syncNow;
