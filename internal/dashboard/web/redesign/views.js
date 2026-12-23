// View registry. Each entry is replaced by its view work item (#754-#757).
// The empty entries carry the four stable keys and English message-key labels
// so the header can navigate and write the address before views exist.

export const VIEWS = [
  {
    key: "now",
    label: "Now",
    badge() {
      return null;
    },
    blocks() {
      return [];
    },
  },
  {
    key: "work",
    label: "Work",
    badge() {
      return null;
    },
    blocks() {
      return [];
    },
  },
  {
    key: "audit",
    label: "Audit",
    badge() {
      return null;
    },
    blocks() {
      return [];
    },
  },
  {
    key: "stats",
    label: "Stats",
    badge() {
      return null;
    },
    blocks() {
      return [];
    },
  },
];
