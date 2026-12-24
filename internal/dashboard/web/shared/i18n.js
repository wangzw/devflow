// Interface language state and explicit message lookup. English source text is
// the message key; the Chinese catalog maps each key to its translation. Only
// text the page itself produces goes through t()/tn(). Recorded content and
// service error details stay as plain strings.

import { ZH } from "./locale-zh.js";

const STORAGE_KEY = "devflow.dashboard.locale";
const GROUPED = new Intl.NumberFormat("en-US");
const listeners = new Set();
const missing = new Set();

function readStoredLocale() {
  try {
    const storage = globalThis.localStorage;
    return storage ? storage.getItem(STORAGE_KEY) : null;
  } catch {
    return null;
  }
}

function writeStoredLocale(value) {
  try {
    const storage = globalThis.localStorage;
    if (storage) {
      storage.setItem(STORAGE_KEY, value);
    }
  } catch {
    // The choice then lasts for this page only.
  }
}

function browserLanguage() {
  try {
    return typeof navigator !== "undefined" && typeof navigator.language === "string"
      ? navigator.language
      : "";
  } catch {
    return "";
  }
}

/**
 * Resolves the interface language from a saved choice and a browser language.
 * A saved "en" or "zh" wins; otherwise a browser language starting with "zh"
 * selects Chinese and everything else selects English.
 */
export function detectLocale(saved, browserLanguage) {
  if (saved === "zh" || saved === "en") {
    return saved;
  }
  return typeof browserLanguage === "string" && /^zh/i.test(browserLanguage) ? "zh" : "en";
}

let current = detectLocale(readStoredLocale(), browserLanguage());

export function locale() {
  return current;
}

/**
 * Switches the interface language, stores the choice, notifies listeners and
 * then updates <html lang>, also when a listener throws. A listener may update
 * <html lang> earlier with applyDocumentLanguage.
 */
export function setLocale(next) {
  current = next === "zh" ? "zh" : "en";
  writeStoredLocale(current);
  try {
    for (const listener of listeners) {
      listener(current);
    }
  } finally {
    applyDocumentLanguage();
  }
}

export function onLocale(listener) {
  if (typeof listener !== "function") {
    return () => {};
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function applyDocumentLanguage() {
  if (typeof document === "undefined" || !document.documentElement) {
    return;
  }
  document.documentElement.lang = current === "zh" ? "zh-CN" : "en";
}

/**
 * Translates an explicit English message key. Chinese uses the catalog when it
 * has the key and otherwise falls back to English and records the key.
 */
export function t(source, params) {
  if (typeof source !== "string") {
    return source;
  }
  let template = source;
  if (current === "zh") {
    if (Object.prototype.hasOwnProperty.call(ZH, source)) {
      template = ZH[source];
    } else {
      missing.add(source);
    }
  }
  return fill(template, params);
}

function fill(template, params) {
  if (params === null || typeof params !== "object") {
    return template;
  }
  return template.replace(/\{(\w+)\}/g, (match, name) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : match,
  );
}

/**
 * Translates an English message that has another meaning elsewhere on the
 * pages. The catalog key is "context|source"; English shows source.
 */
export function tc(context, source, params) {
  if (typeof source !== "string") {
    return source;
  }
  const key = `${context}|${source}`;
  let template = source;
  if (current === "zh") {
    if (Object.prototype.hasOwnProperty.call(ZH, key)) {
      template = ZH[key];
    } else {
      missing.add(key);
    }
  }
  return fill(template, params);
}

/**
 * Translates a counted message. English picks one for 1 and many otherwise;
 * Chinese always selects the many source key, whose catalog entry is the
 * single Chinese form. The count is provided as {n}.
 */
export function tn(count, one, many, params) {
  const source = current === "zh" || count !== 1 ? many : one;
  const values = {
    n: GROUPED.format(count),
    ...(params !== null && typeof params === "object" ? params : {}),
  };
  return t(source, values);
}

/**
 * Returns the Chinese message keys looked up without a translation so far.
 */
export function missingKeys() {
  return new Set(missing);
}
