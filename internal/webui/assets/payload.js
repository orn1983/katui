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
  $("compare-record").disabled = !record || pinnedRecord === record;
  $("compare-record").textContent = pinnedRecord ? "Compare with pin" : "Pin for comparison";
  $("clear-comparison").hidden = !pinnedRecord;
  $("compare-status").textContent = pinnedRecord ? describeRecord(pinnedRecord) + " pinned" : "";
}

function payloadPane() {
  return $("payload").hidden ? $("structured-payload") : $("payload");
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
  $("payload-search").onkeydown = event => {
    if (event.key === "Enter") {
      event.preventDefault();
      movePayloadMatch(event.shiftKey ? -1 : 1);
    } else if (event.key === "Escape") {
      event.preventDefault();
      closePayloadSearch();
    }
  };
  for (const id of ["csv-delimiter", "csv-header"]) {
    $(id).onchange = () => drawPayloadOptions(records.get(selectedRecord));
  }
  $("compare-record").onclick = () => {
    const record = records.get(selectedRecord);
    if (!record || record === pinnedRecord) return;
    if (!pinnedRecord) {
      pinnedRecord = record;
      updateCompare(record);
      $("clear-comparison").focus();
      return;
    }
    for (const [side, row] of [["left", pinnedRecord], ["right", record]]) {
      $("compare-" + side + "-title").textContent = describeRecord(row) + (row.value.truncated ? " · truncated" : "");
      const pre = $("compare-" + side);
      pre.textContent = row.value_missing ? "Null value" : row.value.text;
      pre.classList.toggle("json", row.value.encoding === "json");
    }
    $("comparison").showModal();
    refreshJSONColors();
  };
  $("comparison").onclose = refreshJSONColors;
  $("clear-comparison").onclick = () => {
    pinnedRecord = null;
    updateCompare(records.get(selectedRecord));
    $("compare-record").focus();
  };
}
