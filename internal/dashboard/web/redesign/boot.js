(() => {
  "use strict";

  const RELOAD_STORAGE_KEY = "devflow.dashboard.redesign.last-reload-at";
  const RELOAD_MIN_INTERVAL_MS = 60000;
  const INCOMPLETE_MESSAGE = "The page did not load completely; it will reload automatically";

  let i18n = null;
  let reloadTimer = 0;

  function setIncomplete() {
    const status = document.getElementById("status");
    const label = status !== null ? status.querySelector(".status-text") : null;
    if (label !== null) {
      const message = i18n !== null ? i18n.t(INCOMPLETE_MESSAGE) : INCOMPLETE_MESSAGE;
      status.dataset.state = "incomplete";
      label.textContent = message;
      status.title = message;
    }
    scheduleReload();
  }

  function scheduleReload() {
    let storage;
    try {
      storage = window.sessionStorage;
      if (!storage) {
        return;
      }
    } catch (_) {
      return;
    }
    const now = Date.now();
    let lastAt = null;
    try {
      const raw = storage.getItem(RELOAD_STORAGE_KEY);
      if (raw !== null && raw !== "") {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed <= now) {
          lastAt = parsed;
        }
      }
    } catch (_) {
      return;
    }
    if (lastAt !== null && now - lastAt < RELOAD_MIN_INTERVAL_MS) {
      if (reloadTimer === 0) {
        const remaining = RELOAD_MIN_INTERVAL_MS - (now - lastAt);
        reloadTimer = window.setTimeout(() => {
          reloadTimer = 0;
          reloadNow(storage);
        }, remaining);
      }
      return;
    }
    reloadNow(storage);
  }

  function reloadNow(storage) {
    try {
      storage.setItem(RELOAD_STORAGE_KEY, String(Date.now()));
    } catch (_) {
      return;
    }
    window.location.reload();
  }

  async function start() {
    try {
      i18n = await import("/shared/i18n.js");
      i18n.applyDocumentLanguage();
    } catch (_) {
      setIncomplete();
      return;
    }
    try {
      await import("./app.js");
    } catch (_) {
      setIncomplete();
    }
  }

  start();
})();
