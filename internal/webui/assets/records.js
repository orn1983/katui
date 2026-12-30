"use strict";

const maxRecords = 200;
const records = new Map();
const rowButtons = new Map();
const checkedRecords = new Set();
// Remember only submitted Consume choices. The tail picker has its own partition.
const consumeSelections = new Map();
let selectedRecord = "";
let inspectorRecord;
let drawPending = 0;
let readerID = 0;
let nextReaderID = 0;
let pendingRead;
let readerState = "IDLE";
let readerBusy = false;
let readerFollowing = false;
let positionMode = "recent";
const startPositions = {recent: "100", offset: "0", timestamp: ""};
const activeReaderStates = new Set(["STARTING", "CONNECTING", "READING", "PAUSED", "RECONNECTING"]);
const recordKey = record => record.partition + ":" + record.offset;

function clearRecords() {
  records.clear();
  rowButtons.clear();
  checkedRecords.clear();
  $("records").replaceChildren();
  selectedRecord = "";
  drawInspector();
  scheduleDraw();
}

function checkVisibleRecords(checked) {
  if (!checked) {
    checkedRecords.clear();
  } else {
    flushRecordDraw();
    for (const [id, button] of Array.from(rowButtons).reverse()) {
      if (!button.hidden) checkedRecords.add(id);
    }
  }
  scheduleDraw();
}

function recordMatches(record, filter) {
  return !filter || [record.offset, record.partition + ":" + record.offset, record.key.text,
    (record.raw || record.value).text].some(value => value.toLowerCase().includes(filter));
}

function scheduleDraw() {
  if (!drawPending) drawPending = requestAnimationFrame(drawRecords);
}

// Keyboard actions can arrive before the latest filter or selection is drawn.
function flushRecordDraw() {
  if (!drawPending) return;
  cancelAnimationFrame(drawPending);
  drawRecords();
}

function drawRecords() {
  drawPending = 0;
  const list = $("records");
  const focused = list.contains(document.activeElement) ? document.activeElement : null;
  const filter = $("record-filter").value.toLowerCase().trim();
  for (const [id, button] of rowButtons) {
    if (!records.has(id)) {
      button.parentElement.remove();
      checkedRecords.delete(id);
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
      const check = document.createElement("input");
      check.type = "checkbox";
      check.tabIndex = -1;
      check.setAttribute("aria-label", "Check " + describeRecord(record));
      check.onchange = () => {
        if (check.checked) checkedRecords.add(id);
        else checkedRecords.delete(id);
        button.focus({preventScroll: true});
        scheduleDraw();
      };
      const row = document.createElement("div");
      row.append(check, button);
      rowButtons.set(id, button);
      list.prepend(row);
    }
    button.previousElementSibling.checked = checkedRecords.has(id);
    button.parentElement.hidden = button.hidden = !recordMatches(record, filter);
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
  const total = filter ? shown + " / " + records.size : records.size + " / " + maxRecords;
  $("record-count").textContent = checkedRecords.size ? total + " · " + checkedRecords.size + " checked" : total;
  $("check-visible").disabled = !shown;
  $("uncheck-records").disabled = !checkedRecords.size;
  $("compare-record").disabled = !checkedRecords.size;
  $("record-empty").hidden = shown > 0;
  $("record-empty").textContent = filter ? "No matching records." :
    records.size ? "No records to show." : readerState === "COMPLETE" ? "The reader found no matching records." : "Records will appear when a reader finds them.";
  drawInspector(records.get(selectedRecord));
}

function drawRecordMetadata(record, view) {
  const meta = record
    ? ["Partition " + record.partition, "Offset " + record.offset, record.timestamp,
       record.value_missing ? "Null payload" : view.encoding + (view.truncated ? " (truncated)" : "")]
      .filter(Boolean).join(" · ")
    : "Select a record to inspect its payload.";
  if ($("record-meta").textContent !== meta) $("record-meta").textContent = meta;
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
  $("record-headers").scrollTop = 0;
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
  const labels = {IDLE: "Idle", STARTING: "Starting…", CONNECTING: "Connecting…", READING: readerFollowing ? "Live" : "Reading",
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

function selectedPartitions() {
  return [...$("consume-partitions").querySelectorAll("input:checked")].map(input => Number(input.value));
}

function updatePartitionCount() {
  const count = selectedPartitions().length;
  const total = $("consume-partitions").childElementCount;
  const message = count > 512 ? " · Maximum 512" : "";
  $("consume-count").textContent = count + " / " + total + " selected" + message;
  $("consume-count").classList.toggle("critical", count > 512);
  $("consume-submit").disabled = readerBusy || !count || count > 512;
}

function checkPartitions(checked) {
  for (const input of $("consume-partitions").querySelectorAll("input")) input.checked = checked;
  updatePartitionCount();
}

function openConsume(partition = null) {
  if ($("consume-options").disabled) return;
  const current = $("partition").value;
  const chosen = partition === null ? consumeSelections.get(topic) : new Set([partition]);
  const list = $("consume-partitions");
  const rows = document.createDocumentFragment();
  for (const source of $("partition").options) {
    const row = document.createElement("label");
    const input = document.createElement("input");
    input.type = "checkbox";
    input.value = source.value;
    input.checked = !chosen || chosen.has(Number(source.value));
    input.tabIndex = source.value === current ? 0 : -1;
    row.append(input, span("Partition " + source.text));
    rows.append(row);
  }
  list.replaceChildren(rows);
  const active = list.querySelector('[tabindex="0"]') || list.querySelector("input");
  if (!active) return;
  active.tabIndex = 0;
  showName("consume-topic", topic);
  updatePartitionCount();
  $("consume-error").hidden = true;
  $("consume").showModal();
  active.focus();
}

function initRecords() {
  $("check-visible").onclick = () => checkVisibleRecords(true);
  $("uncheck-records").onclick = () => checkVisibleRecords(false);
  $("tail").onclick = () => {
    if (activeReaderStates.has(readerState)) return readerCommand("stop");
    return readerCommand("start", {topic, partitions: [Number($("partition").value)],
      start: "recent", recent: "20", follow: true});
  };
  $("pause").onclick = () => readerCommand(readerState === "PAUSED" ? "resume" : "pause");
  $("consume-options").onclick = () => openConsume();
  const partitions = $("consume-partitions");
  partitions.onchange = updatePartitionCount;
  bindChoiceList(partitions, "input");
  $("consume-all").onclick = () => checkPartitions(true);
  $("consume-none").onclick = () => checkPartitions(false);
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
    updateConsumeHints();
    field.inputMode = positionMode === "timestamp" ? "text" : "numeric";
    field.placeholder = positionMode === "timestamp" ? "2026-12-12T12:00:00Z" : "";
    field.value = startPositions[positionMode] || "";
    field.required = !$("consume-position-label").hidden;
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
    if ($("consume-submit").disabled) return;
    $("consume-submit").disabled = true;
    const partitions = selectedPartitions();
    const ok = await readerCommand("start", {topic, start, limit, partitions,
      recent: start === "recent" ? position : "0", offset: start === "offset" ? position : "0",
      timestamp: start === "timestamp" ? position : "", follow: follow.checked,
      key: $("consume-key").value, key_op: Number($("consume-key-op").value),
      value: $("consume-value").value, value_op: Number($("consume-value-op").value),
    });
    updatePartitionCount();
    if (ok) {
      consumeSelections.set(topic, new Set(partitions));
      $("consume").close();
      $("tail").focus();
    } else {
      error.textContent = $("reader-info").textContent;
      error.hidden = false;
    }
  };
  $("partition").onchange = clearRecords;
  $("record-filter").oninput = scheduleDraw;
  $("follow-records").onchange = scheduleDraw;
  $("payload-view").onchange = () => {
    saveInspector("mode", {mode: $("payload-view").value});
    drawInspector(records.get(selectedRecord));
    drawShortcutGuide();
  };
  $("copy").onclick = async () => {
    flushRecordDraw();
    if ($("copy").disabled) return;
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
