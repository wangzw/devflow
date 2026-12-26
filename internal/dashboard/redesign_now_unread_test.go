package dashboard

import "testing"

// TestRedesignNowUnreadModel checks how the model reads the unread fields of a
// session: the normalized counts and times, the strict ten-minute rule for
// notifications not offered, measured from the response's now, and the wake
// values it keeps.
func TestRedesignNowUnreadModel(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModelTestPage(t, "UTC")
	evaluateRedesignModelChecks(t, ctx, `
const nowIso = "2026-12-20T12:00:00Z";
const nowMs = Date.parse(nowIso);
const minute = 60000;
const at = (offset) => new Date(nowMs + offset).toISOString();
const session = (name, extra) => ({
  name, owner_units: [], assignee_units: [], waits: [],
  last_recorded: null, registered_at: at(-60 * minute), last_received: at(-minute),
  no_telemetry_received: false,
  unread: 0, oldest_unread_at: null, oldest_unoffered_at: null,
  ...extra,
});
const raw = {
  now: nowIso, projects: ["p"], waiting: [], active: { tasks: [], units: [] },
  anomalies: [], stats: [], finished: [], decisions: [],
  sessions: [
    session("reader", { unread: 3, oldest_unread_at: at(-15 * minute), wake: "subscription" }),
    session("edge", { unread: 1, oldest_unread_at: at(-10 * minute), oldest_unoffered_at: at(-10 * minute) }),
    session("late", {
      unread: 1, oldest_unread_at: at(-10 * minute - 1000), oldest_unoffered_at: at(-10 * minute - 1000),
      wake: "bogus",
    }),
    session("future", { unread: 1, oldest_unread_at: at(minute), oldest_unoffered_at: at(minute) }),
    session("odd", { unread: "2.9", oldest_unread_at: "not-a-time", oldest_unoffered_at: 12345 }),
    session("negative", { unread: -4, oldest_unoffered_at: "" }),
  ],
};
const model = mod.buildModel(raw, "", {}, { now: nowMs + 60 * minute });
eq(model.now, nowMs, "the response's now is the base, not options.now");
eq(model.sessions.map((entry) => entry.name), ["late", "reader", "edge", "future", "odd", "negative"],
  "the overdue session sorts first and the others keep their order");
const fields = (name) => {
  const entry = model.sessions.find((item) => item.name === name);
  return [entry.unread, entry.oldestUnreadAt, entry.oldestUnofferedAt, entry.unofferedOverdue, entry.flagged];
};
eq(fields("reader"), [3, nowMs - 15 * minute, null, false, false],
  "unread with nothing waiting to be offered is not flagged");
eq(fields("edge"), [1, nowMs - 10 * minute, nowMs - 10 * minute, false, false],
  "exactly ten minutes not offered is not flagged");
eq(fields("late"), [1, nowMs - 10 * minute - 1000, nowMs - 10 * minute - 1000, true, true],
  "ten minutes and one second not offered is flagged");
eq(fields("future"), [1, nowMs + minute, nowMs + minute, false, false],
  "a time after now is not flagged");
eq(fields("odd"), [2, null, null, false, false], "invalid times are null and the count is floored");
eq(fields("negative"), [0, null, null, false, false], "a negative count is zero and an empty time null");
eq(model.sessions[0].reasons, [{ key: "Notifications not offered for over 10m", params: {} }],
  "the overdue session carries the visible reason");
eq([model.sessions[1].wake, model.sessions[0].wake], ["subscription", undefined],
  "wake subscription is kept and an unknown wake dropped");
`)
}

// TestRedesignNowUnread checks the unread item of a session card, the reason
// tag of a session whose notifications were not offered for over ten minutes,
// and both after switching to Chinese.
func TestRedesignNowUnread(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const seen = { last_recorded: at(-60), last_received: at(-60) };
  const sessions = [
    mkSession("reader", {
      ...seen, last_queried_at: at(-120), wake: "subscription",
      unread: 2, oldest_unread_at: at(-900),
    }),
    mkSession("idle", { ...seen, wake: "bogus" }),
    mkSession("stuck", {
      ...seen, unread: 1, oldest_unread_at: at(-900), oldest_unoffered_at: at(-720),
    }),
  ];
  const h = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"], sessions }) }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("sessions");
  const card = (name) => panel.querySelector('article.session[data-key="session:' + name + '"]');
  const meta = (name) => card(name).querySelector(".session-meta");
  const flags = (name) => Array.from(card(name).querySelectorAll(".session-flags .tag"))
    .map((node) => node.textContent);
  const rows = (name) => Array.from(meta(name).querySelectorAll(".detail-row"))
    .map((row) => [row.querySelector("dt").textContent, row.querySelector("dd").textContent]);
  const unreadTime = () => {
    const times = meta("reader").querySelectorAll("time");
    const node = times[times.length - 1];
    return [node.getAttribute("datetime"), node.getAttribute("title"), node.textContent];
  };

  eq(Array.from(panel.querySelectorAll("article.session")).map((node) => node.getAttribute("data-key")),
    ["session:stuck", "session:reader", "session:idle"], "the overdue session comes first");
  eq(panel.querySelector(".panel-aside .tag").textContent, "1 flagged", "the overdue session is counted");
  eq([card("stuck").getAttribute("data-tone"), Boolean(card("stuck").querySelector(".session-head .icon-alert"))],
    ["warn", true], "the overdue card is amber with the alert icon");
  eq(flags("stuck"), ["Notifications not offered for over 10m"], "the overdue card names its reason");
  eq(rows("reader"),
    [["Telemetry", "1m ago"], ["Last queried", "2m ago"], ["Wake", "subscription"], ["Unread", "2, oldest 15m ago"]],
    "unread follows wake and gives the oldest time");
  eq(unreadTime(), [at(-900), "2026-12-20 11:45:00 UTC+00:00", "15m ago"],
    "the oldest unread time element");
  eq([rows("idle"), meta("idle").querySelectorAll("time").length],
    [[["Telemetry", "1m ago"], ["Unread", "0"]], 1], "no unread shows the count alone and an unknown wake is omitted");

  i18n.setLocale("zh");
  await h.flush();
  eq(rows("reader"),
    [["遥测", "1 分钟前"], ["最近查询", "2 分钟前"], ["唤醒", "subscription"], ["未读", "2，最早 15 分钟前"]],
    "Chinese unread text keeps the wake value as sent");
  eq(unreadTime(), [at(-900), "2026-12-20 11:45:00 UTC+00:00", "15 分钟前"],
    "Chinese rewrites the relative time and keeps the full local time");
  eq(rows("idle"), [["遥测", "1 分钟前"], ["未读", "0"]], "Chinese zero unread");
  eq(flags("stuck"), ["超过 10 分钟未交出通知"], "Chinese reason tag");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing keys");
  i18n.setLocale("en");
  await h.cleanup();
`)
}
