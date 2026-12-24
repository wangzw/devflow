// Signature-driven keyed renderer: builds changed blocks off-document, commits
// them in one transaction and preserves focus, open state, scroll and selection.
// Rollback undoes partial DOM changes; declaration or build failures never touch
// the live document.

const BLOCK_KEY = "data-block-key";
const GROUP_KEY = "data-block-group";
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

/**
 * Creates the renderer of options.root in options.document; it throws without
 * either. Its render(view, model, ctx, hooks) rebuilds the blocks whose
 * signatures changed, commits them in place and keeps focus, open state,
 * scroll positions and the selection. It returns { ok, changed }, or
 * { ok: false, changed: false, error } with the DOM left as it was.
 * hooks.beforeCommit runs after the page state is read and before the commit,
 * and only when something is committed.
 */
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
  const listenerRecords = new WeakMap();
  const CALLBACK_SHIM = Symbol.for("devflow.listener-callback-shim");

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
        return;
      }
      if (node.parentNode) {
        node.parentNode.removeChild(node);
      }
      if (oldParent) {
        const target = oldParent.childNodes[Math.min(oldIndex, oldParent.childNodes.length)] || null;
        oldParent.insertBefore(node, target);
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
        const records = listenerRecords.get(this);
        if (records) {
          for (let i = records.length - 1; i >= 0; i -= 1) {
            if (records[i].entry === entry) {
              records.splice(i, 1);
            }
          }
        }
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

  function isActiveEntry(entry) {
    return Boolean(entry) && !entry.removed && !(entry.once && entry.consumed);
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

  function entryCompatible(a, b) {
    return a.type === b.type && a.listener === b.listener && a.capture === b.capture
      && a.once === b.once && a.passive === b.passive && a.signal === b.signal;
  }

  function captureFlag(options) {
    if (typeof options === "boolean") {
      return options;
    }
    if (options && typeof options === "object") {
      return Boolean(options.capture);
    }
    return false;
  }

  function recordsFor(element) {
    let records = listenerRecords.get(element);
    if (!records) {
      records = [];
      listenerRecords.set(element, records);
    }
    return records;
  }

  function findRecord(element, type, listener, capture) {
    for (const record of recordsFor(element)) {
      if (record.type === type && record.listener === listener && record.capture === capture) {
        return record;
      }
    }
    return null;
  }

  function findRecordForEntry(element, entry) {
    const records = recordsFor(element);
    for (const record of records) {
      if (record.entry === entry) {
        return record;
      }
    }
    for (const record of records) {
      if (record.type === entry.type && record.listener === entry.listener
        && record.capture === entry.capture) {
        return record;
      }
    }
    return null;
  }

  function removeRecord(element, record, ops) {
    ops.remove.call(element, record.type, record.native, record.capture);
    const records = recordsFor(element);
    const index = records.indexOf(record);
    if (index >= 0) {
      records.splice(index, 1);
    }
  }

  function addNativeEntry(element, entry, ops, managed) {
    if (entry.once && entry.consumed) {
      return false;
    }
    if (entry.signal && entry.signal.aborted) {
      return false;
    }
    if (findRecord(element, entry.type, entry.listener, entry.capture)) {
      return false;
    }
    const native = listenerNative(entry);
    ops.add.call(element, entry.type, native, entry.options);
    recordsFor(element).push({
      type: entry.type,
      listener: entry.listener,
      capture: entry.capture,
      native,
      entry: managed ? entry : null,
      managed: Boolean(managed),
    });
    return true;
  }

  function removeNativeEntry(element, entry, ops) {
    const record = findRecordForEntry(element, entry);
    if (record) {
      removeRecord(element, record, ops);
      return;
    }
    ops.remove.call(element, entry.type, listenerNative(entry), entry.capture);
  }

  function attachedManagedEntries(element) {
    const result = [];
    for (const record of recordsFor(element)) {
      if (record.managed && record.entry && isActiveEntry(record.entry)) {
        result.push(record.entry);
      }
    }
    return result;
  }

  // Transforms the attached entries into target order independently per
  // (type, capture) group, keeping the largest target prefix that is already
  // attached in compatible order. Unchanged listeners in other groups are
  // never removed or re-added, so their dispatch order with untracked
  // listeners stays intact.
  function reconcileEntries(element, fromEntries, toEntries, listeners, restoring) {
    const ops = listeners.capture.ops;
    const from = (fromEntries || []).filter(isActiveEntry);
    const to = (toEntries || []).filter(isActiveEntry);
    if (to.some((entry) => entry.once)) {
      ensureCallbackShim(element, ops);
    }
    const groupKey = (entry) => `${entry.type}\u0000${entry.capture ? "1" : "0"}`;
    const fromGroups = new Map();
    for (const entry of from) {
      const key = groupKey(entry);
      if (!fromGroups.has(key)) {
        fromGroups.set(key, []);
      }
      fromGroups.get(key).push(entry);
    }
    const toGroups = new Map();
    for (const entry of to) {
      const key = groupKey(entry);
      if (!toGroups.has(key)) {
        toGroups.set(key, []);
      }
      toGroups.get(key).push(entry);
    }
    const keptFrom = new Set();
    const matched = new Map();
    for (const [key, toGroup] of toGroups) {
      const fromGroup = fromGroups.get(key) || [];
      let cursor = 0;
      let prefix = 0;
      while (prefix < toGroup.length) {
        let match = -1;
        for (let i = cursor; i < fromGroup.length; i += 1) {
          if (entryCompatible(fromGroup[i], toGroup[prefix])) {
            match = i;
            break;
          }
        }
        if (match < 0) {
          break;
        }
        keptFrom.add(fromGroup[match]);
        matched.set(toGroup[prefix], fromGroup[match]);
        cursor = match + 1;
        prefix += 1;
      }
    }
    try {
      for (const entry of from) {
        if (!keptFrom.has(entry)) {
          removeNativeEntry(element, entry, ops);
        }
      }
      for (const entry of to) {
        if (!matched.has(entry)) {
          addNativeEntry(element, entry, ops, true);
        }
      }
    } catch (error) {
      if (!restoring) {
        try {
          reconcileEntries(element, attachedManagedEntries(element), from,
            { capture: listeners.capture }, true);
        } catch {
          // Keep the original failure; restoration is best effort.
        }
      }
      throw error;
    }
    return to.map((entry) => matched.get(entry) || entry);
  }

  function setApplied(element, entries, listeners) {
    if (!entries || entries.length === 0) {
      listeners.applied.delete(element);
    } else {
      listeners.applied.set(element, entries.slice());
    }
  }

  function syncListeners(existing, candidate, undo, listeners) {
    if (!listeners || !listeners.capture) {
      return;
    }
    const applied = listeners.applied.get(existing) || [];
    const oldList = applied.filter((entry) => !entry.removed);
    const newList = (listeners.capture.captured.get(candidate) || []).filter((entry) => !entry.removed);
    const baseline = attachedManagedEntries(existing);
    const newActive = newList.filter(isActiveEntry);
    if (baseline.length === 0 && newActive.length === 0 && oldList.every((entry) => !isActiveEntry(entry))) {
      return;
    }
    if (sameListeners(baseline, newActive)) {
      return;
    }
    let result;
    try {
      result = reconcileEntries(existing, baseline, newActive, listeners, false);
    } catch (error) {
      throw error;
    }
    setApplied(existing, result, listeners);
    undo.push(() => {
      const restored = reconcileEntries(existing, attachedManagedEntries(existing), baseline, listeners, false);
      setApplied(existing, restored, listeners);
    });
  }

  function ensureCallbackShim(element, ops) {
    if (!element || element[CALLBACK_SHIM]) {
      return;
    }
    element[CALLBACK_SHIM] = true;
    element.addEventListener = function(type, listener, options) {
      if (listener === null || listener === undefined || !this || typeof this.nodeType !== "number") {
        return ops.add.call(this, type, listener, options);
      }
      const entry = listenerEntry(type, listener, options);
      if (entry.signal && entry.signal.aborted) {
        return undefined;
      }
      if (findRecord(this, entry.type, entry.listener, entry.capture)) {
        return undefined;
      }
      addNativeEntry(this, entry, ops, true);
      return undefined;
    };
    element.removeEventListener = function(type, listener, options) {
      if (listener === null || listener === undefined || !this || typeof this.nodeType !== "number") {
        return ops.remove.call(this, type, listener, options);
      }
      const record = findRecord(this, String(type), listener, captureFlag(options));
      if (record) {
        removeRecord(this, record, ops);
        if (record.entry) {
          record.entry.removed = true;
          const applied = appliedListeners.get(this);
          if (applied) {
            const next = applied.filter((entry) => entry !== record.entry && !entry.removed);
            if (next.length === 0) {
              appliedListeners.delete(this);
            } else {
              appliedListeners.set(this, next);
            }
          }
        }
        return undefined;
      }
      return ops.remove.call(this, type, listener, options);
    };
  }

  function installCallbackShims(captured, ops) {
    for (const [element, entries] of captured) {
      if (entries.some((entry) => entry.once)) {
        ensureCallbackShim(element, ops);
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
        if (atIndex && !used.has(atIndex) && listeners && listeners.reuse
          && isUnkeyed(atIndex) && compatible(atIndex, candidate)
          && !isLazySubtree(atIndex)) {
          used.add(atIndex);
          return atIndex;
        }
        for (const node of existingNodes) {
          if (!used.has(node) && node.nodeType === 1 && listeners && listeners.reuse
            && isUnkeyed(node) && compatible(node, candidate)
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
    const groups = new Map();
    const all = [];
    const collect = (node) => {
      const key = node.getAttribute(BLOCK_KEY);
      if (!key) {
        return;
      }
      all.push(node);
      if (!blocks.has(key)) {
        blocks.set(key, []);
      }
      blocks.get(key).push(node);
    };
    for (const child of Array.from(root.children)) {
      const group = child.getAttribute(GROUP_KEY);
      if (group !== null) {
        if (!groups.has(group)) {
          groups.set(group, child);
        }
        for (const nested of Array.from(child.children)) {
          collect(nested);
        }
        continue;
      }
      collect(child);
    }
    return { blocks, all, groups };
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
      const group = typeof entry.group === "string" ? entry.group : "";
      return { key, signature, build, group };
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
    // Positions are read before the commit; reading them back here would lay
    // out the whole committed page. A container that was not scrolled is at
    // the start whether it was kept, moved or rebuilt, so it needs no write.
    for (const node of root.querySelectorAll(`[${SCROLL_KEY}]`)) {
      const key = node.getAttribute(SCROLL_KEY);
      const position = key ? saved.scroll.get(key) : null;
      if (!position || (position.left === 0 && position.top === 0)) {
        continue;
      }
      node.scrollLeft = position.left;
      node.scrollTop = position.top;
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
    if (!proto || typeof proto.removeEventListener !== "function") {
      build(null);
      return null;
    }
    const captured = new Map();
    const ops = { add: proto.addEventListener, remove: proto.removeEventListener };
    const addWrapper = function(type, listener, options) {
      if (listener !== null && listener !== undefined && this && typeof this.nodeType === "number") {
        const entry = listenerEntry(type, listener, options);
        if (entry.signal && entry.signal.aborted) {
          return undefined;
        }
        if (!findRecord(this, entry.type, entry.listener, entry.capture)) {
          let entries = captured.get(this);
          if (!entries) {
            entries = [];
            captured.set(this, entries);
          }
          entries.push(entry);
          addNativeEntry(this, entry, ops, true);
        }
        return undefined;
      }
      return ops.add.call(this, type, listener, options);
    };
    const removeWrapper = function(type, listener, options) {
      if (listener !== null && listener !== undefined && this && typeof this.nodeType === "number") {
        const capture = captureFlag(options);
        const entries = captured.get(this);
        let entry = null;
        if (entries) {
          const index = entries.findIndex((item) => item.type === String(type)
            && item.listener === listener && item.capture === capture);
          if (index >= 0) {
            entry = entries[index];
          }
        }
        if (entry) {
          removeNativeEntry(this, entry, ops);
          const index = entries.indexOf(entry);
          if (index >= 0) {
            entries.splice(index, 1);
          }
          return undefined;
        }
        const record = findRecord(this, String(type), listener, capture);
        if (record) {
          removeRecord(this, record, ops);
          if (record.entry && entries) {
            const index = entries.indexOf(record.entry);
            if (index >= 0) {
              entries.splice(index, 1);
            }
          }
          return undefined;
        }
        return ops.remove.call(this, type, listener, options);
      }
      return ops.remove.call(this, type, listener, options);
    };
    proto.addEventListener = addWrapper;
    proto.removeEventListener = removeWrapper;
    try {
      build(captured);
      installCallbackShims(captured, ops);
      return { captured, ops };
    } finally {
      if (proto.addEventListener === addWrapper) {
        proto.addEventListener = ops.add;
      }
      if (proto.removeEventListener === removeWrapper) {
        proto.removeEventListener = ops.remove;
      }
    }
  }

  function markApplied(capture, built) {
    if (!capture) {
      return;
    }
    for (const entry of built.values()) {
      if (entry.unchanged || !entry.node) {
        continue;
      }
      forEachElement(entry.node, (element) => {
        const entries = capture.captured.get(element);
        if (entries && entries.length > 0) {
          appliedListeners.set(element, entries.slice());
        }
      });
    }
  }

  function createGroupNode(name) {
    const node = doc.createElement("div");
    node.className = "block-group";
    node.setAttribute(GROUP_KEY, name);
    return node;
  }

  function commitBlocks(spec) {
    const { switching, descriptors, built, existing, existingAll, existingGroups, undo, listeners } = spec;
    const groupNames = [];
    const seenGroups = new Set();
    for (const desc of descriptors) {
      if (desc.group !== "" && !seenGroups.has(desc.group)) {
        seenGroups.add(desc.group);
        groupNames.push(desc.group);
      }
    }
    const groupNodes = new Map();
    for (const name of groupNames) {
      groupNodes.set(name, existingGroups.get(name) || createGroupNode(name));
    }
    const finalByParent = new Map();
    const finalFor = new Map();
    const placeFinal = (parent, descriptorKey, node) => {
      if (!node) {
        return;
      }
      finalFor.set(descriptorKey, node);
      if (!finalByParent.has(parent)) {
        finalByParent.set(parent, []);
      }
      finalByParent.get(parent).push(node);
    };
    const usedExisting = new Set();
    if (switching) {
      for (const node of existingAll) {
        const parent = node.parentNode;
        if (parent) {
          removeNode(parent, node, undo);
        }
      }
      for (const group of existingGroups.values()) {
        if (group.parentNode === root) {
          removeNode(root, group, undo);
        }
      }
      for (const desc of descriptors) {
        const entry = built.get(desc.key);
        if (!entry || !entry.node) {
          continue;
        }
        const parent = desc.group !== "" ? groupNodes.get(desc.group) : root;
        placeFinal(parent, desc.key, entry.node);
      }
    } else {
      for (const desc of descriptors) {
        const entry = built.get(desc.key);
        const old = existing.get(desc.key) || null;
        const parent = desc.group !== "" ? groupNodes.get(desc.group) : root;
        if (entry.unchanged) {
          if (old) {
            usedExisting.add(old);
            placeFinal(parent, desc.key, old);
          }
          continue;
        }
        const node = entry.node;
        if (node && old) {
          if (listeners && listeners.reuse && compatible(old, node)) {
            usedExisting.add(old);
            patchNode(old, node, undo, listeners);
            placeFinal(parent, desc.key, old);
          } else {
            placeFinal(parent, desc.key, node);
          }
        } else if (node) {
          placeFinal(parent, desc.key, node);
        }
      }
      for (const node of existingAll) {
        if (usedExisting.has(node)) {
          continue;
        }
        const parent = node.parentNode;
        if (parent) {
          removeNode(parent, node, undo);
        }
      }
    }
    for (const [name, group] of existingGroups) {
      const keep = groupNodes.get(name) === group;
      if (!keep && group.parentNode === root) {
        removeNode(root, group, undo);
      }
    }
    for (const group of groupNodes.values()) {
      placeInOrder(group, finalByParent.get(group) || [], undo);
    }
    const rootNodes = [];
    const addedGroups = new Set();
    for (const desc of descriptors) {
      if (desc.group === "") {
        const node = finalFor.get(desc.key);
        if (node) {
          rootNodes.push(node);
        }
        continue;
      }
      const group = groupNodes.get(desc.group);
      if (group && !addedGroups.has(desc.group)) {
        addedGroups.add(desc.group);
        rootNodes.push(group);
      }
    }
    placeInOrder(root, rootNodes, undo);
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

  function render(view, model, ctx, hooks = {}) {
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
    const { blocks: existingByKeyList, all: existingAll, groups: existingGroups } = collectBlocks();
    const existing = new Map();
    for (const [key, list] of existingByKeyList) {
      existing.set(key, list[0]);
    }
    const built = new Map();
    let capture = null;
    try {
      capture = captureListeners((recorded) => {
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
    markApplied(capture, built);
    const snapshot = captureState();
    const undo = [];
    const listeners = { capture, applied: appliedListeners, reuse: Boolean(capture) };
    try {
      if (hooks && typeof hooks.beforeCommit === "function") {
        hooks.beforeCommit();
      }
      commitBlocks({
        switching,
        descriptors,
        built,
        existing,
        existingAll,
        existingGroups,
        undo,
        listeners,
      });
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
