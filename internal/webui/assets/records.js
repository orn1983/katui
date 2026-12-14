"use strict";

const maxRecords = 200;
const records = new Map();
const rowButtons = new Map();
let selectedRecord = "";
let inspectorRecord;
let drawPending = false;
let readerID = 0;
let nextReaderID = 0;
let pendingRead;
let readerState = "IDLE";
let readerBusy = false;
let readerFollowing = false;
let positionMode = "recent";
const startPositions = {recent: "100", offset: "0", timestamp: ""};
const activeReaderStates = new Set(["STARTING", "READING", "PAUSED", "RECONNECTING"]);
const recordKey = record => record.partition + ":" + record.offset;

function clearRecords() {
  records.clear();
  rowButtons.clear();
  $("records").replaceChildren();
  selectedRecord = "";
  pinnedRecord = null;
  scheduleDraw();
}

function recordMatches(record, filter) {
  return !filter || [record.offset, record.partition + ":" + record.offset, record.key.text,
    (record.raw || record.value).text].some(value => value.toLowerCase().includes(filter));
}

function scheduleDraw() {
  if (drawPending) return;
  drawPending = true;
  requestAnimationFrame(() => {
    drawPending = false;
    const list = $("records");
    const focused = list.contains(document.activeElement) ? document.activeElement : null;
    const filter = $("record-filter").value.toLowerCase().trim();
    for (const [id, button] of rowButtons) {
      if (!records.has(id)) {
        button.remove();
        rowButtons.delete(id);
      }
    }
    let shown = 0;
    for (const [id, record] of records) {
      let button = rowButtons.get(id);
      if (!button) {
        button = document.createElement("button");
        button.type = "button";
        button.dataset.row = "";
        const key = record.key_missing ? "∅" : record.key.text || '""';
        button.append(span(record.partition), span(record.offset, "ellipsis"),
          span(key, "ellipsis"), span(record.value_bytes + " B"));
        button.onclick = () => {
          $("follow-records").checked = false;
          selectedRecord = id;
          scheduleDraw();
        };
        rowButtons.set(id, button);
        list.prepend(button);
      }
      button.hidden = !recordMatches(record, filter);
      if (!button.hidden) {
        shown++;
        if ($("follow-records").checked) selectedRecord = id;
      }
    }
    if ($("follow-records").checked && shown) list.scrollTop = 0;
    for (const [id, button] of rowButtons) {
      if (id === selectedRecord) button.setAttribute("aria-current", "true");
      else button.removeAttribute("aria-current");
    }
    updateRowStops(list);
    if (focused && (!focused.isConnected || focused.hidden)) {
      (list.querySelector("[data-row][tabindex='0']") || $("record-filter")).focus({preventScroll: true});
    }
    $("record-count").textContent = filter ? shown + " / " + records.size : records.size + " / " + maxRecords;
    $("record-empty").hidden = shown > 0;
    $("record-empty").textContent = filter ? "No matching records." :
      records.size ? "No records to show." : readerState === "COMPLETE" ? "The reader found no matching records." : "Records will appear when a reader finds them.";
    drawInspector(records.get(selectedRecord));
  });
}

function drawInspector(record) {
  const view = record && ($("payload-view").value === "raw" ? (record.raw || record.value) : record.value);
  $("copy").disabled = !record || !!record.value_missing;
  const meta = record
    ? ["Partition " + record.partition, "Offset " + record.offset, record.timestamp,
       record.value_missing ? "Null payload" : view.encoding + (view.truncated ? " (truncated)" : "")]
      .filter(Boolean).join(" · ")
    : "Select a record to inspect its payload.";
  if ($("record-meta").textContent !== meta) $("record-meta").textContent = meta;
  drawPayloadOptions(record);
  if (inspectorRecord === record) return;
  inspectorRecord = record;
  $("headers").hidden = !record?.header_count;
  if ($("headers").hidden) return;
  const headers = record.headers || [];
  $("headers-label").textContent = "Headers " + headers.length + " / " + record.header_count;
  const entries = document.createDocumentFragment();
  for (const header of headers) {
    const key = document.createElement("dt");
    key.textContent = header.key;
    const value = document.createElement("dd");
    value.textContent = header.missing ? "∅" : header.value.text +
      (header.value.encoding === "base64" ? " (base64)" : "") + (header.value.truncated ? " (truncated)" : "");
    entries.append(key, value);
  }
  $("record-headers").replaceChildren(entries);
}

function updateReaderControls() {
  const active = activeReaderStates.has(readerState);
  const select = $("partition");
  select.disabled = active || !select.length;
  $("tail").disabled = readerBusy || (!active && !select.length);
  $("tail").textContent = active ? "Stop tail" : "Start tail";
  $("consume-options").disabled = readerBusy || !select.length;
  $("pause").disabled = readerBusy || (readerState !== "READING" && readerState !== "PAUSED");
  $("pause").textContent = readerState === "PAUSED" ? "Resume" : "Pause";
  $("messages-live").hidden = readerState !== "READING" || !readerFollowing;
}

function setReaderState(state, info = "") {
  readerState = state;
  const labels = {IDLE: "Idle", STARTING: "Starting…", READING: readerFollowing ? "Live" : "Reading",
    PAUSED: "Paused", ERROR: "Read failed", RECONNECTING: "Kafka reconnecting…", COMPLETE: "Complete",
    STOPPED: "Stopped", INTERRUPTED: "Interrupted"};
  $("reader-state").textContent = labels[state] || state;
  $("reader-info").textContent = info;
  $("reader-info").hidden = !info;
  updateReaderControls();
}

function activateRead(id) {
  if (pendingRead?.id !== id) return;
  readerID = id;
  readerFollowing = pendingRead.follow;
  pendingRead = null;
  clearRecords();
  setReaderState("STARTING");
}

async function readerCommand(action, options) {
  if (readerBusy) return false;
  if (stream.readyState !== EventSource.OPEN) {
    setReaderState("INTERRUPTED", "Connect to the event stream before starting a reader.");
    return false;
  }
  readerBusy = true;
  const id = action === "start" ? ++nextReaderID : readerID;
  if (action === "start") pendingRead = {id, follow: options.follow};
  updateReaderControls();
  try {
    const response = await fetch("./reader", {
      method: "PUT", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({session, id, action, options}),
    });
    if (!response.ok) throw new Error((await response.text()).trim());
    if (action === "start") {
      // The events stream may have delivered the first batch or disconnected
      // while the start request was waiting for its HTTP response.
      activateRead(id);
      return readerID === id && readerState !== "INTERRUPTED";
    }
    return true;
  } catch (error) {
    if (pendingRead?.id === id) pendingRead = null;
    setReaderState(readerState, error.message);
    return false;
  } finally {
    readerBusy = false;
    updateReaderControls();
  }
}

function receiveRecords(update) {
  activateRead(update.id);
  if (update.id !== readerID || readerState === "INTERRUPTED") return;
  const counts = update.matched === 0 && update.scanned === 0 ? "" :
    number(update.matched) + " matched / " + number(update.scanned) + " scanned";
  setReaderState(update.state, [update.info, counts].filter(Boolean).join(" · "));
  if (!activeReaderStates.has(readerState)) updatePartitions();
  for (const record of update.records || []) {
    records.set(recordKey(record), record);
    if (records.size > maxRecords) records.delete(records.keys().next().value);
  }
  scheduleDraw();
}

function openConsume() {
  if ($("consume-options").disabled) return;
  const current = $("partition").value;
  const chosen = new Set([...$("consume-partitions").selectedOptions].map(option => option.value));
  const options = document.createDocumentFragment();
  for (const source of $("partition").options) {
    const option = new Option(source.text, source.value);
    option.selected = chosen.has(source.value);
    options.append(option);
  }
  $("consume-partitions").replaceChildren(options);
  if (!$("consume-partitions").selectedOptions.length) $("consume-partitions").value = current;
  $("consume-error").hidden = true;
  $("consume").showModal();
}

function initRecords() {
  $("tail").onclick = () => {
    if (activeReaderStates.has(readerState)) return readerCommand("stop");
    return readerCommand("start", {topic, partitions: [Number($("partition").value)],
      start: "recent", recent: "20", follow: true});
  };
  $("pause").onclick = () => readerCommand(readerState === "PAUSED" ? "resume" : "pause");
  $("consume-options").onclick = openConsume;
  $("consume-cancel").onclick = () => { if (!readerBusy) $("consume").close(); };
  $("consume").oncancel = event => { if (readerBusy) event.preventDefault(); };
  const follow = $("consume-follow");
  let followAfterBacklog = follow.checked;
  $("consume-start").onchange = () => {
    const field = $("consume-position");
    startPositions[positionMode] = field.value;
    if (positionMode !== "end") followAfterBacklog = follow.checked;
    positionMode = $("consume-start").value;
    follow.disabled = positionMode === "end";
    follow.checked = follow.disabled || followAfterBacklog;
    const help = {recent: "Offsets back", offset: "Offset", timestamp: "ISO 8601 timestamp"};
    const label = $("consume-position-label");
    label.hidden = !Object.hasOwn(help, positionMode);
    label.firstChild.textContent = (help[positionMode] || "") + " ";
    field.inputMode = positionMode === "timestamp" ? "text" : "numeric";
    field.placeholder = positionMode === "timestamp" ? "2026-12-12T12:00:00Z" : "";
    field.value = startPositions[positionMode] || "";
    field.required = !label.hidden;
  };
  $("consume-form").onsubmit = async event => {
    event.preventDefault();
    const start = $("consume-start").value;
    const position = $("consume-position").value.trim();
    const limit = $("consume-limit").value.trim();
    const error = $("consume-error");
    const validInteger = value => /^(0|[1-9][0-9]*)$/.test(value);
    if (!validInteger(limit) || (["offset", "recent"].includes(start) && !validInteger(position))) {
      error.textContent = "Enter whole nonnegative offsets and limits.";
      error.hidden = false;
      return;
    }
    $("consume-submit").disabled = true;
    const ok = await readerCommand("start", {topic, start, limit,
      partitions: [...$("consume-partitions").selectedOptions].map(option => Number(option.value)),
      recent: start === "recent" ? position : "0", offset: start === "offset" ? position : "0",
      timestamp: start === "timestamp" ? position : "", follow: follow.checked,
      key: $("consume-key").value, key_op: Number($("consume-key-op").value),
      value: $("consume-value").value, value_op: Number($("consume-value-op").value),
    });
    $("consume-submit").disabled = false;
    if (ok) {
      $("consume").close();
      $("tail").focus();
    } else {
      error.textContent = $("reader-info").textContent;
      error.hidden = false;
    }
  };
  $("partition").onchange = () => {
    $("consume-partitions").replaceChildren();
    clearRecords();
  };
  $("record-filter").oninput = scheduleDraw;
  $("follow-records").onchange = scheduleDraw;
  $("payload-view").onchange = () => drawInspector(records.get(selectedRecord));
  $("copy").onclick = async () => {
    try {
      const text = $("payload").hidden ? $("structured-payload").innerText : $("payload").textContent;
      await navigator.clipboard.writeText(text);
      $("copy").textContent = "Copied";
    } catch {
      $("copy").textContent = "Select and copy";
    }
    setTimeout(() => { $("copy").textContent = "Copy view"; }, 1800);
  };
}
