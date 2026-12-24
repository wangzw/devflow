// View registry. An entry marked placeholder keeps its stable key and English
// message-key label and renders nothing until its view replaces it.

import { nowView } from "./views/now.js";

export const VIEWS = [
  nowView,
  {
    key: "work",
    label: "Work",
    placeholder: true,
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
    placeholder: true,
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
    placeholder: true,
    badge() {
      return null;
    },
    blocks() {
      return [];
    },
  },
];
