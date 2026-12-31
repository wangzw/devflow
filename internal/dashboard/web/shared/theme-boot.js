// Sets the saved theme on the root element before the first paint. It is a
// classic script loaded without defer, so it runs while the head is parsed.
(() => {
  const STORAGE_KEY = "devflow.dashboard.theme";

  function apply() {
    let value = null;
    try {
      value = window.localStorage.getItem(STORAGE_KEY);
    } catch {
      value = null;
    }
    if (value === "light" || value === "dark") {
      document.documentElement.dataset.theme = value;
    } else {
      document.documentElement.removeAttribute("data-theme");
    }
  }

  apply();
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) {
      apply();
    }
  });
})();
