// View registry. An entry marked placeholder keeps its stable key and English
// message-key label and renders nothing until its view replaces it.

import { auditView } from "./views/audit.js";
import { nowView } from "./views/now.js";
import { statsView } from "./views/stats.js";
import { workView } from "./views/work.js";

export const VIEWS = [
  nowView,
  workView,
  auditView,
  statsView,
];
