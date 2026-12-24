// View registry. An entry marked placeholder keeps its stable key and English
// message-key label and renders nothing until its view replaces it.

import { nowView } from "./views/now.js";
import { workView } from "./views/work.js";

export const VIEWS = [
  nowView,
  workView,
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
