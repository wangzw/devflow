// Theme switch shared by the dashboard pages. The choice lives in
// <html data-theme>, which shared/theme-boot.js sets before the first paint, and
// in localStorage; "system" means no attribute and no stored value.

import { onLocale, t } from "./i18n.js";

const STORAGE_KEY = "devflow.dashboard.theme";
const CHOICES = ["system", "light", "dark"];
const LABELS = { system: "Follow system", light: "Light", dark: "Dark" };

function writeStoredTheme(choice) {
  try {
    const storage = globalThis.localStorage;
    if (!storage) {
      return;
    }
    if (choice === "system") {
      storage.removeItem(STORAGE_KEY);
    } else {
      storage.setItem(STORAGE_KEY, choice);
    }
  } catch {
    // The choice then lasts for this page only.
  }
}

/** Returns "system", "light" or "dark" from <html data-theme>. */
export function themeChoice() {
  if (typeof document === "undefined" || !document.documentElement) {
    return "system";
  }
  const value = document.documentElement.getAttribute("data-theme");
  return value === "light" || value === "dark" ? value : "system";
}

/** Applies a choice to <html> and stores it; "system" clears both. */
export function setThemeChoice(choice) {
  const root = document.documentElement;
  if (choice === "light" || choice === "dark") {
    root.setAttribute("data-theme", choice);
    writeStoredTheme(choice);
  } else {
    root.removeAttribute("data-theme");
    writeStoredTheme("system");
  }
}

/**
 * Wires the three-button group: pressed state follows the current choice, a
 * click applies a choice, and names follow the interface language. Returns an
 * unmount function.
 */
export function mountThemeSwitch(group) {
  if (!group) {
    return () => {};
  }
  const buttons = () => Array.from(group.querySelectorAll("button[data-theme-choice]"));

  function render() {
    const current = themeChoice();
    group.setAttribute("aria-label", t("Theme"));
    for (const button of buttons()) {
      const choice = button.getAttribute("data-theme-choice");
      const label = t(LABELS[choice] || "");
      button.setAttribute("aria-pressed", String(choice === current));
      button.setAttribute("aria-label", label);
      button.setAttribute("title", label);
    }
  }

  function onClick(event) {
    const target = event.target;
    const button = target && typeof target.closest === "function"
      ? target.closest("button[data-theme-choice]")
      : null;
    if (!button || !group.contains(button)) {
      return;
    }
    const choice = button.getAttribute("data-theme-choice");
    if (!CHOICES.includes(choice)) {
      return;
    }
    setThemeChoice(choice);
    render();
  }

  function onPageShow(event) {
    if (event.persisted) {
      render();
    }
  }

  render();
  group.addEventListener("click", onClick);
  window.addEventListener("pageshow", onPageShow);
  const offLocale = onLocale(render);
  return () => {
    group.removeEventListener("click", onClick);
    window.removeEventListener("pageshow", onPageShow);
    offLocale();
  };
}
