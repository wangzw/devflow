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

	t.Run("scroll positions are read before the commit only", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-scroll-reads");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const box = (key, variant) => ui.h("div", {
    "data-scroll-key": key,
    style: "width:100px;height:80px;overflow:auto",
  }, ui.h("div", { style: "width:400px;height:400px" }, key + ":" + variant));
  const view = {
    key: "scroll-reads",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature(model.variant),
        build: () => ui.h("section", null,
          ui.h("div", { "data-render-key": "reads:wrap:" + model.variant },
            box("reads:moved", model.variant), box("reads:still", model.variant))),
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { variant: 1 }, context).ok, true, "first render");
  const moved = () => root.querySelector('[data-scroll-key="reads:moved"]');
  const still = () => root.querySelector('[data-scroll-key="reads:still"]');
  moved().scrollLeft = 37;
  moved().scrollTop = 41;
  const before = { moved: moved(), still: still() };
  const reads = [];
  const writes = [];
  const descriptors = {};
  for (const name of ["scrollLeft", "scrollTop"]) {
    const descriptor = Object.getOwnPropertyDescriptor(Element.prototype, name);
    descriptors[name] = descriptor;
    Object.defineProperty(Element.prototype, name, {
      configurable: true,
      enumerable: descriptor.enumerable,
      get() {
        if (this.hasAttribute("data-scroll-key")) reads.push(this.getAttribute("data-scroll-key") + ":" + name + ":" + (this === before.moved || this === before.still ? "old" : "new"));
        return descriptor.get.call(this);
      },
      set(value) {
        if (this.hasAttribute("data-scroll-key")) writes.push(this.getAttribute("data-scroll-key") + ":" + name + "=" + value);
        descriptor.set.call(this, value);
      },
    });
  }
  let second;
  try {
    second = renderer.render(view, { variant: 2 }, context);
  } finally {
    for (const name of ["scrollLeft", "scrollTop"]) Object.defineProperty(Element.prototype, name, descriptors[name]);
  }
  eq(second.ok, true, "second render");
  check(moved() !== before.moved && still() !== before.still, "the containers are rebuilt");
  eq(reads.sort(), ["reads:moved:scrollLeft:old", "reads:moved:scrollTop:old", "reads:still:scrollLeft:old", "reads:still:scrollTop:old"],
    "positions are read once from the old containers before the commit");
  eq(writes.sort(), ["reads:moved:scrollLeft=37", "reads:moved:scrollTop=41"],
    "only the scrolled container is written");
  eq([moved().scrollLeft, moved().scrollTop], [37, 41], "the scrolled container keeps its position");
  eq([still().scrollLeft, still().scrollTop], [0, 0], "the other container stays at the start");
  root.remove();
`)
	})

	t.Run("beforeCommit runs between reading the state and the commit", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-before-commit");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const view = {
    key: "before-commit",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature(model.text),
        build: () => ui.h("section", null, ui.h("div", {
          "data-scroll-key": "before:box",
          "data-render-key": "before:box:" + model.text,
          style: "width:100px;height:80px;overflow:auto",
        }, ui.h("div", { style: "width:400px;height:400px" }, model.text))),
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  const calls = [];
  const text = () => root.textContent;
  const hooks = { beforeCommit: () => calls.push(text()) };
  eq(renderer.render(view, { text: "one" }, context, hooks).ok, true, "first render");
  eq(calls, [""], "the first commit runs the hook before the block is in the page");
  const box = () => root.querySelector('[data-scroll-key="before:box"]');
  box().scrollLeft = 25;
  const descriptor = Object.getOwnPropertyDescriptor(Element.prototype, "scrollLeft");
  let readBeforeHook = false;
  let readAfterHook = false;
  let hookRan = false;
  Object.defineProperty(Element.prototype, "scrollLeft", {
    configurable: true,
    enumerable: descriptor.enumerable,
    get() {
      if (this.hasAttribute("data-scroll-key")) {
        if (hookRan) readAfterHook = true;
        else readBeforeHook = true;
      }
      return descriptor.get.call(this);
    },
    set(value) {
      descriptor.set.call(this, value);
    },
  });
  let second;
  try {
    second = renderer.render(view, { text: "two" }, context, {
      beforeCommit: () => {
        hookRan = true;
        calls.push(text());
      },
    });
  } finally {
    Object.defineProperty(Element.prototype, "scrollLeft", descriptor);
  }
  eq(second.ok, true, "second render");
  eq(calls, ["", "one"], "the hook runs while the old content is still in the page");
  check(readBeforeHook && !readAfterHook, "the scroll position is read before the hook and not after it");
  eq([text(), box().scrollLeft], ["two", 25], "the commit follows the hook and keeps the position");
  const same = renderer.render(view, { text: "two" }, context, hooks);
  eq([same.ok, same.changed], [true, false], "an unchanged render commits nothing");
  eq(calls, ["", "one"], "an unchanged render does not run the hook");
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
	t.Run("keyed reorder commits and rolls back atomically", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-reorder");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let events = 0;
  const onCommit = () => { events += 1; };
  document.addEventListener("devflow:render-commit", onCommit);
  const builds = { main: 0 };
  const view = {
    key: "reorder",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ order: model.order, labels: model.labels }),
        build: () => {
          builds.main += 1;
          return ui.h("section", { class: "reorder" },
            ui.h("ul", { class: "rows" },
              model.order.map((id) => ui.h("li", { class: "row", "data-render-key": "row:" + id }, model.labels[id]))
            )
          );
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { order: ["a", "b", "c"], labels: { a: "A", b: "B", c: "C" } }, context),
    { ok: true, changed: true }, "reorder baseline");
  const rowA = root.querySelector('[data-render-key="row:a"]');
  const rowB = root.querySelector('[data-render-key="row:b"]');
  const rowC = root.querySelector('[data-render-key="row:c"]');
  const order = () => Array.from(root.querySelectorAll(".row")).map((node) => node.getAttribute("data-render-key"));
  const labels = () => Array.from(root.querySelectorAll(".row")).map((node) => node.textContent);
  eq(order(), ["row:a", "row:b", "row:c"], "initial row order");
  eq(renderer.render(view, { order: ["c", "a", "b"], labels: { a: "A", b: "B", c: "C2" } }, context),
    { ok: true, changed: true }, "reorder commit");
  eq(builds.main, 2, "reorder rebuilds block once");
  eq(events, 2, "reorder commit event");
  eq(order(), ["row:c", "row:a", "row:b"], "keyed row order updated");
  eq(labels(), ["C2", "A", "B"], "reordered labels follow nodes");
  check(root.querySelector('[data-render-key="row:a"]') === rowA, "row a node reused");
  check(root.querySelector('[data-render-key="row:b"]') === rowB, "row b node reused");
  check(root.querySelector('[data-render-key="row:c"]') === rowC, "row c node reused");
  const beforeOrder = order();
  const beforeLabels = labels();
  const beforeHTML = root.innerHTML;
  const originalInsert = Node.prototype.insertBefore;
  let inserted = 0;
  Node.prototype.insertBefore = function(node, ref) {
    inserted += 1;
    if (inserted === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("reorder failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, { order: ["b", "c", "a"], labels: { a: "A2", b: "B2", c: "C2" } }, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "reorder failure reports failure");
  eq(inserted, 1, "reorder failure injected once");
  eq(order(), beforeOrder, "row order rolled back");
  eq(labels(), beforeLabels, "reorder text rolled back");
  eq(root.innerHTML, beforeHTML, "reorder markup rolled back");
  check(root.querySelector('[data-render-key="row:a"]') === rowA, "row a survives rollback");
  check(root.querySelector('[data-render-key="row:b"]') === rowB, "row b survives rollback");
  check(root.querySelector('[data-render-key="row:c"]') === rowC, "row c survives rollback");
  eq(events, 2, "failed reorder emits no commit");
  eq(renderer.render(view, { order: ["b", "c", "a"], labels: { a: "A2", b: "B2", c: "C2" } }, context),
    { ok: true, changed: true }, "reorder retry commits");
  eq(order(), ["row:b", "row:c", "row:a"], "retry reorder order");
  eq(labels(), ["B2", "C2", "A2"], "retry reorder labels");
  eq(events, 3, "retry reorder commit event");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})

	t.Run("block removal and null builds commit", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-blocks");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let events = 0;
  const onCommit = () => { events += 1; };
  document.addEventListener("devflow:render-commit", onCommit);
  const builds = { a: 0, b: 0, c: 0, d: 0, e: 0 };
  const view = {
    key: "blocks",
    blocks(model) {
      const list = [];
      list.push({
        key: "a",
        signature: patch.stableSignature({ fixed: true }),
        build: () => {
          builds.a += 1;
          return ui.h("section", { class: "block a" },
            ui.h("p", { "data-render-key": "text:a" }, model.aText));
        },
      });
      if (!model.omitB) {
        list.push({
          key: "b",
          signature: patch.stableSignature({ ver: model.bVersion, text: model.bText }),
          build: () => {
            builds.b += 1;
            return ui.h("section", { class: "block b" },
              ui.h("p", { "data-render-key": "text:b" }, model.bText));
          },
        });
      }
      list.push({
        key: "c",
        signature: patch.stableSignature({ ver: model.cVersion, text: model.cText }),
        build: () => {
          builds.c += 1;
          return ui.h("section", { class: "block c" },
            ui.h("p", { "data-render-key": "text:c" }, model.cText));
        },
      });
      if (model.includeD) {
        list.push({
          key: "d",
          signature: patch.stableSignature({ ver: model.dVersion, text: model.dText }),
          build: () => {
            builds.d += 1;
            if (model.nullD) return null;
            return ui.h("section", { class: "block d" },
              ui.h("p", { "data-render-key": "text:d" }, model.dText));
          },
        });
      }
      if (model.includeE) {
        list.push({
          key: "e",
          signature: patch.stableSignature({ ver: model.eVersion, text: model.eText }),
          build: () => {
            builds.e += 1;
            if (model.nullE) return null;
            return ui.h("section", { class: "block e" },
              ui.h("p", { "data-render-key": "text:e" }, model.eText));
          },
        });
      }
      return list;
    },
  };
  const context = { ui: store, locale: "en" };
  const blockKeys = () => Array.from(root.children).map((node) => node.getAttribute("data-block-key"));
  const base = {
    aText: "A", bText: "B", bVersion: 1, cText: "C", cVersion: 1,
    dText: "D", dVersion: 1, eText: "E", eVersion: 1,
  };
  eq(renderer.render(view, base, context), { ok: true, changed: true }, "blocks baseline");
  eq(events, 1, "blocks baseline event");
  eq(blockKeys(), ["a", "b", "c"], "blocks baseline order");
  const blockA = root.querySelector('[data-block-key="a"]');
  const blockB = root.querySelector('[data-block-key="b"]');
  const blockC = root.querySelector('[data-block-key="c"]');
  const withoutB = { ...base, omitB: true };
  eq(renderer.render(view, withoutB, context), { ok: true, changed: true }, "single block removal commits");
  eq(blockKeys(), ["a", "c"], "removed block absent");
  check(root.querySelector('[data-block-key="a"]') === blockA, "block a reused after removal");
  check(root.querySelector('[data-block-key="c"]') === blockC, "block c reused after removal");
  eq(root.querySelector('[data-block-key="b"]'), null, "removed block node detached");
  eq(events, 2, "removal commit event");
  eq(builds, { a: 1, b: 1, c: 1, d: 0, e: 0 }, "removal builds only missing blocks");
  eq(renderer.render(view, withoutB, context), { ok: true, changed: false }, "repeated removal is unchanged");
  eq(events, 2, "unchanged removal no event");
  eq(renderer.render(view, base, context), { ok: true, changed: true }, "block reinstated");
  eq(blockKeys(), ["a", "b", "c"], "reinstated block order");
  const blockB2 = root.querySelector('[data-block-key="b"]');
  check(blockB2 !== null && blockB2 !== blockB, "reinstated block is new");
  eq(events, 3, "reinstall commit event");
  const beforeRollback = root.innerHTML;
  const rollbackModel = {
    ...base,
    bVersion: 2,
    omitB: true,
    cVersion: 2,
    cText: "C2",
    includeD: true,
  };
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("removal rollback failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, rollbackModel, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "removal rollback failure reported");
  eq(insertCalls, 1, "removal rollback failure injected once");
  eq(blockKeys(), ["a", "b", "c"], "removed block restored on rollback");
  eq(root.innerHTML, beforeRollback, "removal rollback restores markup");
  check(root.querySelector('[data-block-key="a"]') === blockA, "block a kept after rollback");
  check(root.querySelector('[data-block-key="b"]') === blockB2, "block b kept after rollback");
  check(root.querySelector('[data-block-key="c"]') === blockC, "block c kept after rollback");
  eq(events, 3, "failed removal emits no event");
  eq(renderer.render(view, rollbackModel, context), { ok: true, changed: true }, "removal retry commits");
  eq(blockKeys(), ["a", "c", "d"], "removal retry keeps remaining blocks");
  check(root.querySelector('[data-block-key="a"]') === blockA, "block a reused on retry");
  check(root.querySelector('[data-block-key="c"]') === blockC, "block c reused on retry");
  eq(root.querySelector('[data-render-key="text:c"]').textContent, "C2", "retry updates changed block");
  eq(root.querySelector('[data-render-key="text:d"]').textContent, "D", "retry inserts new block");
  eq(events, 4, "retry removal commit event");
  eq(builds, { a: 1, b: 2, c: 3, d: 2, e: 0 }, "removal retry build counts");
  const nullModel = {
    ...base,
    omitB: true,
    cVersion: 2,
    cText: "C2",
    includeD: true,
    dVersion: 2,
    dText: "D2",
    nullD: true,
    includeE: true,
    nullE: true,
  };
  eq(renderer.render(view, nullModel, context), { ok: true, changed: true }, "null builds commit successfully");
  eq(blockKeys(), ["a", "c"], "null build removes old block and adds none");
  check(root.querySelector('[data-block-key="a"]') === blockA, "block a reused across null build");
  check(root.querySelector('[data-block-key="c"]') === blockC, "block c reused across null build");
  eq(root.querySelector('[data-block-key="d"]'), null, "null build old block removed");
  eq(root.querySelector('[data-block-key="e"]'), null, "null build new block not inserted");
  eq(events, 5, "null build commit event");
  eq(builds, { a: 1, b: 2, c: 3, d: 3, e: 1 }, "null builds executed");
  const observer = observe(root);
  eq(renderer.render(view, nullModel, context), { ok: true, changed: false }, "null build signatures skipped next");
  await observer.flush();
  observer.stop();
  eq(observer.records.length, 0, "null build unchanged render mutates nothing");
  eq(events, 5, "null build unchanged render no event");
  eq(builds, { a: 1, b: 2, c: 3, d: 3, e: 1 }, "null build unchanged render skips builds");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})

	t.Run("reused nodes replace listeners after rerender", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-listeners");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  let builds = 0;
  const view = {
    key: "listeners",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, handler: model.handler }),
        build: () => {
          builds += 1;
          const version = model.version;
          const button = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
            onclick: model.handler ? () => calls.push(version + ":click") : null,
          }, "Run");
          const direct = ui.h("button", { type: "button", class: "direct", "data-render-key": "direct" }, "Direct");
          if (model.handler) {
            direct.addEventListener("click", () => calls.push(version + ":direct"));
          }
          const input = ui.h("input", {
            class: "field",
            "data-render-key": "field",
            oninput: model.handler ? () => calls.push(version + ":input") : null,
          });
          const select = ui.h("select", {
            class: "choice",
            "data-render-key": "choice",
            onchange: model.handler ? () => calls.push(version + ":change") : null,
          }, ui.h("option", { value: "x" }, "X"));
          const keyarea = ui.h("div", {
            class: "keyarea",
            tabindex: "0",
            "data-render-key": "keyarea",
            onkeydown: model.handler ? () => calls.push(version + ":keydown") : null,
          });
          return ui.h("section", { class: "listeners" }, button, direct, input, select, keyarea);
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", handler: true }, context), { ok: true, changed: true }, "listeners baseline");
  const button = root.querySelector(".action");
  const direct = root.querySelector(".direct");
  const input = root.querySelector(".field");
  const select = root.querySelector(".choice");
  const keyarea = root.querySelector(".keyarea");
  const fireAll = () => {
    button.click();
    direct.click();
    input.dispatchEvent(new Event("input", { bubbles: true }));
    select.dispatchEvent(new Event("change", { bubbles: true }));
    keyarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  };
  fireAll();
  eq(calls, ["v1:click", "v1:direct", "v1:input", "v1:change", "v1:keydown"], "initial listeners fire");
  calls.length = 0;
  eq(renderer.render(view, { version: "v2", handler: true }, context), { ok: true, changed: true }, "listener rerender commits");
  eq(builds, 2, "listener rerender builds block");
  check(root.querySelector(".action") === button, "click node reused");
  check(root.querySelector(".direct") === direct, "direct listener node reused");
  check(root.querySelector(".field") === input, "input node reused");
  check(root.querySelector(".choice") === select, "select node reused");
  check(root.querySelector(".keyarea") === keyarea, "keydown node reused");
  fireAll();
  eq(calls, ["v2:click", "v2:direct", "v2:input", "v2:change", "v2:keydown"], "reused nodes fire only new handlers");
  calls.length = 0;
  eq(renderer.render(view, { version: "v3", handler: false }, context), { ok: true, changed: true }, "listener removal commits");
  fireAll();
  eq(calls, [], "removed listeners do not fire");
  eq(renderer.render(view, { version: "v4", handler: true }, context), { ok: true, changed: true }, "listener reattach commits");
  fireAll();
  eq(calls, ["v4:click", "v4:direct", "v4:input", "v4:change", "v4:keydown"], "reattached listeners fire once");
  root.remove();
`)
	})

	t.Run("reused nodes gaining once listeners install runtime shims", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const makeScenario = (rootId, initialMode) => {
    const root = makeRoot(rootId);
    const store = patch.createUiStore();
    const renderer = patch.createRenderer({ root: root, document: document, window: window });
    const calls = [];
    const shared = () => calls.push("shared");
    const old = () => calls.push("old");
    const view = {
      key: rootId,
      blocks(model) {
        return [{
          key: "main",
          signature: patch.stableSignature({ version: model.version }),
          build: () => {
            const button = ui.h("button", {
              type: "button",
              class: "action",
              "data-render-key": "action",
            }, "Run");
            if (model.version === "v1" && initialMode === "plain") {
              button.addEventListener("click", old);
            }
            if (model.version === "v2") {
              button.addEventListener("click", shared, { once: true });
            }
            return button;
          },
        }];
      },
    };
    const context = { ui: store, locale: "en" };
    eq(renderer.render(view, { version: "v1" }, context), { ok: true, changed: true }, rootId + ": v1");
    const button = root.querySelector(".action");
    eq(renderer.render(view, { version: "v2" }, context), { ok: true, changed: true }, rootId + ": v2");
    check(root.querySelector(".action") === button, rootId + ": button reused");
    return { root, button, calls, shared, old };
  };

  const removeNone = makeScenario("once-reuse-remove-none", "none");
  removeNone.button.removeEventListener("click", removeNone.shared);
  removeNone.button.click();
  eq(removeNone.calls, [], "runtime remove drops once listener gained on listenerless reused node");
  removeNone.root.remove();

  const removePlain = makeScenario("once-reuse-remove-plain", "plain");
  removePlain.button.removeEventListener("click", removePlain.shared);
  removePlain.button.click();
  eq(removePlain.calls, [], "runtime remove drops gained once listener and old listener on reused node");
  removePlain.root.remove();

  const duplicateNone = makeScenario("once-reuse-dup-none", "none");
  duplicateNone.button.addEventListener("click", duplicateNone.shared, { once: true });
  duplicateNone.button.addEventListener("click", duplicateNone.shared, { once: true });
  duplicateNone.button.click();
  duplicateNone.button.click();
  eq(duplicateNone.calls, ["shared"], "runtime duplicate once add on reused listenerless node triggers once");
  duplicateNone.root.remove();

  const duplicatePlain = makeScenario("once-reuse-dup-plain", "plain");
  duplicatePlain.button.addEventListener("click", duplicatePlain.shared, { once: true });
  duplicatePlain.button.click();
  duplicatePlain.button.click();
  eq(duplicatePlain.calls, ["shared"], "runtime duplicate once add on reused plain node triggers once");
  duplicatePlain.root.remove();
`)
	})

	t.Run("listener reconcile keeps unaffected event groups in place", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-cross-type-prepend");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  const A = () => calls.push("A");
  const C = () => calls.push("C");
  const U = () => calls.push("U");
  const view = {
    key: "cross-type-prepend",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version }),
        build: () => {
          const button = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
          }, "Run");
          if (model.version === "v1") {
            button.addEventListener("click", A);
          } else {
            button.addEventListener("focus", C);
            button.addEventListener("click", A);
          }
          return button;
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1" }, context), { ok: true, changed: true }, "prepend baseline");
  const button = root.querySelector(".action");
  button.addEventListener("click", U);
  button.click();
  eq(calls, ["A", "U"], "prepend baseline keeps untracked click after A");
  calls.length = 0;
  const removed = [];
  const originalRemove = EventTarget.prototype.removeEventListener;
  EventTarget.prototype.removeEventListener = function(type, listener, options) {
    if (this === button) {
      removed.push(type);
    }
    return originalRemove.call(this, type, listener, options);
  };
  let result;
  try {
    result = renderer.render(view, { version: "v2" }, context);
  } finally {
    EventTarget.prototype.removeEventListener = originalRemove;
  }
  eq(result, { ok: true, changed: true }, "cross-type prepend commits");
  check(root.querySelector(".action") === button, "cross-type prepend reuses button");
  eq(removed, [], "cross-type prepend removes no unchanged click listener");
  button.click();
  eq(calls, ["A", "U"], "cross-type prepend preserves click A before untracked U");
  button.dispatchEvent(new Event("focus"));
  eq(calls, ["A", "U", "C"], "cross-type prepend adds the new focus listener");
  root.remove();
`)
	})

	t.Run("listener migration rolls back with failed commit", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-listener-rollback");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  let events = 0;
  const onCommit = () => { events += 1; };
  document.addEventListener("devflow:render-commit", onCommit);
  const view = {
    key: "listener-rollback",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, rows: model.rows }),
        build: () => {
          const version = model.version;
          return ui.h("section", { class: "wrap" },
            ui.h("button", {
              type: "button",
              class: "action",
              "data-render-key": "action",
              onclick: () => calls.push(version + ":click"),
            }, "Run"),
            ui.h("div", { class: "rows" },
              model.rows.map((row) => ui.h("span", { "data-render-key": "row:" + row }, row)))
          );
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", rows: ["a"] }, context), { ok: true, changed: true }, "listener rollback baseline");
  const button = root.querySelector(".action");
  button.click();
  eq(calls, ["v1:click"], "listener rollback baseline click");
  calls.length = 0;
  const beforeHTML = root.innerHTML;
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("listener rollback failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, { version: "v2", rows: ["a", "b"] }, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "listener rollback failure reported");
  eq(insertCalls, 1, "listener rollback failure injected once");
  eq(root.innerHTML, beforeHTML, "listener rollback restores markup");
  check(root.querySelector(".action") === button, "button node kept after full rollback");
  button.click();
  eq(calls, ["v1:click"], "old listener restored after listener rollback");
  calls.length = 0;
  eq(events, 1, "failed listener render emits no commit");
  eq(renderer.render(view, { version: "v2", rows: ["a", "b"] }, context), { ok: true, changed: true }, "listener retry commits");
  eq(events, 2, "listener retry commit event");
  button.click();
  eq(calls, ["v2:click"], "retry activates new listener without duplicates");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})

	t.Run("shared component handlers follow reused live nodes", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const charts = await import("/shared/charts.js");
  const root = makeRoot("patch-shared-handlers");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const bodyCalls = [];
  const items = [1, 2, 3, 4, 5];
  let builds = 0;
  const view = {
    key: "shared-handlers",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({
          version: model.version,
          open: Boolean(store.get("shared:details", false)),
          shown: Number(store.get("pager:shared:list", 0)) || 0,
        }),
        build: () => {
          builds += 1;
          const version = model.version;
          const rows = ui.pager(store, "shared:list", items, (item) => ui.h("span", {
            class: "pager-item",
            "data-render-key": "pager-item:" + item,
          }, version + ":" + item), 1, 1);
          const chart = charts.dailyColumns({
            title: "Units " + version,
            unit: "units",
            key: "shared:chart",
            points: [
              { date: "2026-12-20", value: 1, tooltip: version + ":first" },
              { date: "2026-12-21", value: 2, tooltip: version + ":second" },
            ],
            format: (value) => version + ":" + value,
          });
          return ui.h("section", { class: "shared-handlers" },
            ui.disclosure(store, "shared:details", "Summary " + version, () => {
              bodyCalls.push(version);
              return ui.h("p", { class: "disclosure-copy" }, "Body " + version);
            }, { label: "More" }),
            rows,
            chart
          );
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1" }, context), { ok: true, changed: true }, "shared handlers baseline");
  const liveDetails = root.querySelector('details[data-state-key="shared:details"]');
  const liveSummary = liveDetails.querySelector("summary");
  const livePager = root.querySelector(".pager-more");
  const liveChart = root.querySelector("figure.chart");
  const livePlot = liveChart.querySelector(".chart-plot");
  const liveReadout = liveChart.querySelector(".chart-readout");
  const livePoints = Array.from(livePlot.querySelectorAll("[data-point]"));
  eq(livePoints.length, 2, "chart renders two points");
  eq(liveDetails.querySelector(".disclosure-copy"), null, "closed disclosure has no body");
  eq(Array.from(root.querySelectorAll(".pager-item")).map((node) => node.textContent), ["v1:1"], "initial pager row");
  eq(liveChart.querySelector(".chart-latest strong").textContent, "v1:2", "initial chart latest");

  // Rebuild with new callbacks while the candidate subtree is still closed.
  eq(renderer.render(view, { version: "v2" }, context), { ok: true, changed: true }, "v2 rerender");
  eq(builds, 2, "v2 rebuilt block");
  check(root.querySelector('details[data-state-key="shared:details"]') === liveDetails, "disclosure node reused");
  check(root.querySelector("summary") === liveSummary, "disclosure summary reused");
  check(root.querySelector(".pager-more") === livePager, "pager control reused");
  check(root.querySelector("figure.chart") === liveChart, "chart figure reused");
  check(root.querySelector(".chart-plot") === livePlot, "chart plot reused");
  check(Array.from(root.querySelectorAll("[data-point]")).every((point, index) => point === livePoints[index]), "chart points reused");
  eq(liveChart.querySelector(".chart-latest strong").textContent, "v2:2", "v2 chart latest updated");
  eq(Array.from(root.querySelectorAll(".pager-item")).map((node) => node.textContent), ["v2:1"], "v2 pager row updated");

  // The disclosure listener is re-bound to the v2 body callback and toggles live nodes.
  liveSummary.click();
  await frame();
  eq(liveDetails.open, true, "v2 disclosure opens on live subtree");
  eq(store.get("shared:details", false), true, "v2 disclosure stores open");
  eq(liveDetails.querySelector(".disclosure-copy")?.textContent || "", "Body v2", "v2 disclosure body rendered live");
  eq(bodyCalls, ["v2"], "only v2 disclosure body callback ran");
  liveSummary.click();
  await frame();
  eq(liveDetails.open, false, "v2 disclosure closes");
  eq(store.get("shared:details", null), false, "v2 disclosure stores closed");

  // Closing then rebuilding must still append the next callback into the live body.
  eq(renderer.render(view, { version: "v3" }, context), { ok: true, changed: true }, "v3 rerender");
  eq(liveDetails.querySelector(".disclosure-copy"), null, "closed v3 disclosure cleared live body");
  liveSummary.click();
  await frame();
  eq(liveDetails.open, true, "v3 disclosure opens on live subtree");
  eq(liveDetails.querySelector(".disclosure-copy")?.textContent || "", "Body v3", "v3 disclosure body rendered live");
  eq(bodyCalls, ["v2", "v3"], "v3 disclosure body callback ran");

  // While open, a rerender keeps the live open state and updates body + handlers.
  eq(renderer.render(view, { version: "v4" }, context), { ok: true, changed: true }, "v4 rerender while open");
  eq(liveDetails.open, true, "v4 keeps live disclosure open");
  eq(liveDetails.querySelector(".disclosure-copy")?.textContent || "", "Body v4", "v4 disclosure body updated");
  eq(bodyCalls, ["v2", "v3", "v4"], "v4 open build renders new body callback");
  liveSummary.click();
  await frame();
  eq(liveDetails.open, false, "v4 disclosure closes");
  eq(store.get("shared:details", null), false, "v4 disclosure stores closed");

  // The pager listener is re-bound to the v4 render callback and inserts into the live box.
  livePager.click();
  eq(Array.from(root.querySelectorAll(".pager-item")).map((node) => node.textContent), ["v4:1", "v4:2"], "v4 pager adds second live row");
  eq(store.get("pager:shared:list", 0), 2, "v4 pager stores count 2");
  eq(livePager.querySelectorAll("span").length, 2, "v4 pager label stays on live control");
  livePager.click();
  livePager.click();
  livePager.click();
  eq(Array.from(root.querySelectorAll(".pager-item")).map((node) => node.textContent), ["v4:1", "v4:2", "v4:3", "v4:4", "v4:5"], "v4 pager exhausts live rows");
  eq(store.get("pager:shared:list", 0), 5, "v4 pager stores full count");
  eq(root.querySelector(".pager-more"), null, "v4 pager removes live control when exhausted");

  // Chart keyboard, pointer and focus handlers operate on the reused live plot and points.
  livePlot.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
  eq(liveReadout.textContent, "v4:first", "chart ArrowRight activates first live point");
  check(livePoints[0].classList.contains("is-active") && livePoints[0].dataset.active === "true", "first live point active");
  check(!livePoints[1].classList.contains("is-active"), "second live point inactive");
  livePoints[1].dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
  eq(liveReadout.textContent, "v4:second", "chart End on live point activates last");
  check(livePoints[1].classList.contains("is-active") && livePoints[0].dataset.active === undefined, "active state moves to last live point");
  livePlot.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  eq(liveReadout.textContent, "", "chart Escape clears live readout");
  check(livePoints.every((point) => !point.classList.contains("is-active") && point.dataset.active === undefined), "chart Escape clears live points");
  livePoints[1].dispatchEvent(new Event("pointerover", { bubbles: true }));
  eq(liveReadout.textContent, "v4:second", "chart pointerover activates live point");
  check(livePoints[1].classList.contains("is-active"), "pointerover marks live point");
  livePoints[1].dispatchEvent(new Event("pointerout", { bubbles: true }));
  eq(liveReadout.textContent, "", "chart pointerout clears live readout");
  livePoints[0].dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
  eq(liveReadout.textContent, "v4:first", "chart focusin activates live point");
  check(livePoints[0].classList.contains("is-active"), "focusin marks live point");
  livePoints[0].dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
  eq(liveReadout.textContent, "", "chart focusout clears live readout");
  charts.hideTip();
  root.remove();
`)
	})

	t.Run("lazy component subtrees replace untracked listeners", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-lazy");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const bodyCalls = [];
  const pagerCalls = [];
  const items = [1, 2, 3];
  const view = {
    key: "lazy-components",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({
          version: model.version,
          bodyHandler: model.bodyHandler,
          pagerHandler: model.pagerHandler,
        }),
        build: () => {
          const version = model.version;
          const details = ui.disclosure(store, "lazy-details", "Summary " + version, () => {
            const button = ui.h("button", {
              type: "button",
              class: "body-button",
              "data-render-key": "body-button",
            }, "Body " + version);
            if (model.bodyHandler) {
              button.addEventListener("click", () => bodyCalls.push(version + ":body"));
            }
            return button;
          }, { label: "More" });
          const rows = ui.pager(store, "lazy-list", items, (item) => {
            const button = ui.h("button", {
              type: "button",
              class: "row-button",
              "data-render-key": "row:" + item,
            }, version + ":" + item);
            if (model.pagerHandler) {
              button.addEventListener("click", () => pagerCalls.push(version + ":" + item));
            }
            return button;
          }, 1, 1);
          return ui.h("section", { class: "lazy-components" }, details, rows);
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", bodyHandler: true, pagerHandler: true }, context),
    { ok: true, changed: true }, "lazy baseline");
  const details = root.querySelector('details[data-state-key="lazy-details"]');
  const summary = details.querySelector("summary");
  eq(details.querySelector(".body-button"), null, "lazy disclosure starts closed");
  summary.click();
  await frame();
  const bodyButton = details.querySelector(".body-button");
  check(Boolean(bodyButton), "lazy disclosure body created on first open");
  bodyButton.click();
  eq(bodyCalls, ["v1:body"], "lazy disclosure body handler fires once");
  root.querySelector('.pager-more').click();
  const rowTwo = root.querySelector('[data-render-key="row:2"]');
  check(Boolean(rowTwo), "lazy pager row appended");
  rowTwo.click();
  eq(pagerCalls, ["v1:2"], "lazy pager row handler fires once");

  eq(renderer.render(view, { version: "v2", bodyHandler: true, pagerHandler: true }, context),
    { ok: true, changed: true }, "lazy rerender v2");
  check(root.querySelector('details[data-state-key="lazy-details"]') === details, "disclosure reused across rerender");
  const bodyButtonV2 = details.querySelector(".body-button");
  const rowTwoV2 = root.querySelector('[data-render-key="row:2"]');
  check(bodyButtonV2 !== bodyButton, "first-open disclosure body rebuilt on reuse");
  check(rowTwoV2 !== rowTwo, "appended pager row rebuilt on reuse");
  bodyCalls.length = 0;
  bodyButtonV2.click();
  eq(bodyCalls, ["v2:body"], "rebuilt disclosure body runs only the current handler");
  pagerCalls.length = 0;
  rowTwoV2.click();
  eq(pagerCalls, ["v2:2"], "rebuilt pager row runs only the current handler");

  eq(renderer.render(view, { version: "v3", bodyHandler: false, pagerHandler: false }, context),
    { ok: true, changed: true }, "lazy rerender v3 without handlers");
  bodyCalls.length = 0;
  pagerCalls.length = 0;
  details.querySelector(".body-button").click();
  root.querySelector('[data-render-key="row:2"]').click();
  eq(bodyCalls, [], "candidate without body handler does not run old closure");
  eq(pagerCalls, [], "candidate without pager handler does not run old closure");
  root.remove();
`)
	})

	t.Run("renderer reuses nodes without EventTarget prototype", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-no-event-target");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  const view = {
    key: "no-event-target",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version }),
        build: () => ui.h("button", {
          type: "button",
          class: "action",
          "data-render-key": "action",
          onclick: () => calls.push(model.version),
        }, "Run"),
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  const originalEventTarget = window.EventTarget;
  let first;
  let second;
  try {
    window.EventTarget = { prototype: {} };
    first = renderer.render(view, { version: "v1" }, context);
    second = renderer.render(view, { version: "v2" }, context);
  } finally {
    window.EventTarget = originalEventTarget;
  }
  eq(first, { ok: true, changed: true }, "first render without EventTarget prototype");
  eq(second, { ok: true, changed: true }, "second render without EventTarget prototype");
  const button = root.querySelector(".action");
  check(button !== null, "button remains after reuse without EventTarget prototype");
  button.click();
  button.click();
  eq(calls, ["v2", "v2"], "without EventTarget prototype only the rebuilt v2 handler runs");
  root.remove();
`)
	})

	t.Run("consumed once listeners rebind and stay consumed on rollback", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-once");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  const shared = () => calls.push("once");
  const view = {
    key: "once-listeners",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, once: model.once }),
        build: () => {
          const button = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
          }, "Run");
          if (model.once) {
            button.addEventListener("click", shared, { once: true });
          }
          return button;
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", once: true }, context), { ok: true, changed: true }, "once baseline");
  const button = root.querySelector(".action");
  button.click();
  eq(calls, ["once"], "once listener fires first time");
  button.click();
  eq(calls, ["once"], "once listener does not fire twice on same node");
  eq(renderer.render(view, { version: "v2", once: true }, context), { ok: true, changed: true }, "once rerender");
  check(root.querySelector(".action") === button, "once button reused");
  button.click();
  eq(calls, ["once", "once"], "consumed once listener rebinds on reuse");
  button.click();
  eq(calls, ["once", "once"], "rebound once listener fires only once");
  root.remove();

  const rollbackRoot = makeRoot("patch-once-rollback");
  const rollbackRenderer = patch.createRenderer({ root: rollbackRoot, document: document, window: window });
  const rollbackCalls = [];
  const oldOnce = () => rollbackCalls.push("old-once");
  const rollbackView = {
    key: "once-rollback",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, rows: model.rows }),
        build: () => {
          const action = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
          }, "Run");
          if (model.once) {
            action.addEventListener("click", oldOnce, { once: true });
          }
          return ui.h("section", { class: "once-rollback" },
            action,
            ui.h("div", { class: "rows" },
              model.rows.map((row) => ui.h("span", { "data-render-key": "row:" + row }, row))));
        },
      }];
    },
  };
  eq(rollbackRenderer.render(rollbackView, { version: "v1", once: true, rows: ["a"] }, context),
    { ok: true, changed: true }, "once rollback baseline");
  const rollbackButton = rollbackRoot.querySelector(".action");
  rollbackButton.click();
  eq(rollbackCalls, ["old-once"], "once listener consumed before rollback");
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("once rollback failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = rollbackRenderer.render(rollbackView, { version: "v2", once: false, rows: ["a", "b"] }, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "once rollback failure reported");
  eq(insertCalls, 1, "once rollback failure injected once");
  rollbackButton.click();
  eq(rollbackCalls, ["old-once"], "rollback does not revive a consumed once listener");
  eq(rollbackRenderer.render(rollbackView, { version: "v2", once: false, rows: ["a", "b"] }, context),
    { ok: true, changed: true }, "once rollback retry commits");
  rollbackButton.click();
  eq(rollbackCalls, ["old-once"], "retry without once listener keeps old closure gone");
  rollbackRoot.remove();
`)
	})

	t.Run("listener rollback preserves trigger order", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-listener-order");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  const view = {
    key: "listener-order",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, rows: model.rows }),
        build: () => {
          const version = model.version;
          const button = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
          }, "Run");
          button.addEventListener("click", () => calls.push(version + ":A"));
          button.addEventListener("click", () => calls.push(version + ":B"));
          return ui.h("section", { class: "order" },
            button,
            ui.h("div", { class: "rows" },
              model.rows.map((row) => ui.h("span", { "data-render-key": "row:" + row }, row))));
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", rows: ["a"] }, context), { ok: true, changed: true }, "order baseline");
  const button = root.querySelector(".action");
  button.click();
  eq(calls, ["v1:A", "v1:B"], "baseline listener order");
  calls.length = 0;
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("listener order rollback failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, { version: "v2", rows: ["a", "b"] }, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "listener order rollback failure reported");
  eq(insertCalls, 1, "listener order failure injected once");
  button.click();
  eq(calls, ["v1:A", "v1:B"], "rollback restores listeners in original order");
  calls.length = 0;
  eq(renderer.render(view, { version: "v2", rows: ["a", "b"] }, context), { ok: true, changed: true }, "listener order retry");
  button.click();
  eq(calls, ["v2:A", "v2:B"], "retry activates new listeners in order exactly once");
  root.remove();
`)
	})

	t.Run("listener rollback keeps shared callbacks and dispatch order", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const sharedCalls = [];
  const callsPush = (label) => sharedCalls.push(label);
  const F = () => sharedCalls.push("F");
  F.label = "F";
  const G = () => sharedCalls.push("G");
  G.label = "G";
  const A = () => sharedCalls.push("A");
  A.label = "A";
  const B = () => sharedCalls.push("B");
  B.label = "B";
  // Keep per-scenario captures isolated while sharing callback identity across builds.
  const run = (id, oldHandlers, newHandlers, oldLabels, newLabels) => {
    sharedCalls.length = 0;
    const root = makeRoot(id);
    const store = patch.createUiStore();
    const renderer = patch.createRenderer({ root: root, document: document, window: window });
    const view = {
      key: id,
      blocks(model) {
        return [{
          key: "main",
          signature: patch.stableSignature({ version: model.version, rows: model.rows, handlers: model.handlers.map((h) => h.label) }),
          build: () => {
            const button = ui.h("button", {
              type: "button",
              class: "action",
              "data-render-key": "action",
            }, "Run");
            for (const handler of model.handlers) {
              button.addEventListener("click", handler);
            }
            return ui.h("section", { class: "shared" },
              button,
              ui.h("div", { class: "rows" },
                model.rows.map((row) => ui.h("span", { "data-render-key": "row:" + row }, row))));
          },
        }];
      },
    };
    const context = { ui: store, locale: "en" };
    eq(renderer.render(view, { version: "v1", rows: ["a"], handlers: oldHandlers }, context),
      { ok: true, changed: true }, id + ": baseline");
    const button = root.querySelector(".action");
    button.click();
    eq(sharedCalls, oldLabels, id + ": baseline dispatch");
    sharedCalls.length = 0;
    const originalInsert = Node.prototype.insertBefore;
    let insertCalls = 0;
    Node.prototype.insertBefore = function(node, ref) {
      insertCalls += 1;
      if (insertCalls === 1) {
        Node.prototype.insertBefore = originalInsert;
        throw new Error(id + " rollback failure");
      }
      return originalInsert.call(this, node, ref);
    };
    const originalRemove = EventTarget.prototype.removeEventListener;
    const removed = [];
    EventTarget.prototype.removeEventListener = function(type, listener, options) {
      removed.push(listener);
      return originalRemove.call(this, type, listener, options);
    };
    let failed;
    try {
      failed = renderer.render(view, { version: "v2", rows: ["a", "b"], handlers: newHandlers }, context);
    } finally {
      EventTarget.prototype.removeEventListener = originalRemove;
      Node.prototype.insertBefore = originalInsert;
    }
    eq(failed.ok, false, id + ": rollback failure reported");
    eq(insertCalls, 1, id + ": rollback failure injected once");
    if (id === "shared-add") {
      check(!removed.includes(F), id + ": rollback keeps shared callback without removing it");
    } else {
      const counts = new Map();
      for (const fn of removed) {
        counts.set(fn, (counts.get(fn) || 0) + 1);
      }
      check(removed.length === 2 && counts.get(A) === 1 && counts.get(B) === 1,
        id + ": reorder moves each shared callback at most once");
    }
    button.click();
    eq(sharedCalls, oldLabels, id + ": rollback restores shared listeners and dispatch order");
    sharedCalls.length = 0;
    eq(renderer.render(view, { version: "v2", rows: ["a", "b"], handlers: newHandlers }, context),
      { ok: true, changed: true }, id + ": retry commits");
    button.click();
    eq(sharedCalls, newLabels, id + ": retry dispatches new listeners once in order");
    root.remove();
  };
  run("shared-add", [F], [F, G], ["F"], ["F", "G"]);
  run("shared-reorder", [A, B], [B, A], ["A", "B"], ["B", "A"]);
`)
	})

	t.Run("removing an old listener failing restores the old order", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-remove-throw");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const calls = [];
  const A = () => calls.push("A");
  const B = () => calls.push("B");
  const C = () => calls.push("C");
  const view = {
    key: "remove-throw",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version, handlers: model.handlers.map((handler) => handler.tag) }),
        build: () => {
          const button = ui.h("button", {
            type: "button",
            class: "action",
            "data-render-key": "action",
          }, "Run");
          for (const handler of model.handlers) {
            button.addEventListener("click", handler.fn);
          }
          return button;
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1", handlers: [{ tag: "A", fn: A }, { tag: "B", fn: B }] }, context),
    { ok: true, changed: true }, "remove throw baseline");
  const button = root.querySelector(".action");
  button.click();
  eq(calls, ["A", "B"], "remove throw baseline order");
  calls.length = 0;
  const originalRemove = EventTarget.prototype.removeEventListener;
  let removals = 0;
  EventTarget.prototype.removeEventListener = function(type, listener, options) {
    if (this === button && type === "click") {
      removals += 1;
      if (removals === 2) {
        EventTarget.prototype.removeEventListener = originalRemove;
        throw new Error("remove listener failure");
      }
    }
    return originalRemove.call(this, type, listener, options);
  };
  let failed;
  try {
    failed = renderer.render(view, { version: "v2", handlers: [{ tag: "C", fn: C }] }, context);
  } finally {
    EventTarget.prototype.removeEventListener = originalRemove;
  }
  eq(failed.ok, false, "remove throw failure reported");
  check(removals >= 2, "remove throw injected on second removal: " + removals);
  button.click();
  eq(calls, ["A", "B"], "remove throw restores old listeners in original order");
  calls.length = 0;
  eq(renderer.render(view, { version: "v2", handlers: [{ tag: "C", fn: C }] }, context),
    { ok: true, changed: true }, "remove throw retry commits");
  button.click();
  eq(calls, ["C"], "remove throw retry activates only the new listener");
  root.remove();
`)
	})

	t.Run("lazy DocumentFragment subtrees replace untracked listeners", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-lazy-fragment");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const bodyCalls = [];
  const pagerCalls = [];
  const wrapFragment = (button) => {
    const fragment = document.createDocumentFragment();
    const wrap = ui.h("div", { class: "fragment-wrap" });
    wrap.appendChild(button);
    fragment.appendChild(wrap);
    return fragment;
  };
  const view = {
    key: "lazy-fragment",
    blocks(model) {
      return [{
        key: "main",
        signature: patch.stableSignature({ version: model.version }),
        build: () => {
          const version = model.version;
          const details = ui.disclosure(store, "fragment-details", "Summary " + version, () => {
            const button = ui.h("button", {
              type: "button",
              class: "body-button",
              "data-render-key": "body-button",
            }, "Body " + version);
            button.addEventListener("click", () => bodyCalls.push(version + ":body"));
            return wrapFragment(button);
          }, { label: "More" });
          const rows = ui.pager(store, "fragment-list", [1, 2, 3], (item) => {
            const button = ui.h("button", {
              type: "button",
              class: "row-button",
              "data-render-key": "row:" + item,
            }, version + ":" + item);
            button.addEventListener("click", () => pagerCalls.push(version + ":" + item));
            return wrapFragment(button);
          }, 1, 1);
          return ui.h("section", { class: "lazy-fragment" }, details, rows);
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, { version: "v1" }, context), { ok: true, changed: true }, "fragment baseline");
  const details = root.querySelector('details[data-state-key="fragment-details"]');
  details.querySelector("summary").click();
  await frame();
  const bodyButton = details.querySelector(".body-button");
  check(Boolean(bodyButton), "fragment disclosure body created on open");
  bodyButton.click();
  eq(bodyCalls, ["v1:body"], "fragment body handler fires once");
  root.querySelector(".pager-more").click();
  const rowTwo = root.querySelector('[data-render-key="row:2"]');
  check(Boolean(rowTwo), "fragment pager row appended");
  rowTwo.click();
  eq(pagerCalls, ["v1:2"], "fragment pager row handler fires once");

  const bodyWrap = bodyButton.parentElement;
  const rowWrap = rowTwo.parentElement;
  check(bodyWrap && bodyWrap.classList.contains("fragment-wrap"), "fragment disclosure button sits at depth two");
  check(rowWrap && rowWrap.classList.contains("fragment-wrap"), "fragment pager row sits at depth two");
  eq(renderer.render(view, { version: "v2" }, context), { ok: true, changed: true }, "fragment rerender v2");
  const bodyButtonV2 = details.querySelector(".body-button");
  const rowTwoV2 = root.querySelector('[data-render-key="row:2"]');
  check(bodyButtonV2 !== bodyButton, "fragment disclosure body rebuilt on reuse");
  check(rowTwoV2 !== rowTwo, "fragment pager row rebuilt on reuse");
  check(bodyButtonV2.parentElement !== bodyWrap, "fragment disclosure wrapper rebuilt on reuse");
  check(rowTwoV2.parentElement !== rowWrap, "fragment pager wrapper rebuilt on reuse");
  bodyCalls.length = 0;
  pagerCalls.length = 0;
  bodyButtonV2.click();
  rowTwoV2.click();
  eq(bodyCalls, ["v2:body"], "fragment disclosure body runs only the current handler");
  eq(pagerCalls, ["v2:2"], "fragment pager row runs only the current handler");
  root.remove();
`)
	})

	t.Run("once listeners keep callback identity dedup and removal", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const makeOnceView = (rootId, setup) => {
    const root = makeRoot(rootId);
    const store = patch.createUiStore();
    const renderer = patch.createRenderer({ root: root, document: document, window: window });
    const calls = [];
    const view = {
      key: rootId,
      blocks(model) {
        return [{
          key: "main",
          signature: patch.stableSignature({ version: model.version }),
          build: () => {
            const button = ui.h("button", {
              type: "button",
              class: "action",
              "data-render-key": "action",
            }, "Run");
            setup(button, calls);
            return button;
          },
        }];
      },
    };
    eq(renderer.render(view, { version: "v1" }, { ui: store, locale: "en" }),
      { ok: true, changed: true }, rootId + ": render");
    const button = root.querySelector(".action");
    return { root, button, calls, renderer, view, store, context: { ui: store, locale: "en" } };
  };

  const duplicate = makeOnceView("once-duplicate", (button, calls) => {
    const shared = () => calls.push("shared");
    button.addEventListener("click", shared, { once: true });
    button.addEventListener("click", shared, { once: true });
    button.addEventListener("click", shared, { once: true });
  });
  duplicate.button.click();
  duplicate.button.click();
  eq(duplicate.calls, ["shared"], "duplicate once registration is deduped by callback identity");
  duplicate.root.remove();

  const removed = makeOnceView("once-removed", (button, calls) => {
    const shared = () => calls.push("shared");
    button.addEventListener("click", shared, { once: true });
    button.removeEventListener("click", shared);
  });
  removed.button.click();
  eq(removed.calls, [], "removeEventListener removes a once listener by callback identity");
  removed.root.remove();

  const captureRemoved = makeOnceView("once-capture-removed", (button, calls) => {
    const shared = () => calls.push("shared");
    button.addEventListener("click", shared, { once: true, capture: true });
    button.removeEventListener("click", shared, true);
  });
  captureRemoved.button.click();
  eq(captureRemoved.calls, [], "removeEventListener matches the capture flag for once listeners");
  captureRemoved.root.remove();

  const runtime = makeOnceView("once-runtime-removed", (button, calls) => {
    button.sharedOnce = () => calls.push("shared");
    button.addEventListener("click", button.sharedOnce, { once: true });
  });
  runtime.button.removeEventListener("click", runtime.button.sharedOnce);
  runtime.button.click();
  eq(runtime.calls, [], "runtime removeEventListener removes a once listener registered in build");

  const lateDuplicate = makeOnceView("once-late-duplicate", (button, calls) => {
    button.sharedOnce = () => calls.push("shared");
    button.addEventListener("click", button.sharedOnce, { once: true });
  });
  lateDuplicate.button.addEventListener("click", lateDuplicate.button.sharedOnce, { once: true });
  lateDuplicate.button.click();
  lateDuplicate.button.click();
  eq(lateDuplicate.calls, ["shared"], "late duplicate once registration keeps callback identity");
  lateDuplicate.root.remove();
  runtime.root.remove();
`)
	})

	t.Run("once capture matching and consumed runtime re-add", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const makeOnceView = (rootId, setup) => {
    const root = makeRoot(rootId);
    const store = patch.createUiStore();
    const renderer = patch.createRenderer({ root: root, document: document, window: window });
    const calls = [];
    const view = {
      key: rootId,
      blocks(model) {
        return [{
          key: "main",
          signature: patch.stableSignature({ version: model.version }),
          build: () => {
            const button = ui.h("button", {
              type: "button",
              class: "action",
              "data-render-key": "action",
            }, "Run");
            setup(button, calls);
            return button;
          },
        }];
      },
    };
    eq(renderer.render(view, { version: "v1" }, { ui: store, locale: "en" }),
      { ok: true, changed: true }, rootId + ": render");
    return { root, button: root.querySelector(".action"), calls };
  };

  const mismatch = makeOnceView("once-capture-mismatch", (button, calls) => {
    button.shared = () => calls.push("shared");
    button.addEventListener("click", button.shared, { once: true, capture: true });
    button.removeEventListener("click", button.shared);
  });
  mismatch.button.click();
  mismatch.button.click();
  eq(mismatch.calls, ["shared"], "default remove keeps a capture once listener and it fires once");
  mismatch.root.remove();

  const both = makeOnceView("once-capture-both", (button, calls) => {
    const child = document.createElement("span");
    child.className = "inner";
    button.appendChild(child);
    child.addEventListener("click", () => calls.push("child"));
    const shared = () => calls.push("shared");
    button.shared = shared;
    button.addEventListener("click", shared, { once: true, capture: true });
    button.addEventListener("click", shared, { once: true });
    button.removeEventListener("click", shared);
  });
  both.button.querySelector(".inner").click();
  eq(both.calls, ["shared", "child"], "default remove drops only the matching bubble once listener");
  both.button.querySelector(".inner").click();
  eq(both.calls, ["shared", "child", "child"], "remaining capture once listener is consumed after firing");
  both.root.remove();

  const captureRemoved = makeOnceView("once-capture-only-removed", (button, calls) => {
    const child = document.createElement("span");
    child.className = "inner";
    button.appendChild(child);
    child.addEventListener("click", () => calls.push("child"));
    const shared = () => calls.push("shared");
    button.shared = shared;
    button.addEventListener("click", shared, { once: true, capture: true });
    button.addEventListener("click", shared, { once: true });
    button.removeEventListener("click", shared, true);
  });
  captureRemoved.button.querySelector(".inner").click();
  eq(captureRemoved.calls, ["child", "shared"], "capture remove drops only the matching capture once listener");
  captureRemoved.button.querySelector(".inner").click();
  eq(captureRemoved.calls, ["child", "shared", "child"], "remaining bubble once listener is consumed after firing");
  captureRemoved.root.remove();

  const consumed = makeOnceView("once-consumed-readd", (button, calls) => {
    button.shared = () => calls.push("shared");
    button.addEventListener("click", button.shared, { once: true });
  });
  consumed.button.click();
  consumed.button.click();
  eq(consumed.calls, ["shared"], "once listener fires once before runtime re-add");
  consumed.button.addEventListener("click", consumed.button.shared, { once: true });
  consumed.button.addEventListener("click", consumed.button.shared, { once: true });
  consumed.button.click();
  eq(consumed.calls, ["shared", "shared"], "runtime re-add after consumption fires the same callback again once");
  consumed.button.click();
  eq(consumed.calls, ["shared", "shared"], "runtime re-added once listener stays consumed after one trigger");
  consumed.root.remove();
`)
	})

	t.Run("vars update and rollback use CSSOM custom properties", func(t *testing.T) {
		evaluateRedesignPatchChecks(t, ctx, `
  const root = makeRoot("patch-vars");
  const store = patch.createUiStore();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let events = 0;
  const onCommit = () => { events += 1; };
  document.addEventListener("devflow:render-commit", onCommit);
  const builds = { bars: 0 };
  const view = {
    key: "vars",
    blocks(model) {
      return [{
        key: "bars",
        signature: patch.stableSignature({ tone: model.tone, segments: model.segments }),
        build: () => {
          builds.bars += 1;
          return ui.h("section", { class: "bars", "data-tone": model.tone },
            ui.h("div", { class: "segments" },
              model.segments.map((seg) => ui.h("i", {
                class: "segment",
                "data-render-key": "seg:" + seg.id,
                title: seg.title,
                vars: seg.vars,
              }))
            )
          );
        },
      }];
    },
  };
  const context = { ui: store, locale: "en" };
  eq(renderer.render(view, {
    tone: "idle",
    segments: [
      { id: "a", title: "A", vars: { "--share": "2", "--fill": "40%" } },
      { id: "b", title: "B", vars: { "--share": "1" } },
    ],
  }, context), { ok: true, changed: true }, "vars baseline");
  const segA = root.querySelector('[data-render-key="seg:a"]');
  const segB = root.querySelector('[data-render-key="seg:b"]');
  const segAStyle = segA.style;
  const styleProto = Object.getPrototypeOf(segAStyle);
  const originalSetProperty = styleProto.setProperty;
  const originalRemoveProperty = styleProto.removeProperty;
  const styleOps = [];
  const setAttrStyleCalls = [];
  const removeAttrStyleCalls = [];
  const originalSetAttribute = Element.prototype.setAttribute;
  const originalRemoveAttribute = Element.prototype.removeAttribute;
  Element.prototype.setAttribute = function(name, value) {
    if (name === "style") {
      setAttrStyleCalls.push(value);
      throw new Error("CSP blocked style attribute write");
    }
    return originalSetAttribute.call(this, name, value);
  };
  Element.prototype.removeAttribute = function(name) {
    if (name === "style") {
      removeAttrStyleCalls.push(name);
      throw new Error("CSP blocked style attribute removal");
    }
    return originalRemoveAttribute.call(this, name);
  };
  styleProto.setProperty = function(name, value, priority) {
    if (this === segAStyle) {
      styleOps.push(["set", name, value]);
    }
    return originalSetProperty.call(this, name, value, priority);
  };
  styleProto.removeProperty = function(name) {
    if (this === segAStyle) {
      styleOps.push(["remove", name]);
    }
    return originalRemoveProperty.call(this, name);
  };
  let second;
  try {
    second = renderer.render(view, {
      tone: "warn",
      segments: [
        { id: "a", title: "A2", vars: { "--share": "7", "--tone": "warn" } },
        { id: "b", title: "B", vars: { "--share": "1" } },
      ],
    }, context);
  } finally {
    Element.prototype.setAttribute = originalSetAttribute;
    Element.prototype.removeAttribute = originalRemoveAttribute;
    styleProto.setProperty = originalSetProperty;
    styleProto.removeProperty = originalRemoveProperty;
  }
  eq(second, { ok: true, changed: true }, "vars update commits");
  eq(events, 2, "vars update commit event");
  check(root.querySelector('[data-render-key="seg:a"]') === segA, "vars segment reused");
  check(root.querySelector('[data-render-key="seg:b"]') === segB, "unchanged segment reused");
  eq(segA.style.getPropertyValue("--share"), "7", "var updated via CSSOM");
  eq(segA.style.getPropertyValue("--tone"), "warn", "new var added via CSSOM");
  eq(segA.style.getPropertyValue("--fill"), "", "removed var cleared via CSSOM");
  eq(segB.style.getPropertyValue("--share"), "1", "unchanged var intact");
  eq(segA.getAttribute("title"), "A2", "non-style attribute updated");
  eq(root.querySelector('[data-block-key="bars"]').getAttribute("data-tone"), "warn", "block attribute updated");
  eq(setAttrStyleCalls, [], "no whole style attribute set");
  eq(removeAttrStyleCalls, [], "no style attribute removal");
  check(styleOps.some((op) => op[0] === "set" && op[1] === "--share" && op[2] === "7"), "setProperty called for changed var");
  check(styleOps.some((op) => op[0] === "set" && op[1] === "--tone"), "setProperty called for added var");
  check(styleOps.some((op) => op[0] === "remove" && op[1] === "--fill"), "removeProperty called for dropped var");
  const beforeRollback = root.innerHTML;
  const originalInsert = Node.prototype.insertBefore;
  let insertCalls = 0;
  Node.prototype.insertBefore = function(node, ref) {
    insertCalls += 1;
    if (insertCalls === 1) {
      Node.prototype.insertBefore = originalInsert;
      throw new Error("vars rollback failure");
    }
    return originalInsert.call(this, node, ref);
  };
  let failed;
  try {
    failed = renderer.render(view, {
      tone: "critical",
      segments: [
        { id: "a", title: "A3", vars: { "--share": "9", "--fill": "50%" } },
        { id: "b", title: "B", vars: { "--share": "1" } },
        { id: "c", title: "C", vars: { "--share": "1" } },
      ],
    }, context);
  } finally {
    Node.prototype.insertBefore = originalInsert;
  }
  eq(failed.ok, false, "vars rollback failure reported");
  eq(insertCalls, 1, "vars rollback failure injected once");
  eq(events, 2, "failed vars render emits no commit");
  eq(segA.style.getPropertyValue("--share"), "7", "share restored on rollback");
  eq(segA.style.getPropertyValue("--tone"), "warn", "removed var restored on rollback");
  eq(segA.style.getPropertyValue("--fill"), "", "added var removed on rollback");
  eq(segA.getAttribute("title"), "A2", "title restored on rollback");
  eq(root.querySelector('[data-render-key="seg:c"]'), null, "new segment absent after rollback");
  eq(root.innerHTML, beforeRollback, "vars rollback restores markup");
  const stableSegments = [
    { id: "a", title: "A3", vars: { "--share": "9", "--fill": "50%" } },
    { id: "b", title: "B", vars: { "--share": "1" } },
    { id: "c", title: "C", vars: { "--share": "1" } },
  ];
  eq(renderer.render(view, { tone: "critical", segments: stableSegments }, context),
    { ok: true, changed: true }, "vars retry commits");
  eq(events, 3, "vars retry commit event");
  eq(segA.style.getPropertyValue("--share"), "9", "retry updates share");
  eq(segA.style.getPropertyValue("--fill"), "50%", "retry adds fill");
  eq(segA.style.getPropertyValue("--tone"), "", "retry removes tone");
  let failTone = true;
  styleProto.setProperty = function(name, value, priority) {
    if (failTone && this === segAStyle && name === "--tone") {
      failTone = false;
      throw new Error("injected CSSOM failure");
    }
    return originalSetProperty.call(this, name, value, priority);
  };
  let failedStyle;
  try {
    failedStyle = renderer.render(view, {
      tone: "critical",
      segments: [
        { id: "a", title: "A4", vars: { "--share": "11", "--tone": "info" } },
        { id: "b", title: "B", vars: { "--share": "1" } },
        { id: "c", title: "C", vars: { "--share": "1" } },
      ],
    }, context);
  } finally {
    styleProto.setProperty = originalSetProperty;
  }
  eq(failedStyle.ok, false, "CSSOM failure returns failure");
  eq(failTone, false, "CSSOM failure injected once");
  eq(events, 3, "CSSOM failure emits no commit");
  eq(segA.style.getPropertyValue("--share"), "9", "share restored after CSSOM failure");
  eq(segA.style.getPropertyValue("--fill"), "50%", "fill restored after CSSOM failure");
  eq(segA.style.getPropertyValue("--tone"), "", "tone not added after CSSOM failure");
  eq(segA.getAttribute("title"), "A3", "title restored after CSSOM failure");
  eq(renderer.render(view, {
    tone: "critical",
    segments: [
      { id: "a", title: "A4", vars: { "--share": "11", "--tone": "info" } },
      { id: "b", title: "B", vars: { "--share": "1" } },
      { id: "c", title: "C", vars: { "--share": "1" } },
    ],
  }, context), { ok: true, changed: true }, "CSSOM failure retry commits");
  eq(events, 4, "CSSOM retry commit event");
  eq(segA.style.getPropertyValue("--share"), "11", "retry updates share after CSSOM failure");
  eq(segA.style.getPropertyValue("--tone"), "info", "retry adds tone after CSSOM failure");
  eq(segA.style.getPropertyValue("--fill"), "", "retry drops fill after CSSOM failure");
  eq(segA.getAttribute("title"), "A4", "retry updates title after CSSOM failure");
  root.remove();
  document.removeEventListener("devflow:render-commit", onCommit);
`)
	})
}
