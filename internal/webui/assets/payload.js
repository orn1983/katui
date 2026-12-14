"use strict";

let inspection;
let lastInspection;
let pinnedRecord;
let matchedRanges = [];
let matchIndex = -1;

// Color only the visible, already formatted JSON. Keep a single text node so
// searches and selections can span tokens without changing the copied text.
function refreshJSONColors() {
  if (!CSS.highlights || typeof Highlight === "undefined") return;
  for (const kind of ["object", "array", "string", "number", "boolean", "null"]) CSS.highlights.delete("json-" + kind);
  if (!document.documentElement.classList.contains("json-colors")) return;
  const colors = {};
  const target = $("comparison").open ? "#comparison" : ".inspector";
  for (const pane of document.querySelectorAll(target + " pre.json")) {
    const node = pane.firstChild;
    if (!node) continue;
    const tokens = /"(?:[^"\\]|\\.)*"|[{}\[\]]|-?\d+(?:\.\d+)?(?:[Ee][+-]?\d+)?|true|false|null/g;
    for (const match of node.data.matchAll(tokens)) {
      const token = match[0], end = match.index + token.length;
      let kind;
      switch (token[0]) {
        case '"': kind = node.data[end] === ":" ? "object" : "string"; break;
        case "{": case "}": kind = "object"; break;
        case "[": case "]": kind = "array"; break;
        case "t": case "f": kind = "boolean"; break;
        case "n": kind = "null"; break;
        default: kind = "number";
      }
      colors[kind] ??= new Highlight();
      colors[kind].add(new StaticRange({startContainer: node, startOffset: match.index, endContainer: node, endOffset: end}));
    }
  }
  for (const [kind, highlight] of Object.entries(colors)) CSS.highlights.set("json-" + kind, highlight);
}

function payloadQuery(record) {
  return {session, reader: readerID, partition: record.partition, offset: record.offset};
}

function drawPayloadOptions(record) {
  const download = $("download-payload");
  download.hidden = !record?.can_download;
  if (!download.hidden) download.href = "./payload?" + new URLSearchParams(payloadQuery(record));
  updateCompare(record);
  const mode = $("payload-view").value;
  const protobuf = mode === "proto" || mode === "proto-tree";
  const structured = mode !== "auto" && mode !== "raw";
  $("payload").hidden = structured;
  $("csv-options").hidden = mode !== "csv" && mode !== "pivot";
  $("proto-options").hidden = !protobuf;
  const changed = {record, mode, delimiter: $("csv-delimiter").value, header: $("csv-header").checked, reader: readerID,
    type: $("proto-override").value, fallback: $("proto-fallback").value, framing: $("proto-framing").value, schemaVersion};
  if (lastInspection && Object.keys(changed).every(key => changed[key] === lastInspection[key])) return;
  lastInspection = changed;
  inspection?.abort();
  const view = mode === "raw" ? record?.raw || record?.value : record?.value;
  $("payload").textContent = !structured && view && !record.value_missing ? view.text : "";
  $("payload").classList.toggle("json", mode === "auto" && view?.encoding === "json");
  $("structured-payload").replaceChildren();
  if (!$("comparison").open) refreshJSONColors();
  $("structured-payload").hidden = true;
  $("inspection-state").hidden = true;
  $("find-payload").disabled = !record || !!record.value_missing;
  refreshPayloadSearch();
  if (!structured || !record) return;
  if (!record.can_download) {
    inspectStatus(record.value_missing ? "This record has a null value." : "The full value was unavailable to inspect.");
    return;
  }
  inspectRecord(changed);
}

function inspectStatus(text) {
  $("inspection-state").textContent = text;
  $("inspection-state").hidden = !text;
}

async function inspectRecord(options) {
  const request = new AbortController();
  inspection = request;
  inspectStatus("Inspecting…");
  try {
    const response = await fetch("./payload/inspect", {method: "POST", signal: request.signal,
      headers: {"Content-Type": "application/json"}, body: JSON.stringify({
        ...payloadQuery(options.record), mode: options.mode, delimiter: options.delimiter, header: options.header,
        type: options.type, fallback: options.fallback, framing: options.framing,
      })});
    if (!response.ok) throw new Error((await response.text()).trim());
    const view = await response.json();
    if (request.signal.aborted) return;
    const container = $("structured-payload");
    if (view.tree) container.append(treeElement(view.tree, true));
    else if (view.columns) container.append(csvElement(view));
    else if (view.text) {
      const pre = document.createElement("pre");
      pre.textContent = view.text;
      pre.className = "json";
      container.append(pre);
      if (!$("comparison").open) refreshJSONColors();
    }
    container.hidden = !container.childElementCount;
    inspectStatus(view.notice || (container.hidden ? "No structured data to show." : ""));
    refreshPayloadSearch();
  } catch (error) {
    if (!request.signal.aborted) inspectStatus(error.message);
  }
}

function treeElement(node, root = false) {
  const label = span(node.label, "json-" + node.kind);
  if (!node.children?.length) {
    label.classList.add("tree-leaf");
    label.tabIndex = -1;
    return label;
  }
  const branch = document.createElement("details");
  branch.open = root;
  const summary = document.createElement("summary");
  summary.append(label);
  branch.append(summary);
  for (const child of node.children) branch.append(treeElement(child));
  return branch;
}

function csvElement(view) {
  const table = document.createElement("table");
  table.className = "csv-view";
  const header = table.createTHead().insertRow();
  for (const title of view.columns) {
    const cell = document.createElement("th");
    cell.scope = "col";
    cell.textContent = title;
    header.append(cell);
  }
  const body = table.createTBody();
  for (const row of view.rows || []) {
    const tr = body.insertRow();
    for (const [index] of view.columns.entries()) tr.insertCell().textContent = row[index] ?? "";
  }
  return table;
}

function describeRecord(record) {
  return "Partition " + record.partition + " · Offset " + record.offset;
}

function updateCompare(record) {
  const count = checkedRecords.size;
  $("compare-record").disabled = !count && (!record || pinnedRecord === record);
  $("compare-record").textContent = count ? "View checked (" + count + ")" : pinnedRecord ? "Compare with pin" : "Pin for comparison";
  $("clear-comparison").hidden = !pinnedRecord;
  $("compare-status").textContent = pinnedRecord ? describeRecord(pinnedRecord) + " pinned" : "";
}

function previewMetadata(row) {
  const key = row.key_missing ? "∅" : row.key.text;
  const lines = [row.timestamp, "Key  " + key, "Size  " + row.value_bytes + " B",
    "Headers  " + (row.headers?.length || 0) + " / " + row.header_count];
  for (const header of row.headers || []) {
    lines.push(header.key + "  " + (header.missing ? "∅" : header.value.text +
      (header.value.encoding === "base64" ? " (base64)" : "") + (header.value.truncated ? " (truncated)" : "")));
  }
  return lines.join("\n");
}

// Keep a snapshot while the reader continues. Only highlight two previews
// at once, even when the entire record buffer was checked.
function showComparison(rows) {
  if (!rows.length) return;
  const dialog = $("comparison");
  let index = 0;
  let metadata = false;
  function draw() {
    $("compare-values").setAttribute("aria-pressed", String(!metadata));
    $("compare-metadata").setAttribute("aria-pressed", String(metadata));
    $("compare-prev").hidden = $("compare-next").hidden = rows.length <= 2;
    $("compare-prev").disabled = !index;
    $("compare-next").disabled = index + 2 >= rows.length;
    $("compare-position").textContent = rows.length > 2 ? (index + 1) + "–" + (index + 2) + " of " + rows.length : "";
    for (const [side, row] of [["left", rows[index]], ["right", rows[index + 1]]]) {
      const pre = $("compare-" + side);
      pre.parentElement.hidden = !row;
      if (!row) continue;
      $("compare-" + side + "-title").textContent = describeRecord(row) + (!metadata && row.value.truncated ? " · truncated" : "");
      pre.textContent = metadata ? previewMetadata(row) : row.value_missing ? "Null value" : row.value.text;
      pre.classList.toggle("json", !metadata && row.value.encoding === "json");
      pre.scrollTo(0, 0);
    }
    refreshJSONColors();
  }
  const commands = {"1": "compare-values", "2": "compare-metadata", ArrowLeft: "compare-prev", ArrowRight: "compare-next"};
  $("compare-values").onclick = () => { metadata = false; draw(); };
  $("compare-metadata").onclick = () => { metadata = true; draw(); };
  $("compare-prev").onclick = () => { index--; draw(); };
  $("compare-next").onclick = () => { index++; draw(); };
  dialog.onkeydown = event => {
    if (!$("tui-shortcuts").checked || event.isComposing || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
    if (!Object.hasOwn(commands, event.key)) return;
    event.preventDefault();
    $(commands[event.key]).click();
  };
  dialog.onclose = () => {
    if (dialog.open) return;
    dialog.onkeydown = dialog.onclose = null;
    for (const id of Object.values(commands)) $(id).onclick = null;
    for (const pre of dialog.querySelectorAll("pre")) pre.replaceChildren();
    refreshJSONColors();
  };
  dialog.showModal();
  draw();
}

function payloadPane() {
  return $("payload").hidden ? $("structured-payload") : $("payload");
}

// Each branch is a details element whose first child is its summary. Walk just
// the path to the next visible node, even when the tree has thousands of rows.
function moveTreeNode(pane, target, direction) {
  const row = target.closest("summary, .tree-leaf") || pane.firstElementChild;
  const node = row.matches("summary") ? row.parentElement : row;
  let next = node;
  if (direction === "left") {
    if (node.open) node.open = false;
    else if (node.parentElement !== pane) next = node.parentElement;
  } else if (direction === "right") {
    if (node.open) next = node.children[1];
    else if (node.matches("details")) node.open = true;
  } else if (direction === "up") {
    next = node.previousElementSibling || node;
    while (next.open) next = next.lastElementChild;
  } else if (node.open) {
    next = node.children[1];
  } else {
    while (!next.nextElementSibling && next.parentElement !== pane) next = next.parentElement;
    next = next.nextElementSibling || node;
  }
  (next.matches("details") ? next.firstElementChild : next).focus();
}

function handlePayloadSelection(event) {
  if (event.shiftKey || (event.altKey && event.ctrlKey)) return false;
  const pane = payloadPane();
  const selection = window.getSelection();
  if ((event.altKey || event.ctrlKey) && (event.key === "ArrowLeft" || event.key === "ArrowRight")) {
    const step = event.ctrlKey ? pane.clientWidth / 2 : 64;
    pane.scrollLeft += event.key === "ArrowLeft" ? -step : step;
  } else if (event.ctrlKey && event.key === "a") {
    selection.selectAllChildren(pane);
  } else if (!event.ctrlKey && !event.altKey && event.key === "y" && !selection.isCollapsed &&
      pane.contains(selection.anchorNode) && pane.contains(selection.focusNode)) {
    const text = selection.toString();
    if (!navigator.clipboard) inspectStatus("Use the browser's Copy command to copy the selection.");
    else navigator.clipboard.writeText(text).then(() => {
      if (selection.toString() === text && pane.contains(selection.anchorNode)) selection.removeAllRanges();
    }).catch(() => inspectStatus("Use the browser's Copy command to copy the selection."));
  } else return false;
  event.preventDefault();
  return true;
}

function navigatePayload(event) {
  if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return false;
  if (event.key === "Escape" && !$("payload-finder").hidden) {
    event.preventDefault();
    closePayloadSearch();
    return true;
  }
  const direction = {h: "left", j: "down", k: "up", l: "right",
    ArrowLeft: "left", ArrowDown: "down", ArrowUp: "up", ArrowRight: "right"}[event.key];
  if (!direction || !window.getSelection().isCollapsed) return false;
  event.preventDefault();
  const pane = payloadPane();
  if (pane.firstElementChild?.matches("details, .tree-leaf")) {
    moveTreeNode(pane, event.target, direction);
  } else {
    const line = parseFloat(getComputedStyle(pane).lineHeight);
    if (direction === "up" || direction === "down") pane.scrollTop += line * (direction === "up" ? -4 : 4);
    else pane.scrollLeft += direction === "left" ? -64 : 64;
  }
  return true;
}

function openPayloadSearch() {
  if ($("find-payload").disabled) return;
  $("payload-finder").hidden = false;
  $("payload-search").focus();
  refreshPayloadSearch();
}

function closePayloadSearch() {
  $("payload-finder").hidden = true;
  refreshPayloadSearch();
  $("find-payload").focus();
}

function refreshPayloadSearch() {
  CSS.highlights?.delete("payload-match");
  matchedRanges = [];
  matchIndex = -1;
  if ($("payload-finder").hidden) return;
  const query = $("payload-search").value;
  if (query) {
    const escaped = query.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const expression = new RegExp(escaped, "giu");
    const tree = document.createTreeWalker(payloadPane(), NodeFilter.SHOW_TEXT);
    for (let text; (text = tree.nextNode()) && matchedRanges.length < 10000;) {
      for (const match of text.data.matchAll(expression)) {
        const range = new Range();
        range.setStart(text, match.index);
        range.setEnd(text, match.index + match[0].length);
        matchedRanges.push(range);
        if (matchedRanges.length >= 10000) break;
      }
    }
  }
  $("payload-prev").disabled = !matchedRanges.length;
  $("payload-next").disabled = !matchedRanges.length;
  $("payload-search-result").textContent = query && !matchedRanges.length ? "No matches" : "";
  if (matchedRanges.length) movePayloadMatch(1);
}

function movePayloadMatch(direction) {
  if (!matchedRanges.length) return;
  matchIndex = (matchIndex + direction + matchedRanges.length) % matchedRanges.length;
  const range = matchedRanges[matchIndex];
  let details = range.startContainer.parentElement.closest("details");
  while (details) {
    details.open = true;
    details = details.parentElement.closest("details");
  }
  if (CSS.highlights && typeof Highlight !== "undefined") {
    const highlight = new Highlight(range);
    highlight.priority = 1;
    CSS.highlights.set("payload-match", highlight);
  } else {
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
  }
  const pane = payloadPane();
  const bounds = pane.getBoundingClientRect();
  const match = range.getBoundingClientRect();
  if (match.top < bounds.top || match.bottom > bounds.bottom) pane.scrollTop += match.top - bounds.top - 16;
  $("payload-search-result").textContent = (matchIndex + 1) + " / " + matchedRanges.length;
}

async function copyRawPayload() {
  const record = records.get(selectedRecord);
  if (!record || record.value_missing) return;
  try {
    let raw = record.raw || record.value;
    if (raw.truncated) {
      if (!record.can_download || record.value_bytes > 8 * 1024 * 1024) throw new Error("Download the retained value to copy it.");
      const response = await fetch($("download-payload").href);
      if (!response.ok) throw new Error("The retained value is unavailable.");
      raw = {text: new TextDecoder("utf-8", {fatal: true}).decode(await response.arrayBuffer())};
    } else if (raw.encoding === "base64") {
      throw new Error("Download binary values to keep their original bytes.");
    }
    await navigator.clipboard.writeText(raw.text);
    $("copy").textContent = "Copied raw";
    setTimeout(() => { $("copy").textContent = "Copy view"; }, 1800);
  } catch (error) {
    inspectStatus(error.message);
  }
}

function initPayload() {
  const toggle = $("toggle-color");
  const showColors = enabled => {
    document.documentElement.classList.toggle("json-colors", enabled);
    toggle.setAttribute("aria-pressed", String(enabled));
    refreshJSONColors();
  };
  let enabled = true;
  try { enabled = localStorage.getItem("katui-json-colors") !== "off"; } catch {}
  showColors(enabled);
  toggle.onclick = () => {
    enabled = !enabled;
    showColors(enabled);
    try { localStorage.setItem("katui-json-colors", enabled ? "on" : "off"); } catch {}
  };
  $("find-payload").onclick = openPayloadSearch;
  $("payload-search-close").onclick = closePayloadSearch;
  $("payload-prev").onclick = () => movePayloadMatch(-1);
  $("payload-next").onclick = () => movePayloadMatch(1);
  $("payload-search").oninput = refreshPayloadSearch;
  $("payload-finder").onkeydown = event => {
    if (event.isComposing || event.ctrlKey || event.metaKey || event.altKey) return;
    if (event.key === "Enter" && event.target === $("payload-search")) {
      event.preventDefault();
      const pane = payloadPane();
      if ($("tui-shortcuts").checked && !event.shiftKey && !pane.hidden) {
        const match = matchedRanges[matchIndex]?.startContainer.parentElement;
        (match?.closest("summary, .tree-leaf") || pane).focus({preventScroll: true});
      } else {
        movePayloadMatch(event.shiftKey ? -1 : 1);
      }
    } else if (event.key === "Escape") {
      event.preventDefault();
      closePayloadSearch();
    }
  };
  for (const id of ["csv-delimiter", "csv-header"]) {
    $(id).onchange = () => drawPayloadOptions(records.get(selectedRecord));
  }
  $("compare-record").onclick = () => {
    if (checkedRecords.size) {
      showComparison([...checkedRecords].map(id => records.get(id)).filter(Boolean));
      return;
    }
    const record = records.get(selectedRecord);
    if (!record || record === pinnedRecord) return;
    if (!pinnedRecord) {
      pinnedRecord = record;
      updateCompare(record);
      $("clear-comparison").focus();
      return;
    }
    showComparison([pinnedRecord, record]);
  };
  $("clear-comparison").onclick = () => {
    pinnedRecord = null;
    updateCompare(records.get(selectedRecord));
    $("compare-record").focus();
  };
}
