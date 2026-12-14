"use strict";

let nativeActive = false;
let nativeStream;
let nativeQueue = Promise.resolve();
let nativeClipboard = "";
let frameSize;
let lastRequestedSize;
let restoredNativeTheme = false;
let nativeSession;
const terminalFont = "ui-monospace, Menlo, Consolas, monospace";
const terminalFontSize = 14;
const lineHeight = 19;

function nativeSize() {
  const context = $("native-canvas").getContext("2d");
  context.font = terminalFontSize + "px " + terminalFont;
  const cell = context.measureText("M").width;
  const display = $("native-display");
  return {columns: Math.max(38, Math.min(250, Math.floor(display.clientWidth / cell))),
    lines: Math.max(16, Math.min(80, Math.floor(display.clientHeight / lineHeight))), cell};
}

function drawTerminal(frame) {
  const canvas = $("native-canvas");
  const context = canvas.getContext("2d");
  const {cell} = nativeSize();
  const width = frame.columns * cell;
  const height = frame.lines.length * lineHeight;
  const scale = window.devicePixelRatio || 1;
  if (canvas.width !== Math.round(width * scale) || canvas.height !== Math.round(height * scale)) {
    canvas.width = Math.round(width * scale);
    canvas.height = Math.round(height * scale);
    canvas.style.width = width + "px";
    canvas.style.height = height + "px";
  }
  frameSize = {width, height, cell};
  context.setTransform(scale, 0, 0, scale, 0, 0);
  context.fillStyle = "#000";
  context.fillRect(0, 0, width, height);
  context.textBaseline = "alphabetic";
  const accessible = [];
  for (const [row, line] of frame.lines.entries()) {
    let text = "";
    for (const run of line) {
      text += run.text;
      let front = run.fore || "#eee", background = run.back || "#000";
      if (run.reverse) [front, background] = [background, front];
      const x = run.x * cell, y = row * lineHeight;
      context.fillStyle = background;
      context.fillRect(x, y, run.width * cell, lineHeight);
      context.font = (run.bold ? "bold " : "") + terminalFontSize + "px " + terminalFont;
      context.fillStyle = front;
      context.fillText(run.text, x, y + terminalFontSize, run.width * cell);
      if (run.underline) context.fillRect(x, y + terminalFontSize + 2, run.width * cell, 1);
    }
    accessible.push(text.trimEnd());
  }
  if (frame.cursor) {
    context.strokeStyle = "#89d3f8";
    context.strokeRect(frame.cursor[0] * cell + .5, frame.cursor[1] * lineHeight + .5, cell - 1, lineHeight - 1);
  }
  const screenText = $("native-screen-text");
  const contents = accessible.join("\n");
  if (screenText.textContent !== contents) screenText.textContent = contents;
  const sample = frame.chart;
  if (sample) {
    const subject = (sample.group ? "Consumption" : "Incoming") + " rate · " + sample.topic + " / " + sample.partition;
    updateRateChart("native", JSON.stringify([sample.group, sample.topic, sample.partition]), sample.history, subject);
  } else {
    updateRateChart("native", "");
  }
  if (frame.clipboard && frame.clipboard !== nativeClipboard) {
    nativeClipboard = frame.clipboard;
    $("native-copy").hidden = false;
    navigator.clipboard?.writeText(nativeClipboard).catch(() => {});
  }
}

function nativeStatus(message, error = false) {
  const status = $("native-status");
  status.classList.toggle("screen-reader", !error);
  status.textContent = message;
}

function nativeSend(event) {
  const source = nativeStream;
  nativeQueue = nativeQueue.then(async () => {
    if (!nativeActive || source !== nativeStream || source?.readyState !== EventSource.OPEN) return;
    if (event.kind === "text" && new TextEncoder().encode(event.text).length > 16 * 1024) {
      throw new Error("Paste rejected. The limit is 16 KiB of UTF-8 text.");
    }
    const response = await fetch("./native/input", {method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({session: nativeSession, event})});
    if (!response.ok) throw new Error((await response.text()).trim());
    if (event.kind === "text" && source === nativeStream) nativeStatus("Terminal client");
  }).catch(error => {
    if (source === nativeStream) nativeStatus(error.message, true);
  });
}

function sendShortcutPreference() {
  nativeSend({kind: "shortcuts", enabled: $("tui-shortcuts").checked});
}

function showNativeTerminal() {
  if (!nativeActive) {
    nativeActive = true;
    if (activeReaderStates.has(readerState)) {
      setReaderState("INTERRUPTED", "Switching to the terminal ended the Web reader.");
      updatePartitions();
    }
    stream?.close();
    resetStreamSchema();
    $("access-mode").textContent = "Local terminal";
    $("native-toolbar").hidden = false;
    $("reconnect").hidden = true;
    document.querySelector(".workspaces").hidden = true;
    document.querySelector("main").hidden = true;
    drawShortcutGuide();
    $("native-terminal").hidden = false;
  }
  nativeStream?.close();
  updateRateChart("native", "");
  const {columns, lines} = nativeSize();
  lastRequestedSize = {columns, lines};
  nativeSession = makeSessionID();
  const source = new EventSource("./native/events?" + new URLSearchParams({session: nativeSession, columns, lines}));
  nativeStream = source;
  $("native-reopen").hidden = true;
  nativeStatus("Opening terminal…");
  $("connection").textContent = "Connecting…";
  source.onopen = () => {
    if (nativeStream !== source) return;
    nativeStatus("Terminal client");
    $("connection").textContent = "Connected";
    sendShortcutPreference();
    $("native-canvas").focus();
  };
  source.addEventListener("frame", event => {
    if (nativeStream === source) drawTerminal(JSON.parse(event.data));
  });
  const closed = message => {
    if (nativeStream !== source) return;
    nativeStream.close();
    $("connection").textContent = "Disconnected";
    nativeStatus(message, true);
    $("native-reopen").hidden = false;
  };
  source.addEventListener("terminal-closed", event => closed(JSON.parse(event.data)));
  source.onerror = () => closed("The terminal connection closed.");
}

function returnToWeb() {
  if (!nativeActive) return;
  nativeActive = false;
  nativeStream?.close();
  nativeStream = null;
  $("native-toolbar").hidden = true;
  describeAccessMode();
  $("native-terminal").hidden = true;
  $("native-touch").hidden = true;
  $("native-type").setAttribute("aria-expanded", "false");
  $("native-copy").hidden = true;
  nativeClipboard = "";
  document.querySelector("main").hidden = false;
  document.querySelector(".workspaces").hidden = false;
  showWorkspace(workspace);
  connect();
}

function updateNativeAvailability(enabled) {
  const theme = $("theme");
  const option = theme.querySelector('[value="terminal"]');
  option.disabled = option.hidden = !enabled;
  if (!enabled || restoredNativeTheme) return;
  restoredNativeTheme = true;
  try {
    if (localStorage.getItem("katui-theme") === "terminal") {
      theme.value = "terminal";
      // Let the initial Web monitoring handler finish before switching streams.
      queueMicrotask(theme.onchange);
    }
  } catch {}
}

function eventKey(event) {
  let key = event.key;
  if (event.altKey && /^Key[A-Z]$/.test(event.code)) key = event.code.slice(3).toLowerCase();
  if (event.altKey && event.code === "Minus") key = "-";
  if (event.altKey && event.code === "Period") key = ".";
  return {kind: "key", key, alt: event.altKey, ctrl: event.ctrlKey, shift: event.shiftKey};
}

function pointerEvent(event, mouse) {
  if (!frameSize) return;
  const bounds = $("native-canvas").getBoundingClientRect();
  const x = Math.floor((event.clientX - bounds.left) / bounds.width * frameSize.width / frameSize.cell);
  const y = Math.floor((event.clientY - bounds.top) / bounds.height * frameSize.height / lineHeight);
  nativeSend({kind: "mouse", x: Math.max(0, x), y: Math.max(0, y), mouse, shift: event.shiftKey});
}

function initNativeTerminal() {
  const canvas = $("native-canvas");
  $("native-reopen").onclick = showNativeTerminal;
  $("native-copy").onclick = () => navigator.clipboard?.writeText(nativeClipboard);
  $("native-type").onclick = () => {
    const keys = $("native-touch");
    keys.hidden = !keys.hidden;
    $("native-type").setAttribute("aria-expanded", String(!keys.hidden));
    if (!keys.hidden) $("native-text-input").focus();
  };
  for (const button of $("native-touch").querySelectorAll("[data-terminal-key]")) {
    button.onclick = () => nativeSend({kind: "key", key: button.dataset.terminalKey});
  }
  const text = $("native-text-input");
  text.oninput = event => {
    if (event.isComposing) return;
    if (text.value) nativeSend({kind: "text", text: text.value});
    text.value = "";
  };
  text.onkeydown = event => {
    if (event.key === "Enter") { event.preventDefault(); nativeSend({kind: "key", key: "Enter"}); }
  };
  canvas.onkeydown = event => {
    if (event.isComposing || event.metaKey || ["Alt", "Control", "Shift", "Meta"].includes(event.key)) return;
    if (event.ctrlKey && !event.altKey && event.key.toLowerCase() === "v") return;
    event.preventDefault();
    nativeSend(eventKey(event));
  };
  // Read directly from the clipboard before a single-line mobile input strips newlines.
  canvas.onpaste = text.onpaste = event => {
    event.preventDefault();
    nativeSend({kind: "text", text: event.clipboardData.getData("text/plain")});
  };
  let cellPosition;
  canvas.onpointerdown = event => {
    if (event.button !== 0 || !event.isPrimary) return;
    canvas.focus();
    canvas.setPointerCapture(event.pointerId);
    cellPosition = "";
    pointerEvent(event, 1);
  };
  canvas.onpointermove = event => {
    if (!canvas.hasPointerCapture(event.pointerId) || !frameSize) return;
    const bounds = canvas.getBoundingClientRect();
    const position = Math.floor((event.clientX - bounds.left) / frameSize.cell) + ":" +
      Math.floor((event.clientY - bounds.top) / lineHeight);
    if (position === cellPosition) return;
    cellPosition = position;
    pointerEvent(event, 1);
  };
  const releasePointer = event => {
    if (canvas.hasPointerCapture(event.pointerId)) pointerEvent(event, 0);
  };
  canvas.onpointerup = releasePointer;
  canvas.onpointercancel = releasePointer;
  canvas.addEventListener("wheel", event => {
    if (event.shiftKey || event.ctrlKey || !event.deltaY) return;
    event.preventDefault();
    pointerEvent(event, event.deltaY < 0 ? 2 : 3);
  }, {passive: false});
  new ResizeObserver(() => {
    if (!nativeActive) return;
    const {columns, lines} = nativeSize();
    if (lastRequestedSize?.columns === columns && lastRequestedSize?.lines === lines) return;
    lastRequestedSize = {columns, lines};
    nativeSend({kind: "resize", x: columns, y: lines});
  }).observe($("native-display"));
}
