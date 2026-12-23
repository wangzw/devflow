// View registry. Remaining empty entries carry their stable keys and English
// message-key labels until their view work items replace them.

import { nowView } from "./views/now.js";

export const VIEWS = [
  nowView,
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
