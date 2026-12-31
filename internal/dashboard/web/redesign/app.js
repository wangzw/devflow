// Entry: prepares the interface language and starts the dashboard controller.

import { applyDocumentLanguage } from "/shared/i18n.js";
import { mountThemeSwitch } from "/shared/theme.js";
import { createController } from "./kernel.js";

applyDocumentLanguage();
const controller = createController();
controller.start();
mountThemeSwitch(document.getElementById("theme"));
