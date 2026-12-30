"use strict";

// Leave each formatted value in a single text node for selection, copy and
// search. A CSS highlight per token is expensive even when it's off screen.
let stopPayloadColors;

function refreshPayloadColors() {
  if (!CSS.highlights || typeof Highlight === "undefined") return;
  stopPayloadColors?.();
  stopPayloadColors = undefined;
  const kinds = ["object", "array", "string", "number", "boolean", "null"];
  for (const kind of kinds) CSS.highlights.delete("json-" + kind);
  if (!document.documentElement.classList.contains("json-colors")) return;

  const container = $("comparison").open ? $("comparison") : document.querySelector(".inspector");
  const panes = [];
  for (const pre of container.querySelectorAll("pre:is(.json, .xml)")) {
    if (!pre.firstChild || pre.hidden || pre.parentElement.hidden) continue;
    panes.push({pre, node: pre.firstChild, scroller: pre.closest("#structured-payload") || pre,
      xml: pre.classList.contains("xml"), checkpoints: [], start: 0, end: 0});
  }

  let frame;
  function paint() {
    frame = 0;
    let changed = false;
    for (const pane of panes) {
      const visible = visibleTextOffsets(pane, container);
      if (!visible || (visible.start >= pane.start && visible.end <= pane.end)) continue;
      // Paint half a screen extra on each side so small scrolls cost nothing.
      const extra = Math.max(128, Math.ceil((visible.end - visible.start) / 2));
      pane.start = Math.max(0, visible.start - extra);
      pane.end = Math.min(pane.node.length, visible.end + extra);
      changed = true;
    }
    if (!changed) return;
    const colors = {};
    for (const pane of panes) if (pane.end) colorTextWindow(pane, colors);
    for (const kind of kinds) {
      if (colors[kind]) CSS.highlights.set("json-" + kind, colors[kind]);
      else CSS.highlights.delete("json-" + kind);
    }
  }
  if (!panes.some(pane => pane.node.length > 1024)) return paint();
  function schedule() {
    if (!frame) frame = requestAnimationFrame(paint);
  }
  function onScroll(event) {
    if (panes.some(pane => event.target.contains(pane.pre))) schedule();
  }
  const resize = new ResizeObserver(schedule);
  resize.observe(container);
  for (const {pre, scroller} of panes) {
    resize.observe(scroller);
    if (pre !== scroller) resize.observe(pre);
  }
  document.addEventListener("scroll", onScroll, true);
  // A modal may cover the text when a decoded value arrives.
  document.addEventListener("close", schedule, true);
  stopPayloadColors = () => {
    resize.disconnect();
    document.removeEventListener("scroll", onScroll, true);
    document.removeEventListener("close", schedule, true);
    cancelAnimationFrame(frame);
  };
  schedule();
}

// Hit-test the wrapped text instead of guessing the visible line numbers.
// The formatted inspector scrolls its wrapper, the comparator scrolls each pre.
function visibleTextOffsets({node, pre, scroller}, container) {
  if (node.length <= 1024) return {start: 0, end: node.length};
  const box = pre.getBoundingClientRect(), clip = scroller.getBoundingClientRect();
  // In a stacked comparison the dialog may itself clip either pane.
  const outer = container.getBoundingClientRect();
  const left = Math.max(0, box.left, outer.left), right = Math.min(innerWidth, box.right, outer.right);
  const top = Math.max(0, box.top, clip.top, outer.top + container.clientTop);
  const bottom = Math.min(innerHeight, box.bottom, clip.bottom, outer.top + container.clientTop + container.clientHeight);
  if (right <= left || bottom <= top + 2) return null;
  function offset(y) {
    const x = (left + right) / 2;
    if (document.caretPositionFromPoint) {
      const caret = document.caretPositionFromPoint(x, y);
      if (caret?.offsetNode === node) return caret.offset;
    } else {
      const range = document.caretRangeFromPoint?.(x, y);
      if (range?.startContainer === node) return range.startOffset;
    }
  }
  const start = offset(top + 1), end = offset(bottom - 1);
  if (start == null || end == null) return null;
  return {start, end};
}

function colorTextWindow({node, xml, start, end, checkpoints}, colors) {
  const text = node.data;
  const tokens = xml
    ? /<!--[\s\S]*?-->|<!\[CDATA\[[\s\S]*?\]\]>|<(?:[^<>"']|"[^"]*"|'[^']*')*>/g
    : /"(?:[^"\\]|\\.)*"|[{}\[\]]|-?\d+(?:\.\d+)?(?:[Ee][+-]?\d+)?|true|false|null/g;

  // Resume at a known token boundary when scrolling backwards or jumping
  // into a long string or multiline XML comment. Index every 1024 offsets.
  const stride = 1024;
  let token = checkpoints[Math.min(Math.floor(start / stride), checkpoints.length - 1)];
  for (;;) {
    if (!token) {
      const match = tokens.exec(text);
      if (!match) break;
      token = {start: match.index, end: tokens.lastIndex, kind: payloadTokenKind(match[0], text[tokens.lastIndex])};
      while (checkpoints.length * stride <= token.end) checkpoints.push(token);
    }
    if (token.start >= end) break;
    if (token.end > start) {
      const highlight = colors[token.kind] ??= new Highlight();
      highlight.add(new StaticRange({startContainer: node, startOffset: token.start, endContainer: node, endOffset: token.end}));
    }
    if (token.end >= end) break;
    tokens.lastIndex = token.end;
    token = undefined;
  }
}

function payloadTokenKind(token, next) {
  switch (token[0]) {
    case "<": return token.startsWith("<!--") ? "null" : token.startsWith("<![CDATA[") ? "string" : "object";
    case '"': return next === ":" ? "object" : "string";
    case "{": case "}": return "object";
    case "[": case "]": return "array";
    case "t": case "f": return "boolean";
    case "n": return "null";
    default: return "number";
  }
}
