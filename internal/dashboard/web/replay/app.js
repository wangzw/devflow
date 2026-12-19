import { buildSearch, loadReplay, parseSearch, quickRange } from "./state.js";
import { createPlayback, renderTimeline } from "./timeline.js";
import { renderEvents } from "./events.js";
import { renderSessions } from "./sessions.js";

const FIXED_TEXT = {
  loading: "Loading...",
  ok: "",
  "no-project": "Choose a project",
  "no-projects": "No projects registered",
  stale: "Cannot reach the service",
};

const RANGE_DAYS = {
  "1d": 1,
  "7d": 7,
  "31d": 31,
};

const statusNode = document.getElementById("status");
const projectSelect = document.getElementById("replay-project");
const fromInput = document.getElementById("replay-from");
const toInput = document.getElementById("replay-to");
const rangeButtons = Array.from(document.querySelectorAll("[data-range]"));
const playButton = document.getElementById("replay-play");
const prevButton = document.getElementById("replay-prev");
const nextButton = document.getElementById("replay-next");
const speedSelect = document.getElementById("replay-speed");
const timelineInput = document.getElementById("replay-timeline");
const sessionFilter = document.getElementById("replay-session-filter");
const backLinkNode = document.getElementById("back-link");

let query = parseSearch(window.location.search);
let model = null;
let playback = null;
let loadSequence = 0;
let lastNow = null;
let sessionValue = "";

applyBackLink(query.project);
if (fromInput !== null && query.from !== "") {
  fromInput.value = query.from;
}
if (toInput !== null && query.to !== "") {
  toInput.value = query.to;
}
bindEvents();
void load();

function bindEvents() {
  if (projectSelect !== null) {
    projectSelect.addEventListener("change", () => {
      applyQuery({ project: projectSelect.value, from: query.from, to: query.to });
    });
  }
  if (fromInput !== null) {
    fromInput.addEventListener("change", () => {
      applyQuery({
        project: query.project,
        from: fromInput.value.trim(),
        to: toInput === null ? query.to : toInput.value.trim(),
      });
    });
  }
  if (toInput !== null) {
    toInput.addEventListener("change", () => {
      applyQuery({
        project: query.project,
        from: fromInput === null ? query.from : fromInput.value.trim(),
        to: toInput.value.trim(),
      });
    });
  }
  for (const button of rangeButtons) {
    button.addEventListener("click", () => {
      const days = RANGE_DAYS[button.dataset.range || ""];
      if (days === undefined) {
        return;
      }
      const now = lastNow instanceof Date ? lastNow : new Date();
      let range;
      try {
        range = quickRange(now, days);
      } catch {
        return;
      }
      if (fromInput !== null) {
        fromInput.value = range.from;
      }
      if (toInput !== null) {
        toInput.value = range.to;
      }
      applyQuery({ project: query.project, from: range.from, to: range.to });
    });
  }
  if (playButton !== null) {
    playButton.addEventListener("click", togglePlay);
  }
  if (prevButton !== null) {
    prevButton.addEventListener("click", () => {
      if (playback !== null) {
        playback.prev();
      }
    });
  }
  if (nextButton !== null) {
    nextButton.addEventListener("click", () => {
      if (playback !== null) {
        playback.next();
      }
    });
  }
  if (speedSelect !== null) {
    speedSelect.addEventListener("change", () => {
      if (playback === null) {
        return;
      }
      try {
        playback.setSpeed(Number(speedSelect.value));
      } catch {
        setSpeedSelect(playback.speedMinutes);
      }
    });
  }
  if (timelineInput !== null) {
    const seekFromTimeline = () => {
      if (playback === null || model === null) {
        return;
      }
      const offset = Number(timelineInput.value);
      if (!Number.isFinite(offset)) {
        return;
      }
      playback.seek(model.from.getTime() + offset);
    };
    timelineInput.addEventListener("input", seekFromTimeline);
    timelineInput.addEventListener("change", seekFromTimeline);
  }
  if (sessionFilter !== null) {
    sessionFilter.addEventListener("change", () => {
      sessionValue = sessionFilter.value;
      renderPlaybackView();
    });
  }
}

function applyQuery(next) {
  query = {
    project: next.project || "",
    from: next.from || "",
    to: next.to || "",
  };
  applyBackLink(query.project);
  writeURL(query);
  void load();
}

function writeURL(value) {
  const search = buildSearch(value);
  const path = window.location.pathname || "/replay/";
  const next = search === "" ? path : `${path}?${search}`;
  const current = window.location.pathname + window.location.search;
  if (current !== next) {
    window.history.replaceState(null, "", next);
  }
}

function applyBackLink(project) {
  if (backLinkNode === null) {
    return;
  }
  const href = project === "" ? "/" : `/?project=${encodeURIComponent(project)}`;
  if (backLinkNode.getAttribute("href") !== href) {
    backLinkNode.setAttribute("href", href);
  }
}

async function load() {
  const sequence = ++loadSequence;
  const requested = { ...query };
  stopPlayback();
  setStatus("loading", FIXED_TEXT.loading);
  let result;
  try {
    result = await loadReplay(requested);
  } catch {
    result = { ok: false, state: "stale", detail: "", projects: [] };
  }
  if (sequence !== loadSequence) {
    return;
  }
  if (!result.ok) {
    updateProjects(result.projects, requested.project, result.state);
    applyBackLink(requested.project);
    setStatus(result.state, statusText(result, requested.project));
    return;
  }
  model = result.model;
  if (result.model.now instanceof Date) {
    lastNow = result.model.now;
  }
  const match = canonicalProjectName(model.projects, requested.project);
  const currentProject = match !== "" ? match : requested.project;
  if (match !== "" && match !== requested.project) {
    query = { project: match, from: requested.from, to: requested.to };
    writeURL(query);
  }
  updateProjects(model.projects, currentProject, "ok");
  if (fromInput !== null) {
    fromInput.value = isoTime(model.from);
  }
  if (toInput !== null) {
    toInput.value = isoTime(model.to);
  }
  applyBackLink(currentProject);
  setStatus("ok", FIXED_TEXT.ok);
  setupSessionFilter(model);
  startPlayback(model);
}

function statusText(result, project) {
  if (result.state === "unknown-project") {
    return `Project ${project} is not registered`;
  }
  if (result.state === "invalid") {
    return result.detail || "";
  }
  return FIXED_TEXT[result.state] || "";
}

function setStatus(state, text) {
  if (statusNode === null) {
    return;
  }
  statusNode.dataset.state = state;
  statusNode.textContent = text;
}

function updateProjects(projects, selected, state) {
  if (projectSelect === null) {
    return;
  }
  const names = Array.isArray(projects)
    ? projects.filter((name) => typeof name === "string" && name !== "")
    : [];
  if (names.length === 0 && state === "stale") {
    return;
  }
  const placeholder = document.createElement("option");
  placeholder.value = "";
  placeholder.textContent = "Choose a project";
  const options = [placeholder];
  for (const name of names) {
    const option = document.createElement("option");
    option.value = name;
    option.textContent = name;
    options.push(option);
  }
  projectSelect.replaceChildren(...options);
  projectSelect.value = canonicalProjectName(names, selected);
}

function canonicalProjectName(projects, selected) {
  const wanted = typeof selected === "string" ? selected.toLowerCase() : "";
  if (wanted === "") {
    return "";
  }
  for (const name of Array.isArray(projects) ? projects : []) {
    if (typeof name === "string" && name !== "" && name.toLowerCase() === wanted) {
      return name;
    }
  }
  return "";
}

function isoTime(value) {
  return value instanceof Date && !Number.isNaN(value.getTime()) ? value.toISOString() : "";
}

function setupSessionFilter(nextModel) {
  if (sessionFilter === null) {
    return;
  }
  const names = [];
  for (const session of Array.isArray(nextModel.sessions) ? nextModel.sessions : []) {
    const name = session && typeof session.session === "string" ? session.session : "";
    if (name !== "" && !names.includes(name)) {
      names.push(name);
    }
  }
  const previous = sessionFilter.value || sessionValue || "";
  const all = document.createElement("option");
  all.value = "";
  all.textContent = "All sessions";
  const options = [all];
  for (const name of names) {
    const option = document.createElement("option");
    option.value = name;
    option.textContent = name;
    options.push(option);
  }
  sessionFilter.replaceChildren(...options);
  if (names.includes(previous)) {
    sessionFilter.value = previous;
    sessionValue = previous;
  } else {
    sessionFilter.value = "";
    sessionValue = "";
  }
}

function startPlayback(nextModel) {
  stopPlayback();
  playback = createPlayback(nextModel, { onChange: handlePlaybackChange });
  if (speedSelect !== null) {
    speedSelect.value = String(playback.speedMinutes);
  }
  if (timelineInput !== null) {
    const duration = Math.max(0, nextModel.to.getTime() - nextModel.from.getTime());
    timelineInput.min = "0";
    timelineInput.max = String(duration);
    timelineInput.step = "1";
    timelineInput.value = "0";
  }
  setPlayButton(playback.playing);
  renderPlaybackView();
}

function stopPlayback() {
  if (playback !== null) {
    playback.destroy();
    playback = null;
  }
  setPlayButton(false);
}

function togglePlay() {
  if (playback === null) {
    return;
  }
  if (playback.playing) {
    playback.pause();
  } else {
    playback.play();
  }
}

function handlePlaybackChange(snapshot) {
  setPlayButton(snapshot.playing);
  renderPlaybackView();
}

function setPlayButton(playing) {
  if (playButton === null) {
    return;
  }
  playButton.dataset.state = playing ? "playing" : "paused";
  playButton.textContent = playing ? "Pause" : "Play";
}

function setSpeedSelect(minutes) {
  if (speedSelect !== null) {
    speedSelect.value = String(minutes);
  }
}

function renderPlaybackView() {
  if (model === null || playback === null) {
    return;
  }
  const timeMs = playback.timeMs;
  renderTimeline(document, model, timeMs);
  renderEvents(document.getElementById("replay-events"), model, timeMs, sessionValue);
  renderSessions(document, model, timeMs, sessionValue);
  if (timelineInput !== null) {
    const offset = Math.round(timeMs - model.from.getTime());
    if (Number(timelineInput.value) !== offset) {
      timelineInput.value = String(offset);
    }
  }
}
