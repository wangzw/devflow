// Signature-driven keyed renderer: builds changed blocks off-document, commits
// them in one transaction and preserves focus, open state, scroll and selection.
// Rollback undoes partial DOM changes; declaration or build failures never touch
// the live document.

const BLOCK_KEY = "data-block-key";
const RENDER_KEY = "data-render-key";
const FOCUS_KEY = "data-focus-key";
const STATE_KEY = "data-state-key";
const SCROLL_KEY = "data-scroll-key";
const LAZY_SUBTREE = Symbol.for("devflow.lazy-listeners");

function canonical(value) {
  if (value === null || value === undefined) {
    return null;
  }
  if (Array.isArray(value)) {
    return value.map(canonical);
  }
  if (typeof value === "object") {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = canonical(value[key]);
    }
    return sorted;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : String(value);
  }
  if (typeof value === "string" || typeof value === "boolean") {
    return value;
  }
  return String(value);
}

export function stableSignature(value) {
  return JSON.stringify(canonical(value));
}

function forEachElement(node, visit) {
  if (!node) {
    return;
  }
  if (node.nodeType === 1) {
    visit(node);
  }
  const children = node.childNodes ? Array.from(node.childNodes) : [];
  for (const child of children) {
    forEachElement(child, visit);
  }
}

export function createUiStore(initial) {
  const state = new Map();
  if (initial instanceof Map) {
    for (const [key, value] of initial) {
      state.set(key, value);
    }
  } else if (initial && typeof initial === "object") {
    for (const [key, value] of Object.entries(initial)) {
      state.set(key, value);
    }
  }
  return {
    get(key, fallback) {
      return state.has(key) ? state.get(key) : fallback;
    },
    set(key, value) {
      state.set(key, value);
    },
    has(key) {
      return state.has(key);
    },
    delete(key) {
      return state.delete(key);
    },
  };
}

export function createRenderer(options) {
  const opts = options && typeof options === "object" ? options : {};
  const doc = opts.document || (typeof document !== "undefined" ? document : null);
  const win = opts.window || (doc && doc.defaultView) || (typeof window !== "undefined" ? window : null);
  const root = opts.root || null;
  if (!root || !doc) {
    throw new Error("createRenderer requires root and document");
  }
  let currentView = null;
  let signatures = new Map();
  const appliedListeners = new WeakMap();

  function failure(error) {
    const value = error instanceof Error ? error : new Error(String(error));
    return { ok: false, changed: false, error: value };
  }

  function childIndex(parent, node) {
    return Array.prototype.indexOf.call(parent.childNodes, node);
  }

  function compatible(existing, candidate) {
    if (existing.nodeType !== candidate.nodeType) {
      return false;
    }
    if (existing.nodeType !== 1) {
      return existing.nodeType === 3 || existing.nodeType === 8;
    }
    return existing.namespaceURI === candidate.namespaceURI && existing.tagName === candidate.tagName;
  }

  function renderKeyOf(node) {
    return node.nodeType === 1 ? node.getAttribute(RENDER_KEY) || "" : "";
  }

  // Every live mutation records its inverse before the next one runs, so a
  // thrown DOM operation can be undone in reverse order.
  function insertBefore(parent, node, ref, undo) {
    const oldParent = node.parentNode;
    const oldIndex = oldParent ? childIndex(oldParent, node) : -1;
    parent.insertBefore(node, ref);
    undo.push(() => {
      if (oldParent === parent) {
        if (childIndex(parent, node) === oldIndex) {
          return;
        }
        const target = parent.childNodes[Math.min(oldIndex, parent.childNodes.length)] || null;
        if (target !== node) {
          parent.insertBefore(node, target);
        }
      } else if (node.parentNode === parent) {
        parent.removeChild(node);
      }
    });
  }

  function removeNode(parent, node, undo) {
    const index = childIndex(parent, node);
    parent.removeChild(node);
    undo.push(() => {
      if (node.parentNode && node.parentNode !== parent) {
        node.parentNode.removeChild(node);
      }
      const target = parent.childNodes[Math.min(index, parent.childNodes.length)] || null;
      parent.insertBefore(node, target);
    });
  }

  function setAttr(element, name, value, undo) {
    const old = element.getAttribute(name);
    if (old === value) {
      return;
    }
    element.setAttribute(name, value);
    undo.push(() => {
      if (old === null) {
        element.removeAttribute(name);
      } else {
        element.setAttribute(name, old);
      }
    });
  }

  function removeAttr(element, name, undo) {
    const old = element.getAttribute(name);
    if (old === null) {
      return;
    }
    element.removeAttribute(name);
    undo.push(() => element.setAttribute(name, old));
  }

  function preserveAttr(element, name) {
    if (element.tagName === "DETAILS" && name === "open") {
      return true;
    }
    return name === "aria-expanded" && element.hasAttribute(STATE_KEY);
  }

  function syncAttributes(existing, candidate, undo) {
    const desired = new Map();
    for (const attr of Array.from(candidate.attributes)) {
      if (attr.name === "style") {
        continue;
      }
      desired.set(attr.name, attr.value);
    }
    for (const [name, value] of desired) {
      if (!preserveAttr(existing, name)) {
        setAttr(existing, name, value, undo);
      }
    }
    for (const attr of Array.from(existing.attributes)) {
      if (attr.name !== "style" && !desired.has(attr.name) && !preserveAttr(existing, attr.name)) {
        removeAttr(existing, attr.name, undo);
      }
    }
  }

  function styleMap(element) {
    const map = new Map();
    const style = element && element.style;
    if (!style) {
      return map;
    }
    for (let i = 0; i < style.length; i += 1) {
      const name = style.item(i);
      if (!name) {
        continue;
      }
      map.set(name, {
        value: style.getPropertyValue(name),
        priority: style.getPropertyPriority(name),
      });
    }
    return map;
  }

  // Inline styles come from CSSOM custom properties, so sync each declaration
  // instead of replacing the style attribute under a strict style-src policy.
  function syncStyle(existing, candidate, undo) {
    if (!existing || !candidate || !existing.style || !candidate.style) {
      return;
    }
    const desired = styleMap(candidate);
    const current = styleMap(existing);
    for (const [name, entry] of current) {
      if (desired.has(name)) {
        continue;
      }
      existing.style.removeProperty(name);
      undo.push(() => {
        existing.style.setProperty(name, entry.value, entry.priority);
      });
    }
    for (const [name, entry] of desired) {
      const old = current.get(name);
      if (old && old.value === entry.value && old.priority === entry.priority) {
        continue;
      }
      existing.style.setProperty(name, entry.value, entry.priority);
      undo.push(() => {
        if (old === undefined) {
          existing.style.removeProperty(name);
        } else {
          existing.style.setProperty(name, old.value, old.priority);
        }
      });
    }
  }

  function listenerEntry(type, listener, options) {
    if (typeof options === "boolean") {
      return {
        type: String(type), listener, capture: options, once: false, passive: false,
        signal: null, options, native: null, consumed: false,
      };
    }
    if (options && typeof options === "object") {
      return {
        type: String(type),
        listener,
        capture: Boolean(options.capture),
        once: Boolean(options.once),
        passive: Boolean(options.passive),
        signal: options.signal || null,
        options,
        native: null,
        consumed: false,
      };
    }
    return {
      type: String(type), listener, capture: false, once: false, passive: false,
      signal: null, options: undefined, native: null, consumed: false,
    };
  }

  function isLazySubtree(node) {
    return Boolean(node && node[LAZY_SUBTREE]);
  }

  function nativeListener(entry) {
    if (!entry.once) {
      return entry.listener;
    }
    if (!entry.native) {
      entry.native = function onceListener(...args) {
        entry.consumed = true;
        if (typeof entry.listener === "function") {
          return entry.listener.apply(this, args);
        }
        if (entry.listener && typeof entry.listener.handleEvent === "function") {
          return entry.listener.handleEvent.apply(entry.listener, args);
        }
        return undefined;
      };
    }
    return entry.native;
  }

  function listenerNative(entry) {
    return entry.once ? nativeListener(entry) : entry.listener;
  }

  function sameListeners(left, right) {
    if (left === right) {
      return true;
    }
    if (!left || !right || left.length !== right.length) {
      return false;
    }
    for (let i = 0; i < left.length; i += 1) {
      const a = left[i];
      const b = right[i];
      if (a.type !== b.type || a.listener !== b.listener || a.capture !== b.capture
        || a.once !== b.once || a.passive !== b.passive || a.signal !== b.signal
        || (a.once && a.consumed)) {
        return false;
      }
    }
    return true;
  }

  function addListenerEntry(element, entry) {
    if (entry.once && entry.consumed) {
      return;
    }
    element.addEventListener(entry.type, listenerNative(entry), entry.options);
  }

  function removeListenerEntry(element, entry) {
    element.removeEventListener(entry.type, listenerNative(entry), entry.capture);
  }

  function syncListeners(existing, candidate, undo, listeners) {
    if (!listeners || !listeners.captured) {
      return;
    }
    const oldList = listeners.applied.get(existing) || [];
    const newList = listeners.captured.get(candidate) || [];
    if (sameListeners(oldList, newList)) {
      return;
    }
    const restore = [];
    try {
      for (const entry of oldList) {
        removeListenerEntry(existing, entry);
        if (!(entry.once && entry.consumed)) {
          restore.push(() => addListenerEntry(existing, entry));
        }
      }
      for (const entry of newList) {
        addListenerEntry(existing, entry);
        restore.push(() => removeListenerEntry(existing, entry));
      }
    } catch (error) {
      restoreEntries(restore);
      throw error;
    }
    if (newList.length === 0) {
      listeners.applied.delete(existing);
    } else {
      listeners.applied.set(existing, newList.slice());
    }
    undo.push(() => {
      restoreEntries(restore);
      if (oldList.length === 0) {
        listeners.applied.delete(existing);
      } else {
        listeners.applied.set(existing, oldList.slice());
      }
    });
  }

  function restoreEntries(restore) {
    // Replay restoration in forward order so multiple listeners of one type
    // come back in their original order; reverse order would swap them.
    for (let i = 0; i < restore.length; i += 1) {
      try {
        restore[i]();
      } catch {
        // Keep restoring the remaining listeners.
      }
    }
  }

  function patchNode(existing, candidate, undo, listeners) {
    if (existing.nodeType !== 1) {
      if (existing.nodeValue !== candidate.nodeValue) {
        const old = existing.nodeValue;
        existing.nodeValue = candidate.nodeValue;
        undo.push(() => {
          existing.nodeValue = old;
        });
      }
      return;
    }
    syncAttributes(existing, candidate, undo);
    syncStyle(existing, candidate, undo);
    syncListeners(existing, candidate, undo, listeners);
    reconcileChildren(existing, candidate, undo, listeners);
  }

  function reconcileChildren(parent, candidateParent, undo, listeners) {
    const existingNodes = Array.from(parent.childNodes);
    const candidateNodes = Array.from(candidateParent.childNodes);
    const used = new Set();
    const keyed = new Map();
    for (const node of existingNodes) {
      const key = renderKeyOf(node);
      if (key) {
        if (!keyed.has(key)) {
          keyed.set(key, []);
        }
        keyed.get(key).push(node);
      }
    }
    const isUnkeyed = (node) => renderKeyOf(node) === "";
    const takeExisting = (candidate, index) => {
      if (candidate.nodeType === 1) {
        const key = renderKeyOf(candidate);
        if (key) {
          const queue = keyed.get(key);
          if (queue) {
            for (let i = 0; i < queue.length; i += 1) {
              if (!used.has(queue[i]) && compatible(queue[i], candidate) && !isLazySubtree(queue[i])) {
                const match = queue[i];
                queue.splice(i, 1);
                used.add(match);
                return match;
              }
            }
          }
          return null;
        }
        const atIndex = existingNodes[index];
        if (atIndex && !used.has(atIndex) && isUnkeyed(atIndex) && compatible(atIndex, candidate)
          && !isLazySubtree(atIndex)) {
          used.add(atIndex);
          return atIndex;
        }
        for (const node of existingNodes) {
          if (!used.has(node) && node.nodeType === 1 && isUnkeyed(node) && compatible(node, candidate)
            && !isLazySubtree(node)) {
            used.add(node);
            return node;
          }
        }
        return null;
      }
      const exact = existingNodes[index];
      if (exact && !used.has(exact) && exact.nodeType === candidate.nodeType && isUnkeyed(exact)) {
        used.add(exact);
        return exact;
      }
      for (const node of existingNodes) {
        if (!used.has(node) && node.nodeType === candidate.nodeType && isUnkeyed(node)) {
          used.add(node);
          return node;
        }
      }
      return null;
    };
    const finalChildren = [];
    for (let i = 0; i < candidateNodes.length; i += 1) {
      const candidate = candidateNodes[i];
      const existing = takeExisting(candidate, i);
      if (existing) {
        patchNode(existing, candidate, undo, listeners);
        finalChildren.push(existing);
      } else {
        finalChildren.push(candidate);
      }
    }
    for (const node of existingNodes) {
      if (!used.has(node)) {
        removeNode(parent, node, undo);
      }
    }
    placeInOrder(parent, finalChildren, undo);
  }

  function placeInOrder(parent, nodes, undo) {
    for (let i = nodes.length - 1; i >= 0; i -= 1) {
      const node = nodes[i];
      const next = i + 1 < nodes.length ? nodes[i + 1] : null;
      if (node.parentNode === parent && node.nextSibling === next) {
        continue;
      }
      insertBefore(parent, node, next, undo);
    }
  }

  function collectBlocks() {
    const blocks = new Map();
    const all = [];
    for (const child of Array.from(root.children)) {
      const key = child.getAttribute(BLOCK_KEY);
      if (!key) {
        continue;
      }
      all.push(child);
      if (!blocks.has(key)) {
        blocks.set(key, []);
      }
      blocks.get(key).push(child);
    }
    return { blocks, all };
  }

  function normalizedDescriptors(value) {
    if (!Array.isArray(value)) {
      throw new Error("view.blocks must return an array");
    }
    const seen = new Set();
    return value.map((entry) => {
      if (!entry || typeof entry !== "object") {
        throw new Error("Block descriptor must be an object");
      }
      const key = entry.key;
      if (typeof key !== "string" || key === "") {
        throw new Error("Block descriptor key must be a non-empty string");
      }
      if (seen.has(key)) {
        throw new Error(`Duplicate block key: ${key}`);
      }
      seen.add(key);
      const signature = entry.signature;
      if (typeof signature !== "string") {
        throw new Error(`Block ${key} signature must be a string`);
      }
      const build = entry.build;
      if (typeof build !== "function") {
        throw new Error(`Block ${key} build must be a function`);
      }
      return { key, signature, build };
    });
  }

  function validateCandidate(node, key) {
    if (node === null || node === undefined) {
      return null;
    }
    if (typeof node !== "object" || node.nodeType !== 1) {
      throw new Error(`Block ${key} build must return an Element or null`);
    }
    if (node.isConnected || node === root || root.contains(node) || node.contains(root)) {
      throw new Error(`Block ${key} build must return a detached element`);
    }
    return node;
  }

  function boundaryDescriptor(node, offset) {
    if (!node || node === root || (node !== root && !root.contains(node))) {
      return null;
    }
    let anchor = node;
    while (anchor && anchor !== root) {
      if (anchor.nodeType === 1 && (anchor.hasAttribute(RENDER_KEY) || anchor.hasAttribute(FOCUS_KEY))) {
        break;
      }
      anchor = anchor.parentNode;
    }
    if (!anchor || anchor === root) {
      return null;
    }
    const attr = anchor.hasAttribute(RENDER_KEY) ? RENDER_KEY : FOCUS_KEY;
    const path = [];
    let current = node;
    while (current && current !== anchor) {
      const parent = current.parentNode;
      if (!parent) {
        return null;
      }
      path.unshift(childIndex(parent, current));
      current = parent;
    }
    return { attr, key: anchor.getAttribute(attr), path, offset };
  }

  function resolveBoundary(entry) {
    if (!entry) {
      return null;
    }
    let anchor = null;
    for (const node of root.querySelectorAll(`[${entry.attr}]`)) {
      if (node.getAttribute(entry.attr) === entry.key) {
        anchor = node;
        break;
      }
    }
    if (!anchor) {
      return null;
    }
    let node = anchor;
    for (const index of entry.path) {
      const next = node.childNodes[index];
      if (!next) {
        return null;
      }
      node = next;
    }
    let offset = Number.isFinite(entry.offset) ? Math.max(0, Math.floor(entry.offset)) : 0;
    if (node.nodeType === 1) {
      offset = Math.min(offset, node.childNodes.length);
    } else if (typeof node.length === "number") {
      offset = Math.min(offset, node.length);
    } else {
      offset = 0;
    }
    return { node, offset };
  }

  function selectionOf() {
    if (typeof win.getSelection === "function") {
      return win.getSelection();
    }
    if (typeof doc.getSelection === "function") {
      return doc.getSelection();
    }
    return null;
  }

  function captureState() {
    const active = doc.activeElement;
    let focusKey = null;
    if (active && active !== root && root.contains(active) && active.nodeType === 1) {
      focusKey = active.getAttribute(FOCUS_KEY) || null;
    }
    const openState = new Set();
    const openData = new Set();
    for (const details of root.querySelectorAll("details")) {
      if (!details.open) {
        continue;
      }
      const stateKey = details.getAttribute(STATE_KEY);
      if (stateKey) {
        openState.add(stateKey);
      }
      const dataKey = details.getAttribute("data-key");
      if (dataKey) {
        openData.add(dataKey);
      }
    }
    const expanded = new Map();
    for (const node of root.querySelectorAll(`[${STATE_KEY}][aria-expanded]`)) {
      const key = node.getAttribute(STATE_KEY);
      if (key && !expanded.has(key)) {
        expanded.set(key, node.getAttribute("aria-expanded"));
      }
    }
    const scroll = new Map();
    for (const node of root.querySelectorAll(`[${SCROLL_KEY}]`)) {
      const key = node.getAttribute(SCROLL_KEY);
      if (key && !scroll.has(key)) {
        scroll.set(key, { left: node.scrollLeft, top: node.scrollTop });
      }
    }
    const windowScroll = {
      x: Number.isFinite(win.scrollX) ? win.scrollX : Number(win.pageXOffset) || 0,
      y: Number.isFinite(win.scrollY) ? win.scrollY : Number(win.pageYOffset) || 0,
    };
    let selection = null;
    const sel = selectionOf();
    if (sel && sel.rangeCount > 0) {
      const anchor = boundaryDescriptor(sel.anchorNode, sel.anchorOffset);
      const focus = boundaryDescriptor(sel.focusNode, sel.focusOffset);
      if (anchor && focus) {
        selection = { anchor, focus };
      }
    }
    return { focusKey, openState, openData, expanded, scroll, windowScroll, selection };
  }

  function restoreSelection(saved) {
    if (!saved) {
      return;
    }
    const sel = selectionOf();
    if (!sel) {
      return;
    }
    const anchor = resolveBoundary(saved.anchor);
    const focus = resolveBoundary(saved.focus);
    if (!anchor || !focus) {
      sel.removeAllRanges();
      return;
    }
    if (typeof sel.setBaseAndExtent === "function") {
      try {
        sel.setBaseAndExtent(anchor.node, anchor.offset, focus.node, focus.offset);
        return;
      } catch {
        // Fall through to a range when the browser rejects the boundary pair.
      }
    }
    try {
      const range = doc.createRange();
      if (anchor.node === focus.node) {
        const start = Math.min(anchor.offset, focus.offset);
        const end = Math.max(anchor.offset, focus.offset);
        range.setStart(anchor.node, start);
        range.setEnd(anchor.node, end);
      } else if (anchor.node.compareDocumentPosition(focus.node) & 4) {
        range.setStart(anchor.node, anchor.offset);
        range.setEnd(focus.node, focus.offset);
      } else {
        range.setStart(focus.node, focus.offset);
        range.setEnd(anchor.node, anchor.offset);
      }
      sel.removeAllRanges();
      sel.addRange(range);
    } catch {
      sel.removeAllRanges();
    }
  }

  function restoreState(saved) {
    for (const details of root.querySelectorAll("details")) {
      const stateKey = details.getAttribute(STATE_KEY);
      const dataKey = details.getAttribute("data-key");
      if ((stateKey && saved.openState.has(stateKey)) || (dataKey && saved.openData.has(dataKey))) {
        if (!details.open) {
          details.open = true;
        }
      }
    }
    for (const node of root.querySelectorAll(`[${STATE_KEY}]`)) {
      const key = node.getAttribute(STATE_KEY);
      if (key && saved.expanded.has(key)) {
        const value = saved.expanded.get(key);
        if (node.getAttribute("aria-expanded") !== value) {
          node.setAttribute("aria-expanded", value);
        }
      }
    }
    for (const node of root.querySelectorAll(`[${SCROLL_KEY}]`)) {
      const key = node.getAttribute(SCROLL_KEY);
      const position = key ? saved.scroll.get(key) : null;
      if (!position) {
        continue;
      }
      if (node.scrollLeft !== position.left) {
        node.scrollLeft = position.left;
      }
      if (node.scrollTop !== position.top) {
        node.scrollTop = position.top;
      }
    }
    if (saved.focusKey) {
      for (const node of root.querySelectorAll(`[${FOCUS_KEY}]`)) {
        if (node.getAttribute(FOCUS_KEY) === saved.focusKey) {
          if (doc.activeElement !== node && typeof node.focus === "function") {
            try {
              node.focus({ preventScroll: true });
            } catch {
              node.focus();
            }
          }
          break;
        }
      }
    }
    restoreSelection(saved.selection);
    if (typeof win.scrollTo === "function") {
      const x = Number.isFinite(win.scrollX) ? win.scrollX : Number(win.pageXOffset) || 0;
      const y = Number.isFinite(win.scrollY) ? win.scrollY : Number(win.pageYOffset) || 0;
      if (x !== saved.windowScroll.x || y !== saved.windowScroll.y) {
        win.scrollTo(saved.windowScroll.x, saved.windowScroll.y);
      }
    }
  }

  function eventTargetPrototype() {
    const target = win && win.EventTarget
      ? win.EventTarget
      : (typeof EventTarget === "function" ? EventTarget : null);
    return target && target.prototype && typeof target.prototype.addEventListener === "function"
      ? target.prototype
      : null;
  }

  function captureListeners(build) {
    const proto = eventTargetPrototype();
    if (!proto) {
      return build(new Map());
    }
    const captured = new Map();
    const original = proto.addEventListener;
    const wrapper = function(type, listener, options) {
      let registered = listener;
      if (listener !== null && listener !== undefined && this && typeof this.nodeType === "number") {
        let entries = captured.get(this);
        if (!entries) {
          entries = [];
          captured.set(this, entries);
        }
        const entry = listenerEntry(type, listener, options);
        entries.push(entry);
        registered = listenerNative(entry);
      }
      return original.call(this, type, registered, options);
    };
    proto.addEventListener = wrapper;
    try {
      return build(captured);
    } finally {
      if (proto.addEventListener === wrapper) {
        proto.addEventListener = original;
      }
    }
  }

  function markApplied(captured, built) {
    if (!captured) {
      return;
    }
    for (const entry of built.values()) {
      if (entry.unchanged || !entry.node) {
        continue;
      }
      forEachElement(entry.node, (element) => {
        const entries = captured.get(element);
        if (entries && entries.length > 0) {
          appliedListeners.set(element, entries.slice());
        }
      });
    }
  }

  function commitBlocks(spec) {
    const { switching, descriptors, built, existing, existingAll, undo, listeners } = spec;
    if (switching) {
      const nodes = descriptors
        .map((desc) => built.get(desc.key).node)
        .filter((node) => node !== null);
      for (const node of existingAll) {
        removeNode(root, node, undo);
      }
      placeInOrder(root, nodes, undo);
      return;
    }
    const usedExisting = new Set();
    const finalNodes = [];
    for (const desc of descriptors) {
      const entry = built.get(desc.key);
      const old = existing.get(desc.key) || null;
      if (entry.unchanged) {
        if (old) {
          usedExisting.add(old);
          finalNodes.push(old);
        }
        continue;
      }
      const node = entry.node;
      if (node && old) {
        usedExisting.add(old);
        if (compatible(old, node)) {
          patchNode(old, node, undo, listeners);
          finalNodes.push(old);
        } else {
          insertBefore(root, node, old, undo);
          removeNode(root, old, undo);
          finalNodes.push(node);
        }
      } else if (node) {
        finalNodes.push(node);
      } else if (old) {
        usedExisting.add(old);
        removeNode(root, old, undo);
      }
    }
    for (const node of existingAll) {
      if (!usedExisting.has(node)) {
        removeNode(root, node, undo);
      }
    }
    placeInOrder(root, finalNodes, undo);
  }

  function dispatchCommit() {
    const EventCtor = win && typeof win.CustomEvent === "function"
      ? win.CustomEvent
      : (typeof CustomEvent === "function" ? CustomEvent : null);
    if (!EventCtor || typeof doc.dispatchEvent !== "function") {
      return;
    }
    doc.dispatchEvent(new EventCtor("devflow:render-commit", { bubbles: true }));
  }

  function render(view, model, ctx) {
    if (!view || typeof view !== "object" || typeof view.blocks !== "function") {
      return failure(new Error("Invalid view: blocks function required"));
    }
    if (typeof view.key !== "string" || view.key === "") {
      return failure(new Error("Invalid view: key string required"));
    }
    const switching = currentView !== view.key;
    let descriptors;
    try {
      descriptors = normalizedDescriptors(view.blocks(model, ctx));
    } catch (error) {
      return failure(error);
    }
    const { blocks: existingByKeyList, all: existingAll } = collectBlocks();
    const existing = new Map();
    for (const [key, list] of existingByKeyList) {
      existing.set(key, list[0]);
    }
    const built = new Map();
    let captured = null;
    try {
      captured = captureListeners((recorded) => {
        for (const desc of descriptors) {
          const previous = signatures.get(desc.key);
          if (!switching && previous !== undefined && previous === desc.signature) {
            built.set(desc.key, { unchanged: true, node: existing.get(desc.key) || null });
            continue;
          }
          const node = validateCandidate(desc.build(), desc.key);
          if (node) {
            if (node.getAttribute(BLOCK_KEY) !== desc.key) {
              node.setAttribute(BLOCK_KEY, desc.key);
            }
            const renderKey = `block:${desc.key}`;
            if (node.getAttribute(RENDER_KEY) !== renderKey) {
              node.setAttribute(RENDER_KEY, renderKey);
            }
          }
          built.set(desc.key, { unchanged: false, node });
        }
        return recorded;
      });
    } catch (error) {
      return failure(error);
    }
    const unchangedOnly = !switching
      && signatures.size === descriptors.length
      && descriptors.every((desc) => built.get(desc.key).unchanged)
      && existingAll.length === existing.size
      && existingAll.every((node) => {
        const entry = built.get(node.getAttribute(BLOCK_KEY));
        return entry !== undefined && entry.unchanged && entry.node === node;
      });
    if (unchangedOnly) {
      return { ok: true, changed: false };
    }
    markApplied(captured, built);
    const snapshot = captureState();
    const undo = [];
    const listeners = { captured, applied: appliedListeners };
    try {
      commitBlocks({ switching, descriptors, built, existing, existingAll, undo, listeners });
      restoreState(snapshot);
    } catch (error) {
      for (let i = undo.length - 1; i >= 0; i -= 1) {
        try {
          undo[i]();
        } catch {
          // Keep unwinding the remaining operations.
        }
      }
      try {
        restoreState(snapshot);
      } catch {
        // The original DOM is already restored as far as possible.
      }
      return failure(error);
    }
    currentView = view.key;
    signatures = new Map(descriptors.map((desc) => [desc.key, desc.signature]));
    dispatchCommit();
    return { ok: true, changed: true };
  }

  return { render };
}
