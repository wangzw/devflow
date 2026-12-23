package dashboard

import (
	"context"
	"strings"
	"testing"
)

type redesignPatchCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

// openRedesignPatchTestPage serves the embedded web files from a blank page so
// patch tests can drive the renderer without the shell starting any requests.
func openRedesignPatchTestPage(t *testing.T) context.Context {
	t.Helper()
	return openRedesignModelTestPage(t, "UTC")
}

func evaluateRedesignPatchChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const prefix = `(async () => {
  const failures = [];
  let checks = 0;
  const check = (condition, message) => {
    checks += 1;
    if (!condition) failures.push(message);
  };
  const eq = (actual, expected, message) => {
    checks += 1;
    const a = JSON.stringify(actual);
    const b = JSON.stringify(expected);
    if (a !== b) failures.push(message + ": got " + a + ", expected " + b);
  };
  const patch = await import("/redesign/patch.js");
  const ui = await import("/shared/ui.js");
  const i18n = await import("/shared/i18n.js");
  i18n.setLocale("en");
  const waitTurn = () => new Promise((resolve) => setTimeout(resolve, 0));
  const makeRoot = (id) => {
    const root = document.createElement("div");
    root.id = id;
    document.body.appendChild(root);
    return root;
  };
  const observe = (root) => {
    const records = [];
    const observer = new MutationObserver((batch) => {
      for (const record of batch) records.push(record);
    });
    observer.observe(root, { subtree: true, childList: true, attributes: true, characterData: true });
    return {
      records,
      async flush() {
        await waitTurn();
        for (const record of observer.takeRecords()) records.push(record);
      },
      stop() {
        observer.disconnect();
      },
    };
  };
`
	const suffix = `
  i18n.setLocale("en");
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignPatchCheckResult](t, ctx, prefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("patch checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("patch test evaluated zero checks")
	}
}

func TestRedesignRenderer(t *testing.T) {
	t.Run("source boundaries", func(t *testing.T) {
		source := readSharedWebFile(t, "redesign/patch.js")
		if strings.TrimSpace(source) == "" {
			t.Fatal("redesign/patch.js is empty")
		}
		for _, forbidden := range []string{
			"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "DOMParser",
			"fetch(", "XMLHttpRequest", "localStorage", "sessionStorage", "setInterval", "setTimeout",
			"cloneNode", "MutationObserver",
		} {
			if strings.Contains(source, forbidden) {
				t.Errorf("redesign/patch.js contains forbidden API %q", forbidden)
			}
		}
		for _, want := range []string{
			"export function stableSignature", "export function createUiStore",
			"export function createRenderer", "devflow:render-commit",
			"data-block-key", "data-render-key", "data-focus-key", "data-state-key", "data-scroll-key",
		} {
			if !strings.Contains(source, want) {
				t.Errorf("redesign/patch.js missing %q", want)
			}
		}
	})

	ctx := openRedesignPatchTestPage(t)

	t.Run("exports signature and ui store", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  eq(Object.keys(patch).sort(), ["createRenderer", "createUiStore", "stableSignature"], "patch exports");
  eq(patch.stableSignature({ b: 1, a: { d: 2, c: [3, { z: 1, y: undefined }] } }),
    '{"a":{"c":[3,{"y":null,"z":1}],"d":2},"b":1}', "canonical sorted signature");
  eq(patch.stableSignature({ a: 1, b: 2 }), patch.stableSignature({ b: 2, a: 1 }), "key order independent");
  eq(patch.stableSignature({ n: Number.NaN, x: Infinity }), '{"n":"NaN","x":"Infinity"}', "non-finite numbers");
  eq(patch.stableSignature([1, null, "x"]), '[1,null,"x"]', "array signature");
  const store = patch.createUiStore({ pager: ["x"], open: true });
  eq(store.get("pager", 0), ["x"], "ui initial get");
  eq(store.get("missing", 7), 7, "ui fallback get");
  check(store.has("open"), "ui has initial key");
  store.set("pager:demo", 4);
  eq(store.get("pager:demo", 0), 4, "ui set/get pager");
  store.delete("open");
  check(!store.has("open"), "ui delete");
  const fromMap = patch.createUiStore(new Map([["pager:list", 5]]));
  eq(fromMap.get("pager:list", 0), 5, "ui store from Map");
`)
	})

	t.Run("unchanged data and advancing clock skip all DOM work", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-unchanged");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const builds = { a: 0, b: 0 };
  const view = {
    key: "unchanged",
    blocks(model, context) {
      return [
        {
          key: "a",
          signature: patch.stableSignature({ text: model.text }),
          build: () => {
            builds.a += 1;
            return ui.h("section", { class: "block-a" }, ui.h("p", null, model.text));
          },
        },
        {
          key: "b",
          signature: patch.stableSignature({ count: model.count, locale: context.locale }),
          build: () => {
            builds.b += 1;
            return ui.h("section", { class: "block-b" }, ui.h("span", null, "count " + model.count));
          },
        },
      ];
    },
  };
  const context = { ui: store, locale: "en" };
  const first = renderer.render(view, { text: "hello", count: 2 }, context);
  eq(first.ok, true, "first render ok");
  eq(first.changed, true, "first render changed");
  eq(builds, { a: 1, b: 1 }, "first render builds once");
  const blockA = root.querySelector('[data-block-key="a"]');
  const blockB = root.querySelector('[data-block-key="b"]');
  eq(blockA.getAttribute("data-render-key"), "block:a", "block render key");
  eq(blockB.getAttribute("data-render-key"), "block:b", "second block render key");
  const observer = observe(root);
  let creates = 0;
  let clones = 0;
  const originalCreate = document.createElement;
  const originalCreateNS = document.createElementNS;
  const originalClone = Node.prototype.cloneNode;
  document.createElement = function(...args) { creates += 1; return originalCreate.apply(document, args); };
  document.createElementNS = function(...args) { creates += 1; return originalCreateNS.apply(document, args); };
  Node.prototype.cloneNode = function(...args) { clones += 1; return originalClone.apply(this, args); };
  let sameResult;
  let clockResult;
  try {
    sameResult = renderer.render(view, { text: "hello", count: 2 }, { ui: store, locale: "en", now: 1000 });
    clockResult = renderer.render(view, { text: "hello", count: 2, now: 2500 }, { ui: store, locale: "en", now: 2500 });
  } finally {
    document.createElement = originalCreate;
    document.createElementNS = originalCreateNS;
    Node.prototype.cloneNode = originalClone;
  }
  await observer.flush();
  observer.stop();
  eq(sameResult, { ok: true, changed: false }, "same data result");
  eq(clockResult, { ok: true, changed: false }, "clock advance result");
  eq(builds, { a: 1, b: 1 }, "build skipped when signature unchanged");
  eq(creates, 0, "no createElement/createElementNS on unchanged render");
  eq(clones, 0, "no cloneNode on unchanged render");
  eq(observer.records.length, 0, "no MutationObserver records on unchanged render");
  check(root.querySelector('[data-block-key="a"]') === blockA, "block a node ref preserved");
  check(root.querySelector('[data-block-key="b"]') === blockB, "block b node ref preserved");
  root.remove();
`)
	})

	t.Run("changed block only updates changed spots and reuses keyed nodes", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-partial");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const builds = { stable: 0, cards: 0 };
  const view = {
    key: "partial",
    blocks(model) {
      return [
        {
          key: "stable",
          signature: patch.stableSignature({ fixed: true }),
          build: () => {
            builds.stable += 1;
            return ui.h("section", { class: "stable" }, ui.h("h2", null, "Stable"));
          },
        },
        {
          key: "cards",
          signature: patch.stableSignature({
            title: model.title,
            tone: model.tone,
            cards: model.cards,
            segments: model.segments,
          }),
          build: () => {
            builds.cards += 1;
            return ui.h("section", { class: "cards", "data-tone": model.tone },
              ui.h("h2", null, model.title),
              ui.h("div", { class: "card-list" },
                model.cards.map((card) => ui.h("article", {
                  class: "card",
                  "data-render-key": "card:" + card.id,
                  title: card.title,
                }, ui.h("span", { class: "card-text" }, card.text)))
              ),
              ui.h("div", { class: "progress", "data-render-key": "progress:root" },
                model.segments.map((segment) => ui.h("i", {
                  class: "progress-seg",
                  "data-render-key": "seg:" + segment.id,
                  data: { stage: segment.stage },
                  title: segment.title,
                  vars: { "--share": String(segment.count) },
                }))
              )
            );
          },
        },
      ];
    },
  };
  const model1 = {
    title: "Title",
    tone: "idle",
    cards: [
      { id: 1, text: "one", title: "A" },
      { id: 2, text: "two", title: "B" },
      { id: 3, text: "three", title: "C" },
    ],
    segments: [
      { id: "s1", stage: "done", count: 2, title: "2 done" },
      { id: "s2", stage: "queued", count: 1, title: "1 queued" },
    ],
  };
  const context = { ui: store, locale: "en" };
  const first = renderer.render(view, model1, context);
  eq(first.ok, true, "first build ok");
  const stableNode = root.querySelector('[data-block-key="stable"]');
  const cardsNode = root.querySelector('[data-block-key="cards"]');
  const cardsTitle = cardsNode.querySelector("h2");
  const cardsTitleText = cardsTitle.firstChild;
  const cardNodes = Array.from(cardsNode.querySelectorAll(".card"));
  const cardTextNodes = cardNodes.map((node) => node.querySelector(".card-text").firstChild);
  const segNodes = Array.from(cardsNode.querySelectorAll(".progress-seg"));
  const before = root.innerHTML;
  const observer = observe(root);
  const model2 = {
    title: "Title",
    tone: "warn",
    cards: [
      { id: 1, text: "one", title: "A" },
      { id: 2, text: "TWO", title: "B2" },
      { id: 3, text: "three", title: "C" },
    ],
    segments: [
      { id: "s1", stage: "done", count: 3, title: "3 done" },
      { id: "s2", stage: "queued", count: 1, title: "1 queued" },
    ],
  };
  const second = renderer.render(view, model2, context);
  await observer.flush();
  const records = observer.records.slice();
  observer.stop();
  eq(second, { ok: true, changed: true }, "changed render result");
  eq(builds, { stable: 1, cards: 2 }, "only changed block built");
  check(root.querySelector('[data-block-key="stable"]') === stableNode, "stable block node reused");
  check(root.querySelector('[data-block-key="cards"]') === cardsNode, "changed block root reused");
  check(cardsNode.querySelector("h2") === cardsTitle, "heading node reused");
  check(cardsNode.querySelector("h2").firstChild === cardsTitleText, "unchanged text node not replaced");
  check(cardsTitle.textContent === "Title", "heading text unchanged");
  const afterCards = Array.from(cardsNode.querySelectorAll(".card"));
  eq(afterCards.length, 3, "card count unchanged");
  check(afterCards[0] === cardNodes[0] && afterCards[1] === cardNodes[1] && afterCards[2] === cardNodes[2], "card nodes reused");
  check(afterCards[0].querySelector(".card-text").firstChild === cardTextNodes[0], "untouched card text node reused");
  check(afterCards[2].querySelector(".card-text").firstChild === cardTextNodes[2], "other untouched card text node reused");
  check(afterCards[1].querySelector(".card-text").firstChild === cardTextNodes[1], "changed card text node updated in place");
  eq(afterCards[1].querySelector(".card-text").textContent, "TWO", "changed card text");
  eq(afterCards[1].getAttribute("title"), "B2", "changed card attribute");
  eq(afterCards[0].getAttribute("title"), "A", "unchanged card attribute");
  const afterSegs = Array.from(cardsNode.querySelectorAll(".progress-seg"));
  check(afterSegs[0] === segNodes[0] && afterSegs[1] === segNodes[1], "progress segment nodes reused");
  eq(afterSegs[0].getAttribute("title"), "3 done", "changed segment title");
  eq(afterSegs[0].style.getPropertyValue("--share"), "3", "changed segment var");
  eq(afterSegs[1].getAttribute("title"), "1 queued", "unchanged segment title");
  eq(afterSegs[1].style.getPropertyValue("--share"), "1", "unchanged segment var");
  eq(cardsNode.getAttribute("data-tone"), "warn", "changed block attribute");
  check(records.every((record) => stableNode !== record.target && !stableNode.contains(record.target)), "no mutation inside unchanged block");
  const untouched = new Set([cardNodes[0], cardNodes[2], segNodes[1]]);
  check(records.every((record) => !untouched.has(record.target)), "unchanged cards and segments carry no mutation records");
  check(records.every((record) => record.type !== "childList"), "no child insertions or removals in changed block");
  check(root.innerHTML.includes("TWO") && !root.innerHTML.includes('title="B"'), "changed text and attrs updated");
  check(before !== root.innerHTML, "DOM reflects new model");
  root.remove();
`)
	})

	t.Run("locale switch updates affected blocks and preserves ui state", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-locale");
  const store = patch.createUiStore({ open: true, filter: "user", selected: "unit-2", "pager:demo": 4 });
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const builds = { static: 0, locale: 0 };
  const items = [1, 2, 3, 4, 5, 6].map((id) => ({ id: id, label: "Item " + id }));
  const view = {
    key: "locale",
    blocks(model, context) {
      const label = i18n.t("Now");
      return [
        {
          key: "static",
          signature: patch.stableSignature({ static: true }),
          build: () => {
            builds.static += 1;
            return ui.h("section", { class: "static" }, ui.h("span", null, "static"));
          },
        },
        {
          key: "locale",
          signature: patch.stableSignature({
            locale: context.locale,
            label: label,
            open: Boolean(store.get("open", false)),
            filter: store.get("filter", "all"),
            selected: store.get("selected", ""),
            pager: store.get("pager:demo", 0),
            more: i18n.t("Show {n} more", { n: 1 }),
          }),
          build: () => {
            builds.locale += 1;
            return ui.h("section", { class: "locale" },
              ui.h("h2", { "data-render-key": "locale:title" }, label),
              ui.disclosure(store, "open", "Details", () => ui.h("p", null, i18n.t("Now")), { label: "Details" }),
              ui.h("button", {
                type: "button",
                class: "filter",
                "data-focus-key": "filter:user",
                "data-render-key": "locale:filter",
                "aria-pressed": store.get("filter", "all") === "user" ? "true" : "false",
              }, i18n.t("Now")),
              ui.h("span", {
                class: "selected",
                "data-focus-key": "selected:item",
                "data-render-key": "locale:selected",
                tabindex: "0",
              }, String(store.get("selected", "none"))),
              ui.pager(store, "demo", items, (item) => ui.h("div", {
                class: "row",
                "data-render-key": "item:" + item.id,
              }, item.label), 2, 2)
            );
          },
        },
      ];
    },
  };
  const context = { ui: store, locale: "en" };
  const first = renderer.render(view, {}, context);
  eq(first.ok, true, "locale baseline ok");
  const staticNode = root.querySelector('[data-block-key="static"]');
  const localeNode = root.querySelector('[data-block-key="locale"]');
  const title = localeNode.querySelector("h2");
  const disclosure = localeNode.querySelector("details");
  const filter = localeNode.querySelector(".filter");
  const selected = localeNode.querySelector(".selected");
  const pagerRows = Array.from(localeNode.querySelectorAll(".pager .row"));
  eq(pagerRows.length, 4, "pager shows stored count");
  eq(disclosure.open, true, "disclosure starts open from ui");
  const filterText = filter.textContent;
  const selectedText = selected.firstChild;
  filter.focus();
  const range = document.createRange();
  range.setStart(selectedText, 1);
  range.setEnd(selectedText, 5);
  const selection = window.getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
  i18n.setLocale("zh");
  const second = renderer.render(view, {}, { ui: store, locale: "zh" });
  eq(second.ok, true, "locale switch ok");
  eq(builds, { static: 1, locale: 2 }, "locale switch builds only locale block");
  check(root.querySelector('[data-block-key="static"]') === staticNode, "unaffected block node reused");
  check(root.querySelector('[data-block-key="locale"]') === localeNode, "locale block root reused");
  check(localeNode.querySelector("h2") === title, "locale title element reused");
  eq(title.textContent, i18n.t("Now"), "title translated");
  check(title.textContent !== "Now", "title changed to Chinese");
  eq(filter.textContent, i18n.t("Now"), "filter translated");
  check(filter.textContent !== filterText, "filter text changed");
  check(localeNode.querySelector(".filter") === filter, "filter node reused");
  eq(filter.getAttribute("aria-pressed"), "true", "filter selection preserved");
  eq(store.get("filter", ""), "user", "filter ui preserved");
  check(localeNode.querySelector("details") === disclosure, "disclosure node reused");
  eq(disclosure.open, true, "disclosure open preserved");
  eq(store.get("open", false), true, "open ui preserved");
  const selectedAfter = localeNode.querySelector(".selected");
  check(selectedAfter === selected, "selected node reused");
  eq(selectedAfter.textContent, "unit-2", "selected value preserved");
  check(document.activeElement === filter, "focus preserved across locale switch");
  eq(selection.anchorOffset, 1, "selection anchor preserved on locale switch");
  eq(selection.focusOffset, 5, "selection focus preserved on locale switch");
  check(selection.anchorNode && selection.anchorNode.nodeValue === "unit-2", "selection boundary preserved on locale switch");
  const pagerAfter = Array.from(localeNode.querySelectorAll(".pager .row"));
  eq(pagerAfter.length, 4, "pager shown count preserved across locale switch");
  check(pagerAfter[0] === pagerRows[0], "pager row node reused across locale switch");
  eq(store.get("pager:demo", 0), 4, "pager ui preserved");
  check(localeNode.querySelector(".pager-more") !== null, "pager control remains while rows hidden");
  check(localeNode.querySelector(".pager-more").textContent.includes(i18n.t("Show {n} more", { n: 2 })), "pager button text translated");
  root.remove();
`)
	})

	t.Run("state focus details scroll selection and aria preserved", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-state");
  const spacer = document.createElement("div");
  spacer.style.height = "3000px";
  spacer.style.width = "10px";
  document.body.appendChild(spacer);
  window.scrollTo(0, 0);
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const view = {
    key: "state",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({
          variant: model.variant,
          label: model.label,
          detail: model.detail,
          table: model.table,
          selection: model.selectionText,
        }),
        build: () => {
          const tag = model.variant === 2 ? "article" : "section";
          return ui.h(tag, { class: "state-block" },
            ui.h("button", {
              type: "button",
              "data-focus-key": "state:focus",
              "data-state-key": "state:toggle",
              "aria-expanded": "true",
            }, model.label),
            ui.h("details", { "data-state-key": "state:details", class: "disclosure" },
              ui.h("summary", { "data-focus-key": "state:summary" }, "State details"),
              ui.h("p", null, model.detail)
            ),
            ui.h("details", { "data-key": "trend:table", class: "trend-details" },
              ui.h("summary", { "data-focus-key": "table:summary" }, "Data table"),
              ui.h("p", null, model.table)
            ),
            ui.h(model.variant === 2 ? "article" : "div", { class: "scroll-wrap", "data-render-key": "state:wrapper" },
              ui.h("div", {
                "data-scroll-key": "state:scroll",
                style: "width:100px;height:80px;overflow:auto",
              }, ui.h("div", { style: "width:400px;height:400px" },
                model.variant === 3 ? null : ui.h("span", { "data-render-key": "state:sel" }, model.selectionText)
              ))
            )
          );
        },
      }];
    },
  };
  const model = { variant: 1, label: "Focus me", detail: "detail one", table: "row one", selectionText: "selected text" };
  const context = { ui: store, locale: "en" };
  const first = renderer.render(view, model, context);
  eq(first.ok, true, "state baseline ok");
  const oldBlock = root.querySelector('[data-block-key="main"]');
  eq(oldBlock.tagName, "SECTION", "initial block root tag");
  const oldButton = oldBlock.querySelector('[data-focus-key="state:focus"]');
  const details = oldBlock.querySelector('details[data-state-key="state:details"]');
  const tableDetails = oldBlock.querySelector('details[data-key="trend:table"]');
  const scroller = oldBlock.querySelector('[data-scroll-key="state:scroll"]');
  details.open = true;
  tableDetails.open = true;
  oldButton.setAttribute("aria-expanded", "false");
  scroller.scrollLeft = 37;
  scroller.scrollTop = 41;
  const savedLeft = scroller.scrollLeft;
  const savedTop = scroller.scrollTop;
  check(savedLeft > 0 && savedTop > 0, "scroll container can be scrolled before commit");
  const selectedNode = oldBlock.querySelector('[data-render-key="state:sel"]').firstChild;
  const range = document.createRange();
  range.setStart(selectedNode, 1);
  range.setEnd(selectedNode, 4);
  const selection = window.getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
  oldButton.focus();
  window.scrollTo(0, 220);
  const savedWindowY = window.scrollY;
  check(savedWindowY > 0, "window can be scrolled before commit");
  const second = renderer.render(view, { ...model, variant: 2 }, context);
  eq(second.ok, true, "state second render ok");
  const newBlock = root.querySelector('[data-block-key="main"]');
  eq(newBlock.tagName, "ARTICLE", "new block root built");
  check(newBlock !== oldBlock, "rebuilt block root is new");
  check(document.activeElement && document.activeElement.getAttribute("data-focus-key") === "state:focus", "focus key restored");
  eq(newBlock.querySelector('[data-focus-key="state:focus"]').getAttribute("aria-expanded"), "false", "aria-expanded preserved");
  eq(newBlock.querySelector('details[data-state-key="state:details"]').open, true, "state-key details open preserved");
  eq(newBlock.querySelector('details[data-key="trend:table"]').open, true, "data-key details open preserved");
  const newScroller = newBlock.querySelector('[data-scroll-key="state:scroll"]');
  eq(newScroller.scrollLeft, savedLeft, "internal scrollLeft preserved on new node");
  eq(newScroller.scrollTop, savedTop, "internal scrollTop preserved on new node");
  eq(window.scrollY, savedWindowY, "window scroll preserved");
  const restoredSelection = window.getSelection();
  eq(restoredSelection.anchorOffset, 1, "selection anchor offset restored");
  eq(restoredSelection.focusOffset, 4, "selection focus offset restored");
  eq(restoredSelection.anchorNode.nodeValue, "selected text", "selection anchor node resolved by key");
  // Deleting the selected subtree clears the selection instead of leaving it on a removed node.
  const secondSel = newBlock.querySelector('[data-render-key="state:sel"]').firstChild;
  const range2 = document.createRange();
  range2.setStart(secondSel, 0);
  range2.setEnd(secondSel, 3);
  restoredSelection.removeAllRanges();
  restoredSelection.addRange(range2);
  const third = renderer.render(view, { ...model, variant: 3 }, context);
  eq(third.ok, true, "state third render ok");
  const cleared = window.getSelection();
  eq(cleared.rangeCount, 0, "selection cleared when selected node is removed");
  window.scrollTo(0, 0);
  spacer.remove();
  root.remove();
`)
	})

	t.Run("commit event and rollback on injected DOM failure", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-rollback");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let events = 0;
  let eventTarget = null;
  const onCommit = (event) => { events += 1; eventTarget = event.target; };
  document.addEventListener("devflow:render-commit", onCommit);
  const builds = { main: 0 };
  const view = {
    key: "rollback",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, label: model.label, rows: model.rows }),
        build: () => {
          builds.main += 1;
          return ui.h("section", { class: "v" + model.version, "data-tone": model.tone },
            ui.h("button", { type: "button", "data-focus-key": "rollback:focus" }, model.label),
            ui.h("details", { "data-state-key": "rollback:details" },
              ui.h("summary", null, "More"),
              ui.h("p", null, "body")
            ),
            ui.h("div", { class: "rows" },
              model.rows.map((row) => ui.h("p", { "data-render-key": "row:" + row.id }, row.text))
            )
          );
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  const v1 = { version: 1, tone: "idle", label: "one", rows: [{ id: 1, text: "a" }, { id: 2, text: "b" }] };
  const first = renderer.render(view, v1, context);
  eq(first, { ok: true, changed: true }, "rollback baseline render");
  eq(events, 1, "commit event after first render");
  eq(eventTarget, document, "commit event dispatched on document");
  const block = root.querySelector('[data-block-key="main"]');
  const button = root.querySelector('[data-focus-key="rollback:focus"]');
  const row1 = root.querySelector('[data-render-key="row:1"]');
  const row2 = root.querySelector('[data-render-key="row:2"]');
  const rollbackDetails = root.querySelector('details[data-state-key="rollback:details"]');
  rollbackDetails.open = true;
  button.focus();
  const same = renderer.render(view, { ...v1 }, context);
  eq(same, { ok: true, changed: false }, "unchanged render");
  eq(events, 1, "no commit event when nothing changed");
  eq(builds.main, 1, "no build on unchanged render");
  const beforeHTML = root.innerHTML;
  const v2 = {
    version: 2,
    tone: "warn",
    label: "one",
    rows: [{ id: 1, text: "a" }, { id: 2, text: "b2" }, { id: 3, text: "c" }, { id: 4, text: "d" }],
  };
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 2) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("injected DOM failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, v2, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "injected failure returns ok false");
  eq(failed.changed, false, "injected failure changed false");
  check(failed.error instanceof Error && failed.error.message.includes("injected"), "injected failure exposes error");
  eq(root.innerHTML, beforeHTML, "DOM rolled back to original markup");
  check(root.querySelector('[data-block-key="main"]') === block, "block node preserved after rollback");
  check(root.querySelector('[data-render-key="row:1"]') === row1, "row 1 node preserved after rollback");
  check(root.querySelector('[data-render-key="row:2"]') === row2, "row 2 node preserved after rollback");
  eq(root.querySelector('[data-render-key="row:2"]').textContent, "b", "row 2 text rolled back");
  check(root.querySelector('[data-render-key="row:3"]') === null, "new row 3 not left behind");
  check(root.querySelector('[data-render-key="row:4"]') === null, "new row 4 removed by rollback");
  eq(document.activeElement, button, "focus preserved after rollback");
  eq(root.querySelector('details[data-state-key="rollback:details"]').open, true, "open details preserved after rollback");
  eq(events, 1, "no commit event on failed commit");
  const retry = renderer.render(view, v2, context);
  eq(retry, { ok: true, changed: true }, "retry after rollback succeeds");
  eq(events, 2, "commit event after successful retry");
  eq(builds.main, 3, "retry builds again because signatures were not updated");
  eq(root.querySelectorAll("[data-render-key^='row:']").length, 4, "retry applies all rows");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})

	t.Run("declaration and build failures leave live DOM untouched", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-failure");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let events = 0;
  const onCommit = () => { events += 1; };
  document.addEventListener("devflow:render-commit", onCommit);
  const builds = { a: 0, b: 0 };
  const goodView = {
    key: "failure",
    blocks(model) {
      return [
        {
          key: "a",
          signature: patch.stableSignature({ v: model.v }),
          build: () => {
            builds.a += 1;
            return ui.h("section", { class: "a" }, ui.h("button", { "data-focus-key": "failure:focus" }, "focus"), ui.h("span", null, model.v));
          },
        },
        {
          key: "b",
          signature: patch.stableSignature({ v: model.v }),
          build: () => {
            builds.b += 1;
            return ui.h("section", { class: "b" }, model.v);
          },
        },
      ];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(goodView, { v: "one" }, context).ok, true, "failure baseline ok");
  const blockA = root.querySelector('[data-block-key="a"]');
  const blockB = root.querySelector('[data-block-key="b"]');
  const focusButton = root.querySelector('[data-focus-key="failure:focus"]');
  focusButton.focus();
  const before = root.innerHTML;
  eq(events, 1, "baseline commit event");
  const working = renderer.render(goodView, { v: "one" }, context);
  eq(working, { ok: true, changed: false }, "baseline unchanged skip");
  // Signature computation throws before any build.
  const throwingBlocks = { key: "failure", blocks() { throw new Error("signature failed"); } };
  const signatureFailure = renderer.render(throwingBlocks, { v: "two" }, context);
  eq(signatureFailure.ok, false, "blocks throw returns failure");
  eq(root.innerHTML, before, "blocks throw leaves DOM untouched");
  check(root.querySelector('[data-block-key="a"]') === blockA && root.querySelector('[data-block-key="b"]') === blockB, "blocks throw keeps block nodes");
  eq(document.activeElement, focusButton, "blocks throw keeps focus");
  eq(builds, { a: 1, b: 1 }, "blocks throw builds nothing");
  // Second block build throws after the first built a detached candidate.
  let failedSecond = false;
  const throwingBuild = {
    key: "failure",
    blocks(model) {
      return [
        {
          key: "a",
          signature: patch.stableSignature({ v: model.v }),
          build: () => {
            builds.a += 1;
            return ui.h("section", { class: "changed" }, "candidate");
          },
        },
        {
          key: "b",
          signature: patch.stableSignature({ v: model.v + "b" }),
          build: () => {
            builds.b += 1;
            if (!failedSecond) {
              failedSecond = true;
              throw new Error("build failed");
            }
            return ui.h("section", null, model.v);
          },
        },
      ];
    },
  };
  const buildFailure = renderer.render(throwingBuild, { v: "two" }, context);
  eq(buildFailure.ok, false, "build throw returns failure");
  eq(root.innerHTML, before, "build throw leaves DOM untouched");
  check(root.querySelector('[data-block-key="a"]') === blockA, "build throw keeps first block untouched");
  eq(document.activeElement, focusButton, "build throw keeps focus");
  eq(builds, { a: 2, b: 2 }, "changed candidate built before second failure");
  eq(events, 1, "no commit event on failures");
  // Invalid candidates: connected node and non-element return values.
  const invalidViews = [
    {
      key: "failure",
      blocks() {
        return [{
          key: "a",
          signature: "invalid-live",
          build: () => root.querySelector('[data-block-key="b"]'),
        }];
      },
    },
    {
      key: "failure",
      blocks() {
        return [{
          key: "a",
          signature: "invalid-text",
          build: () => document.createTextNode("not an element"),
        }];
      },
    },
    {
      key: "failure",
      blocks() {
        return [{
          key: "a",
          signature: "invalid-fragment",
          build: () => document.createDocumentFragment(),
        }];
      },
    },
  ];
  for (const invalid of invalidViews) {
    const result = renderer.render(invalid, { v: "three" }, context);
    eq(result.ok, false, "invalid candidate rejected");
    eq(root.innerHTML, before, "invalid candidate leaves DOM untouched");
    eq(document.activeElement, focusButton, "invalid candidate keeps focus");
  }
  // A missing block function is rejected too.
  eq(renderer.render({ key: "failure" }, {}, context).ok, false, "missing blocks rejected");
  // Stored signatures remain the baseline after every failure.
  eq(renderer.render(goodView, { v: "one" }, context), { ok: true, changed: false }, "stored signatures survive failures");
  eq(events, 1, "failures never dispatch commit events");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})

	t.Run("view switch rebuilds clears signatures and restores ui state", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-switch");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const builds = { a: 0, b: 0 };
  const items = [1, 2, 3, 4, 5].map((id) => ({ id: id, label: "Item " + id }));
  const signatureFor = () => patch.stableSignature({
    open: Boolean(store.get("open", false)),
    filter: store.get("filter", "all"),
    pager: store.get("pager:list", 0),
  });
  const makeView = (key, counter, marker) => ({
    key: key,
    blocks() {
      return [{
        key: "shared",
        signature: signatureFor(),
        build: () => {
          builds[counter] += 1;
          return ui.h("section", { "data-view": marker },
            ui.h("details", {
              "data-state-key": "switch:details",
              open: store.get("open", false) ? true : null,
            }, ui.h("summary", null, "Switch details"), ui.h("p", null, "body")),
            ui.h("span", { class: "filter-value" }, String(store.get("filter", "all"))),
            ui.pager(store, "list", items, (item) => ui.h("div", {
              class: "row",
              "data-render-key": "item:" + item.id,
            }, item.label), 1, 1)
          );
        },
      }];
    },
  });
  const viewA = makeView("now", "a", "a");
  const viewB = makeView("work", "b", "b");
  const context = { ui: store, locale: "en" };
  const first = renderer.render(viewA, {}, context);
  eq(first, { ok: true, changed: true }, "initial view render");
  eq(root.querySelector('[data-block-key="shared"]').getAttribute("data-view"), "a", "view A content");
  const nodeA = root.querySelector('[data-block-key="shared"]');
  eq(nodeA.querySelectorAll(".row").length, 1, "initial pager count");
  nodeA.querySelector(".pager-more").click();
  eq(nodeA.querySelectorAll(".row").length, 2, "pager click inserts one row");
  eq(store.get("pager:list", 0), 2, "pager click writes ui state");
  const detailsA = nodeA.querySelector("details");
  detailsA.open = true;
  detailsA.dispatchEvent(new Event("toggle"));
  store.set("open", true);
  store.set("filter", "user");
  check(store.has("pager:list") && store.get("open", false) === true, "ui state holds pager and open");
  const updatedA = renderer.render(viewA, {}, context);
  eq(updatedA, { ok: true, changed: true }, "ui state change updates view A");
  eq(builds, { a: 2, b: 0 }, "ui state change rebuilds view A block");
  check(root.querySelector('[data-block-key="shared"]') === nodeA, "view A block root reused across refresh");
  eq(nodeA.querySelector("details").open, true, "view A details open after refresh");
  eq(nodeA.querySelector(".filter-value").textContent, "user", "view A filter after refresh");
  eq(nodeA.querySelectorAll(".row").length, 2, "view A pager count after refresh");
  // Refresh in the same view with an unchanged signature skips the block.
  const refreshA = renderer.render(viewA, {}, context);
  eq(refreshA, { ok: true, changed: false }, "same view unchanged signature skipped");
  check(root.querySelector('[data-block-key="shared"]') === nodeA, "same view block node reused");
  eq(builds, { a: 2, b: 0 }, "same view does not rebuild");
  // Switching views forces a rebuild even when the signature text matches.
  const second = renderer.render(viewB, {}, context);
  eq(second, { ok: true, changed: true }, "view switch commits");
  eq(builds, { a: 2, b: 1 }, "view switch builds all blocks of new view");
  const nodeB = root.querySelector('[data-block-key="shared"]');
  check(nodeB !== nodeA, "view switch builds new block node despite same block key and signature");
  check(!nodeA.isConnected, "old view block removed");
  eq(nodeB.getAttribute("data-view"), "b", "view B content");
  eq(nodeB.querySelector("details").open, true, "ui open rebuilt into view B");
  eq(nodeB.querySelector(".filter-value").textContent, "user", "ui filter restored into view B");
  eq(nodeB.querySelectorAll(".row").length, 2, "ui pager count restored into view B");
  eq(store.get("pager:list", 0), 2, "ui pager state survives view switch");
  eq(store.get("open", false), true, "ui open state survives view switch");
  eq(store.get("filter", "all"), "user", "ui filter state survives view switch");
  // Switching back rebuilds again instead of reusing a stale node or signature.
  const third = renderer.render(viewA, {}, context);
  eq(third, { ok: true, changed: true }, "switch back commits");
  eq(builds, { a: 3, b: 1 }, "switch back forces rebuild and clears old cache");
  const nodeA2 = root.querySelector('[data-block-key="shared"]');
  check(nodeA2 !== nodeA && nodeA2 !== nodeB, "switch back builds fresh nodes");
  eq(nodeA2.getAttribute("data-view"), "a", "view A content restored");
  eq(nodeA2.querySelector("details").open, true, "ui open restored on switch back");
  eq(nodeA2.querySelector(".filter-value").textContent, "user", "ui filter restored on switch back");
  eq(nodeA2.querySelectorAll(".row").length, 2, "ui pager count restored on switch back");
  root.remove();
`)
	})
}
