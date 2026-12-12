"use strict";

let inspection;
let lastInspection;
let pinnedRecord;
let matchedRanges = [];
let matchIndex = -1;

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
  $("structured-payload").replaceChildren();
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
      container.append(pre);
    }
    container.hidden = !container.childElementCount;
    inspectStatus(view.notice || (container.hidden ? "No structured data to show." : ""));
    refreshPayloadSearch();
  } catch (error) {
    if (!request.signal.aborted) inspectStatus(error.message);
  }
}

function treeElement(node, root = false) {
  if (!node.children?.length) return span(node.label, "tree-leaf");
  const branch = document.createElement("details");
  branch.open = root;
  const summary = document.createElement("summary");
  summary.textContent = node.label;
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
    CSS.highlights.set("payload-match", new Highlight(range));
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
      $("compare-" + side).textContent = row.value_missing ? "Null value" : row.value.text;
    }
    $("comparison").showModal();
  };
  $("clear-comparison").onclick = () => {
    pinnedRecord = null;
    updateCompare(records.get(selectedRecord));
    $("compare-record").focus();
  };
}
