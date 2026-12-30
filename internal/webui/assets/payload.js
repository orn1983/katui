"use strict";

let inspection;
let autoloadTimer;
let lastInspection;
let matchedRanges = [];
let matchIndex = -1;
let csvColumns = [];
let csvDelimiter = "";
const maxRawBytes = 8 << 20;
const maxDecodedBytes = 1 << 20;

function payloadQuery(record, reader = readerID) {
  return {session, reader, partition: record.partition, offset: record.offset};
}

function inspectionOptions(mode) {
  const csv = mode === "csv" || mode === "pivot";
  const proto = mode.startsWith("proto");
  return {mode, reader: readerID, columns: csv ? csvColumns : undefined,
    delimiter: csv ? csvDelimiter : undefined, header: csv ? $("csv-header").checked : undefined,
    type: proto ? $("proto-override").value : undefined, fallback: $("proto-fallback").value, framing: $("proto-framing").value,
    schemaVersion, schema_id: proto || mode.startsWith("auto") ? activeSchema?.id : undefined};
}

// Short JSON, text and binary previews arrive ready to display. Only ask
// the server to inspect a full value if a decoder might add information.
function autoCandidate(record, options) {
  if (!record?.can_download || record.value_missing || record.value_bytes > maxDecodedBytes) return false;
  if (options.schema_id) return true;
  const value = record.value;
  if (value.encoding !== "text") return false;
  const prefix = value.text.trimStart();
  // Truncation can hide the first token or cut a JSON scalar short.
  return /^[<{\["]/.test(prefix) || (!!value.truncated && (!prefix || /^[-\dtfn]/.test(prefix)));
}

function previewSize(record) {
  return "Preview · 8 KiB of " + byteSize(record.value_bytes);
}

function loadRestriction(record, mode) {
  if (!record.can_download) return "The full value is unavailable.";
  if (record.value_bytes > maxRawBytes) return "Download the full value to open records over 8 MiB.";
  if (record.value_bytes > maxDecodedBytes && mode !== "raw" && mode !== "json" && !mode.startsWith("auto")) {
    return "This view supports up to 1 MiB. Try Raw or JSON formatted, or download the full value.";
  }
  return "";
}

// The same gate applies to navigation, live updates and both comparison panes.
function shouldInspect(record, options, load = false) {
  if (!record?.can_download || record.value_missing) return false;
  if (record.value.truncated) return (load || options.autoload) && !loadRestriction(record, options.mode);
  if (options.mode.startsWith("auto")) return autoCandidate(record, options);
  return options.mode !== "raw";
}

async function fetchInspection(options, signal) {
  const {record, reader, mode, delimiter, header, columns, type, fallback, framing, schema_id, field_formats} = options;
  if (mode === "raw" || (mode.startsWith("auto") && !autoCandidate(record, options))) {
    return fetchRawValue(record, signal, reader);
  }
  if (mode.startsWith("proto") && !schema_id) throw new Error("Load a Protobuf schema in the inspector first.");
  const response = await fetch("./payload/inspect", {method: "POST", signal,
    headers: {"Content-Type": "application/json"}, body: JSON.stringify({
      ...payloadQuery(record, reader), mode, delimiter, header, columns, type, fallback, framing, schema_id, field_formats,
    })});
  if (response.status === 404) throw new Error("This record is no longer retained. Read it again to inspect its value.");
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function drawInspector(record) {
  const mode = $("payload-view").value;
  const protobuf = mode.startsWith("proto");
  const structured = mode !== "auto" && mode !== "raw";
  $("csv-options").hidden = mode !== "csv" && mode !== "pivot";
  $("proto-options").hidden = !protobuf && mode !== "auto";
  $("auto-hint").hidden = protobuf || !!activeSchema;
  $("proto-override").parentElement.hidden = $("type-hint").hidden = !protobuf;
  $("proto-fallback").parentElement.hidden = $("proto-framing").parentElement.hidden = !protobuf && !activeSchema;
  $("fallback-hint").hidden = !activeSchema;
  const options = inspectionOptions(mode);
  if (record?.value.truncated) options.autoload = $("autoload-large").checked;
  // A busy live stream can outpace the decoder. Let the current sample finish
  // and skip straight to the newest row. Manual navigation still cancels it.
  const sameOptions = lastInspection && !(lastInspection.deferred && inspectorVisible()) &&
    Object.keys(options).every(key => options[key] === lastInspection[key]);
  if (sameOptions && (record === lastInspection.record || (inspection && record && $("follow-records").checked))) {
    return;
  }
  // Keep the previous frame while decoding, but release its shortcuts when changing format.
  if (lastInspection?.mode !== mode) {
    const actions = $("tree-actions");
    if (actions.contains(document.activeElement)) payloadPane().focus({preventScroll: true});
    actions.hidden = true;
  }
  lastInspection = {...options, record};
  clearTimeout(autoloadTimer);
  inspection?.abort();
  const decode = shouldInspect(record, options);
  if ((decode || record?.value.truncated) && !inspectorVisible()) {
    lastInspection.deferred = true;
    showInspection(lastInspection);
  } else if (decode) {
    if (options.autoload && !$("follow-records").checked) {
      // Let rapid navigation settle. Live following instead coalesces above.
      showInspection(lastInspection);
      autoloadTimer = setTimeout(() => {
        if (inspectorVisible()) inspectRecord(lastInspection);
        else lastInspection.deferred = true;
      }, 90);
    } else {
      inspectRecord(lastInspection);
    }
  } else {
    const notice = structured && record?.value_missing ? "This record has a null value." :
      structured && record && !record.can_download ? "The full value is unavailable." : "";
    showInspection(lastInspection, null, notice);
  }
}

// Commit metadata, actions and payload together. The last complete frame stays
// visible during decoding, including its scroll position and search matches.
function showInspection({record, mode, deferred = false}, content, notice, format) {
  inspection = undefined;
  $("inspector").removeAttribute("aria-busy");
  const download = $("download-payload");
  download.hidden = !record?.can_download;
  if (!download.hidden) download.href = "./payload?" + new URLSearchParams(payloadQuery(record));
  else download.removeAttribute("href");
  // The requested decoder may fail or the original record may have expired.
  // Keep the buffered preview searchable and copyable in either case.
  const hasValue = !!record && !record.value_missing;
  const structured = !!content || (!hasValue && mode !== "auto" && mode !== "raw");
  const view = mode === "raw" ? record?.raw || record?.value : record?.value;
  const encoding = {json: "JSON", tree: "JSON", xml: "XML", "xml-tree": "XML", proto: "Protobuf", "proto-tree": "Protobuf",
    csv: "CSV", pivot: "CSV", text: "text", base64: "base64"}[format];
  drawRecordMetadata(record, content && encoding ? {encoding} : view);
  const expandable = content?.matches("details");
  const focused = payloadPane().contains(document.activeElement) || (!expandable && $("tree-actions").contains(document.activeElement));
  $("payload").hidden = structured;
  $("payload").textContent = !structured && view && !record.value_missing ? view.text : "";
  $("payload").classList.toggle("json", !structured && mode !== "raw" && view?.encoding === "json");
  const container = $("structured-payload");
  container.hidden = !structured;
  if (content) container.replaceChildren(content);
  else container.replaceChildren();
  treeRow = null;
  $("tree-actions").hidden = !expandable;
  $("toggle-tree-wrap").hidden = !content?.matches("details, .tree-leaf");
  $("field-hint").hidden = !container.querySelector("button.tree-leaf");
  $("field-tree-hint").hidden = mode !== "proto" || !content || !fieldFormats.size;
  const pane = payloadPane();
  pane.scrollTo(0, 0);
  if (focused) pane.focus({preventScroll: true});
  const preview = !structured && hasValue;
  const partial = preview && view.truncated;
  $("payload-preview").hidden = !partial;
  $("open-full-value").hidden = true;
  if (partial) {
    const restriction = loadRestriction(record, mode);
    $("preview-size").textContent = previewSize(record);
    $("open-full-value").hidden = !!restriction;
    $("open-full-value").disabled = false;
    notice ||= restriction;
  }
  $("payload-search").placeholder = partial ? "Find in preview" : "Find in payload";
  $("copy").textContent = copyViewLabel();
  inspectStatus(preview && notice ? "Showing preview · " + notice : notice || "");
  if (!$("comparison").open) refreshPayloadColors();
  // A deferred decoder hasn't built the requested view. In particular, "."
  // must never copy a hidden, truncated preview in its place.
  $("copy").disabled = $("find-payload").disabled = !hasValue || deferred;
  refreshPayloadSearch();
}

function inspectStatus(text) {
  $("inspection-state").textContent = text;
  $("inspection-state").hidden = !text;
}

function copyViewLabel() {
  return $("payload-preview").hidden ? "Copy view" : "Copy preview";
}

function loadFullMessage() {
  if (inspection || !inspectorVisible() || $("open-full-value").hidden) return;
  // Freeze the visible row before a queued follow update can advance it.
  $("follow-records").checked = false;
  flushRecordDraw();
  if (inspection || $("open-full-value").hidden) return;
  if (document.activeElement === $("open-full-value")) payloadPane().focus({preventScroll: true});
  inspectRecord(lastInspection);
}

async function inspectRecord(options) {
  clearTimeout(autoloadTimer);
  const request = new AbortController();
  inspection = request;
  $("inspector").setAttribute("aria-busy", "true");
  $("download-payload").removeAttribute("href");
  $("open-full-value").disabled = true;
  $("toggle-tree-wrap").hidden = true;
  $("copy").disabled = $("find-payload").disabled = true;
  let content, notice, format;
  try {
    const view = await fetchInspection(options, request.signal);
    if (request.signal.aborted) return;
    format = view.format || options.mode;
    if (view.tree) content = treeElement(view.tree, true);
    else if (view.columns) content = csvElement(view);
    else if (view.text) {
      content = document.createElement("pre");
      content.textContent = view.text;
      if (format === "xml") content.className = "xml";
      else if (format === "json" || format === "proto") content.className = "json";
    }
    notice = format === "text" || format === "base64" ? "Showing the complete raw value." :
      view.notice || (content || options.mode === "auto" ? "" : "No structured data to show.");
  } catch (error) {
    if (request.signal.aborted) return;
    notice = error.message;
  }
  flushRecordDraw();
  if (request.signal.aborted) return;
  showInspection(options, content, notice, format);
  const latest = records.get(selectedRecord);
  if (latest !== options.record) drawInspector(latest);
}

function treeElement(node, root = false) {
  if (node.format) {
    const row = document.createElement("button");
    row.type = "button";
    row.className = "tree-leaf json-bytes";
    row.title = "Format field";
    row.setAttribute("aria-haspopup", "dialog");
    row.textContent = displayedFormat(node.format).text;
    byteFields.set(row, node.format);
    row.onclick = openFieldDialog;
    return row;
  }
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

// The server supplies compatible representations. Only the chosen IDs are
// saved. A WeakMap keeps payloads tied to the lifetime of their tree rows.
const byteFields = new WeakMap();
const fieldSessions = new Map();
let fieldFormatKey;
let fieldFormats = new Map();

function savedFieldFormats(scope) {
  return new Map(JSON.parse(localStorage.getItem(scope)));
}

function loadFieldFormats(key, formats) {
  $("field-dialog").close();
  fieldFormatKey = "katui-field-formats:" + JSON.stringify([hostedSession?.scope, ...key]);
  fieldFormats = new Map(Object.entries(formats || {}));
  if (!sharedInspectors()) {
    try { fieldFormats = savedFieldFormats(fieldFormatKey); } catch {}
  }
  // Re-read saved settings when returning to a topic, then overlay tab-only edits.
  for (const [name, id] of fieldSessions.get(fieldFormatKey)?.overrides || []) {
    if (id) fieldFormats.set(name, id);
    else fieldFormats.delete(name);
  }
}

function displayedFormat({key, suggested, options}) {
  const id = fieldFormats.get(key) || (suggested && fieldFormats.get("@" + suggested));
  return options.find(option => option.id === id) || options.find(option => option.id === "base64");
}

function setFieldFormat(formats, {key, suggested}, id, matching) {
  const group = "@" + suggested;
  if (matching) {
    if (id === "base64") formats.delete(group);
    else {
      formats.delete(key);
      formats.set(group, id);
    }
  } else if (id === "base64" && !formats.has(group)) {
    formats.delete(key);
  } else {
    formats.set(key, id);
  }
}

function applyFieldFormat(field, id, matching = false) {
  const remember = $("field-remember").checked;
  setFieldFormat(fieldFormats, field, id, matching);
  const overrides = fieldSessions.get(fieldFormatKey)?.overrides ?? new Map();
  const track = name => {
    if (remember) overrides.delete(name);
    else overrides.set(name, fieldFormats.get(name));
  };
  if (matching) track("@" + field.suggested);
  if (!matching || id !== "base64") track(field.key);
  if (remember && !overrides.size) fieldSessions.delete(fieldFormatKey);
  else fieldSessions.set(fieldFormatKey, {overrides, remember});
  $("field-dialog").close();
  // Preserve open branches, keyboard focus and scroll position.
  for (const row of $("structured-payload").querySelectorAll("button.tree-leaf")) {
    const label = displayedFormat(byteFields.get(row)).text;
    if (label !== row.textContent) row.textContent = label;
  }
  refreshPayloadSearch();
  if (!remember) return;
  if (sharedInspectors()) {
    saveInspector("field", {key: field.key, suggested: field.suggested, id, matching});
    return;
  }
  try {
    // Save only this choice. Other fields can have temporary overrides.
    const saved = savedFieldFormats(fieldFormatKey);
    setFieldFormat(saved, field, id, matching);
    if (saved.size) localStorage.setItem(fieldFormatKey, JSON.stringify([...saved]));
    else localStorage.removeItem(fieldFormatKey);
  } catch {
    inspectStatus("Applied for this tab only. Browser storage is unavailable.");
  }
}

function openFieldDialog(event) {
  const row = event.currentTarget;
  const selection = window.getSelection();
  if (event.detail && !selection.isCollapsed && selection.containsNode(row, true)) return;
  // A live reader can already be decoding the next record when a row is clicked.
  if ($("follow-records").checked) {
    $("follow-records").checked = false;
    selectedRecord = recordKey(inspectorRecord);
    scheduleDraw();
  }
  const field = byteFields.get(row);
  const dialog = $("field-dialog");
  const current = displayedFormat(field);
  const original = field.options.find(option => option.id === "base64");
  const suggested = field.options.find(option => option.id === field.suggested);
  $("field-title").textContent = "Format field · " + field.name;
  $("field-scope").textContent = field.key + " · " + topic;
  const remember = $("field-remember");
  remember.checked = fieldSessions.get(fieldFormatKey)?.remember ?? true;
  remember.onchange = () => {
    const note = $("field-storage-note");
    note.textContent = !remember.checked
      ? "Your next choice applies to this tab only. Saved formats stay unchanged."
      : sharedInspectors() ? "Your next choice will be shared with the Katui terminal."
      : "Your next choice will be saved in this browser.";
    if (remember.checked && !activeSchemaSaved) note.textContent += " To reopen this schema automatically, also select Remember for this topic in Schema.";
  };
  remember.onchange();
  const status = $("field-status");
  status.textContent = "";
  let preview = current;
  const choices = field.options.map(option => {
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.format = option.id;
    button.tabIndex = option === current ? 0 : -1;
    if (option === current) button.setAttribute("aria-current", "true");
    const text = option.value.length > 120 ? option.value.slice(0, 120) + "…" : option.value;
    button.append(span(option.label), span(option.id === "utf8" ? JSON.stringify(text) : text, "ellipsis"));
    if (option === suggested) button.append(span("Suggested", "badge"));
    button.onfocus = () => {
      preview = option;
      if (button.tabIndex !== 0) focusRow(button, choices);
    };
    button.onclick = () => applyFieldFormat(field, option.id);
    return button;
  });
  $("field-choices").replaceChildren(...choices);
  const matching = $("field-matching");
  matching.hidden = !suggested;
  if (suggested) {
    const reset = fieldFormats.has("@" + field.suggested);
    const name = suggested.id.toUpperCase();
    matching.firstElementChild.textContent = reset ? "Stop matching " + name + " fields" : "Use " + name + " for matching fields";
    matching.onclick = () => applyFieldFormat(field, reset ? "base64" : field.suggested, true);
  }
  async function copy(option) {
    if (!option.value) {
      status.textContent = "This field is empty.";
      return;
    }
    try {
      await navigator.clipboard.writeText(option.value);
      status.textContent = "Copied " + option.label;
    } catch {
      status.textContent = "Clipboard unavailable. Check browser permissions.";
    }
  }
  $("field-base64").onclick = () => copy(original);
  $("field-copy").onclick = () => copy(preview);
  dialog.onkeydown = event => {
    if (event.isComposing || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
    const tui = $("tui-shortcuts").checked;
    if (Object.hasOwn(rowMovement, event.key) && (tui || !/^[jk]$/.test(event.key))) {
      event.preventDefault();
      const next = field.options.indexOf(preview) + rowMovement[event.key];
      focusRow(choices[Math.max(0, Math.min(choices.length - 1, next))], choices);
    } else if (tui) {
      const action = {s: remember, a: matching, g: $("field-base64"), ".": $("field-copy")}[event.key];
      if (!action || action.hidden) return;
      event.preventDefault();
      if (!event.repeat) action.click();
    }
  };
  dialog.onclose = () => {
    if (dialog.open) return;
    $("field-choices").replaceChildren();
    dialog.onkeydown = dialog.onclose = null;
    remember.onchange = null;
    matching.onclick = $("field-base64").onclick = $("field-copy").onclick = null;
  };
  dialog.showModal();
  choices[field.options.indexOf(current)].focus();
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

function comparisonPreview(record, mode, notice) {
  const preview = mode === "raw" ? record.raw || record.value : record.value;
  const restriction = preview.truncated && loadRestriction(record, mode);
  const reason = notice || restriction;
  return {text: record.value_missing ? "Null value" : preview.text, format: preview.encoding,
    loadable: preview.truncated && !restriction,
    notice: reason ? "Showing preview · " + reason : preview.truncated ? previewSize(record) : ""};
}

async function decodeComparisonRecord(record, options, signal, load) {
  const mode = options.mode;
  if (!shouldInspect(record, options, load)) return comparisonPreview(record, mode);
  try {
    const view = await fetchInspection({...options, record}, signal);
    if (view.columns) {
      return {text: [view.columns, ...(view.rows || [])].map(row => row.join("\t")).join("\n"), notice: view.notice};
    }
    if (!view.text) return comparisonPreview(record, mode, view.notice);
    return {text: view.text, notice: view.notice, format: view.format === "proto" ? "json" : view.format};
  } catch (error) {
    return comparisonPreview(record, mode, error.message);
  }
}

// Compare trees as formatted text. Resolve Auto and type hints independently
// for each record. Retain just the last pair for paging and metadata toggles.
function showComparison(rows) {
  if (!rows.length) return;
  const dialog = $("comparison");
  const mode = $("payload-view").value;
  const compareMode = {auto: "auto-compare", proto: "proto-compare", "proto-tree": "proto-compare",
    tree: "json", "xml-tree": "xml"}[mode] || mode;
  const options = inspectionOptions(compareMode);
  options.autoload = $("autoload-large").checked;
  if (options.schema_id) options.field_formats = Object.fromEntries(fieldFormats);
  let decoded = new Map();
  let pending;
  const pin = $("compare-pin");
  pin.hidden = $("compare-prev").hidden = $("compare-next").hidden = rows.length <= 2;
  let right = 1;
  let pinned = null;
  const displayed = {};
  const stale = () => options.reader !== readerID || options.schemaVersion !== schemaVersion;
  let metadata = false;
  function neighbor(step) {
    let candidate = right + step;
    if (candidate === pinned) candidate += step;
    return candidate >= (pinned === null ? 1 : 0) && candidate < rows.length ? candidate : null;
  }
  async function draw(load) {
    pending?.abort();
    $("compare-values").setAttribute("aria-pressed", String(!metadata));
    $("compare-metadata").setAttribute("aria-pressed", String(metadata));
    const focused = document.activeElement;
    $("compare-prev").disabled = neighbor(-1) === null;
    $("compare-next").disabled = neighbor(1) === null;
    pin.setAttribute("aria-pressed", String(pinned !== null));
    pin.disabled = pin.hidden || !metadata;
    for (const side of ["left", "right"]) $("compare-" + side + "-load").disabled = true;
    // Disabling a focused button can send the next key outside the dialog.
    if (focused?.disabled) dialog.focus({preventScroll: true});
    const left = pinned ?? right - 1;
    const pair = [rows[left], rows[right]].filter(Boolean);
    if (!metadata) {
      const request = new AbortController();
      pending = request;
      dialog.setAttribute("aria-busy", "true");
      const views = await Promise.all(pair.map(row => {
        if (stale()) return;
        if (row !== load && decoded.has(row)) return decoded.get(row);
        return decodeComparisonRecord(row, options, request.signal, row === load);
      }));
      if (request.signal.aborted || !dialog.open || dialog.onclose !== close) return;
      if (stale()) views.fill({text: "The reader or schema changed. Reopen the comparison."});
      decoded = new Map(pair.map((row, i) => [row, views[i]]));
    }
    dialog.removeAttribute("aria-busy");
    pin.disabled = pin.hidden;
    $("compare-position").textContent = rows.length > 2 ?
      (left + 1) + (pinned === null ? "–" : " vs ") + (right + 1) + " of " + rows.length : "";
    for (const [side, row] of [["left", pair[0]], ["right", pair[1]]]) {
      const pre = $("compare-" + side);
      const button = $("compare-" + side + "-load");
      button.hidden = true;
      pre.parentElement.hidden = !row;
      if (!row) continue;
      const view = metadata ? {text: previewMetadata(row)} : decoded.get(row);
      button.hidden = !view.loadable;
      button.disabled = button.hidden;
      button.onclick = () => draw(row);
      const fixed = side === "left" && pinned !== null;
      $("compare-" + side + "-title").textContent = [fixed && "Pinned", describeRecord(row), view.notice].filter(Boolean).join(" · ");
      // Leave the other pane's scroll position and text selection intact.
      if (displayed[side] === view) continue;
      displayed[side] = view;
      pre.classList.toggle("json", view.format === "json");
      pre.classList.toggle("xml", view.format === "xml");
      pre.textContent = view.text;
      pre.scrollTo(0, 0);
    }
    refreshPayloadColors();
  }
  const commands = {"1": "compare-values", "2": "compare-metadata", f: "compare-pin", v: "compare-left-load", V: "compare-right-load",
    ArrowLeft: "compare-prev", ArrowRight: "compare-next"};
  $("compare-values").onclick = () => { metadata = false; draw(); };
  $("compare-metadata").onclick = () => { metadata = true; draw(); };
  pin.onclick = () => {
    pinned = pinned === null ? right - 1 : null;
    if (pinned === null) right = Math.max(1, right);
    draw();
  };
  $("compare-prev").onclick = () => { right = neighbor(-1); draw(); };
  $("compare-next").onclick = () => { right = neighbor(1); draw(); };
  dialog.onkeydown = event => {
    if (!$("tui-shortcuts").checked || event.isComposing || event.ctrlKey || event.metaKey || event.altKey || (event.shiftKey && event.key !== "V")) return;
    if (!Object.hasOwn(commands, event.key)) return;
    event.preventDefault();
    const button = $(commands[event.key]);
    if (button.hidden || (event.repeat && !event.key.startsWith("Arrow"))) return;
    button.click();
  };
  function close() {
    if (dialog.open) return;
    pending?.abort();
    dialog.removeAttribute("aria-busy");
    dialog.onkeydown = dialog.onclose = null;
    for (const id of Object.values(commands)) $(id).onclick = null;
    for (const pre of dialog.querySelectorAll("pre")) pre.replaceChildren();
    if (lastInspection?.deferred) drawInspector(records.get(selectedRecord));
    refreshPayloadColors();
  }
  dialog.onclose = close;
  $("compare-position").textContent = "";
  for (const side of ["left", "right"]) $("compare-" + side).parentElement.hidden = true;
  dialog.showModal();
  draw();
}

function payloadPane() {
  return $("payload").hidden ? $("structured-payload") : $("payload");
}

// Keep the selected row when focus moves to the toolbar or command palette.
let treeRow;
const treeCommands = [];

function selectTreeRow(row) {
  if (treeRow === row) return;
  treeRow?.removeAttribute("data-current");
  treeRow = row;
  row?.setAttribute("data-current", "");
}

function setTreeOpen(scope, expand) {
  if ($("tree-actions").hidden) return;
  const root = $("structured-payload").firstElementChild;
  const row = treeRow || root.firstElementChild;
  const branch = scope === "All" ? root : row.closest("details");
  const childrenOnly = scope === "Children";
  branch.open = childrenOnly || expand;
  for (const child of branch.querySelectorAll(childrenOnly ? ":scope > details" : "details")) {
    if (child.open !== expand) child.open = expand;
  }
  const visible = branch.open ? row : branch.firstElementChild;
  visible.focus({preventScroll: true});
  const match = matchedRanges[matchIndex];
  if (visible.contains(match?.startContainer)) revealPayloadMatch(match);
  else visible.scrollIntoView({block: "nearest", inline: "nearest"});
}

function initTreeActions() {
  const pane = $("structured-payload");
  const select = event => selectTreeRow(event.target.closest("summary, .tree-leaf"));
  pane.addEventListener("focusin", select);
  pane.addEventListener("click", select);
  for (const [scope, open, close] of [["Children", "o", "O"], ["Subtree", "r", "R"], ["All", "+", "-"]]) {
    const group = span(scope);
    for (const key of [open, close]) {
      const expand = key === open;
      const label = (expand ? "Expand " : "Collapse ") + scope.toLowerCase();
      const button = document.createElement("button");
      button.type = "button";
      button.title = label;
      button.setAttribute("aria-label", label);
      button.setAttribute("aria-keyshortcuts", key === "+" ? "Plus" : key === key.toLowerCase() ? key : "Shift+" + open);
      button.textContent = expand ? "+" : "−";
      if (scope !== "All") {
        const hint = document.createElement("kbd");
        hint.className = "tui-hint";
        hint.textContent = key;
        button.append(" ", hint);
      }
      button.onclick = () => setTreeOpen(scope, expand);
      treeCommands.push(action(key, label, button.onclick));
      group.append(button);
    }
    $("tree-actions").append(group);
  }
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
  const row = range.startContainer.parentElement.closest("summary, .tree-leaf");
  selectTreeRow(row);
  if (payloadPane().contains(document.activeElement)) row?.focus({preventScroll: true});
  revealPayloadMatch(range);
  $("payload-search-result").textContent = (matchIndex + 1) + " / " + matchedRanges.length;
}

function revealPayloadMatch(range) {
  const pane = payloadPane();
  const bounds = pane.getBoundingClientRect();
  const match = range.getBoundingClientRect();
  if (match.top < bounds.top || match.bottom > bounds.top + pane.clientHeight) pane.scrollTop += match.top - bounds.top - 16;
  if (match.left < bounds.left || match.right > bounds.left + pane.clientWidth) pane.scrollLeft += match.left - bounds.left - 16;
}

async function fetchRawValue(record, signal, reader = readerID) {
  const response = await fetch("./payload?" + new URLSearchParams(payloadQuery(record, reader)), {signal});
  if (!response.ok) throw new Error((await response.text()).trim() || "The full value is unavailable.");
  const bytes = new Uint8Array(await response.arrayBuffer());
  if (bytes.length !== record.value_bytes) throw new Error("The full value could not be read.");
  try {
    return {format: "text", text: new TextDecoder("utf-8", {fatal: true, ignoreBOM: true}).decode(bytes)};
  } catch {
    // Use whole triples to avoid padding between Base64 chunks.
    const chunks = [];
    const step = 3 * 8192;
    for (let i = 0; i < bytes.length; i += step) chunks.push(btoa(String.fromCharCode(...bytes.subarray(i, i + step))));
    return {format: "base64", text: chunks.join("")};
  }
}

async function copyRawPayload() {
  flushRecordDraw();
  if (inspection) return;
  const record = records.get(selectedRecord);
  if (!record || record.value_missing) return;
  try {
    let raw = record.raw || record.value;
    if (raw.truncated) {
      if (!record.can_download) throw new Error("Only the preview is available. Use Copy view to copy it.");
      if (record.value_bytes > maxRawBytes) throw new Error("Download the full value to copy it.");
      raw = await fetchRawValue(record);
    }
    if (raw.encoding === "base64" || raw.format === "base64") {
      throw new Error("Download binary values to keep their original bytes.");
    }
    await navigator.clipboard.writeText(raw.text);
    $("copy").textContent = "Copied raw";
    setTimeout(() => { $("copy").textContent = copyViewLabel(); }, 1800);
  } catch (error) {
    inspectStatus(error.message);
  }
}

function showColors(enabled) {
  document.documentElement.classList.toggle("json-colors", enabled);
  $("toggle-color").setAttribute("aria-pressed", String(enabled));
  refreshPayloadColors();
}

function showTreeWrap(enabled) {
  $("structured-payload").classList.toggle("tree-nowrap", !enabled);
  $("toggle-tree-wrap").setAttribute("aria-pressed", String(enabled));
}

function setCSVOptions({delimiter, header, columns}) {
  csvColumns = columns || [];
  csvDelimiter = delimiter === "Auto" ? "" : delimiter || "";
  const select = $("csv-delimiter");
  const custom = $("csv-custom");
  select.value = csvDelimiter;
  if (select.selectedIndex === -1) select.value = "custom";
  custom.hidden = select.value !== "custom";
  custom.value = custom.hidden ? "" : csvDelimiter;
  custom.setCustomValidity("");
  $("csv-header").checked = !!header;
}

function initCSV() {
  const select = $("csv-delimiter");
  const custom = $("csv-custom");
  function applyDelimiter(value) {
    csvDelimiter = value;
    saveInspector("delimiter", {delimiter: value || "Auto"});
    drawInspector(records.get(selectedRecord));
  }
  select.onchange = () => {
    custom.hidden = select.value !== "custom";
    if (custom.hidden) applyDelimiter(select.value);
    else {
      if (custom.value && custom.validity.valid) applyDelimiter(custom.value);
      custom.focus();
      custom.select();
    }
  };
  custom.oninput = () => custom.setCustomValidity("");
  custom.onkeydown = event => { if (event.key === "Enter") custom.blur(); };
  custom.onchange = () => {
    const value = custom.value;
    if (value !== "\\t" && ([...value].length !== 1 || /["\p{C}]/u.test(value))) {
      custom.setCustomValidity("Enter a single printable separator or \\t.");
      custom.reportValidity();
      return;
    }
    applyDelimiter(value);
  };
  $("csv-header").onchange = () => {
    saveInspector("header", {header: $("csv-header").checked});
    drawInspector(records.get(selectedRecord));
  };
  const dialog = $("csv-columns-dialog");
  const names = $("csv-columns");
  $("csv-columns-open").onclick = () => {
    names.value = csvColumns.join("\n");
    names.setCustomValidity("");
    $("csv-columns-note").textContent = sharedInspectors()
      ? "Apply saves names for this topic in Katui web and terminal. Clear all to reset."
      : "Names apply in this tab. Clear all to reset.";
    dialog.showModal();
  };
  $("csv-columns-cancel").onclick = () => dialog.close();
  names.oninput = () => names.setCustomValidity("");
  $("csv-columns-form").onsubmit = event => {
    event.preventDefault();
    const columns = names.value.split("\n");
    while (columns.at(-1) === "") columns.pop();
    if (columns.length > 64 || columns.some(name => [...name].length > 256)) {
      names.setCustomValidity("Use up to 64 columns with at most 256 characters each.");
      names.reportValidity();
      return;
    }
    csvColumns = columns;
    saveInspector("columns", {columns});
    dialog.close();
    drawInspector(records.get(selectedRecord));
  };
}

function autoloadKey(key) {
  return "katui-autoload-large:" + JSON.stringify([hostedSession?.scope, ...key]);
}

function initPayload() {
  $("autoload-large").onchange = () => {
    const enabled = $("autoload-large").checked;
    if (sharedInspectors()) saveInspector("autoload_large", {autoload_large: enabled});
    else if (schemaKey) {
      try {
        if (enabled) localStorage.setItem(autoloadKey(schemaKey), "on");
        else localStorage.removeItem(autoloadKey(schemaKey));
      } catch { inspectorNotice("Could not remember autoload for this topic in this browser."); }
    }
    drawInspector(records.get(selectedRecord));
  };
  $("open-full-value").onclick = loadFullMessage;
  $("download-payload").onclick = flushRecordDraw;
  initCSV();
  initTreeActions();
  let enabled = true;
  try { enabled = localStorage.getItem("katui-json-colors") !== "off"; } catch {}
  showColors(enabled);
  $("toggle-color").onclick = () => {
    const enabled = !document.documentElement.classList.contains("json-colors");
    showColors(enabled);
    if (sharedInspectors()) return saveInspector("colors", {json_colors_off: !enabled});
    try { localStorage.setItem("katui-json-colors", enabled ? "on" : "off"); } catch {}
  };
  const wrap = $("toggle-tree-wrap");
  try { showTreeWrap(localStorage.getItem("katui-tree-wrap") !== "off"); } catch {}
  wrap.onmousedown = event => {
    if ($("structured-payload").contains(document.activeElement)) event.preventDefault();
  };
  wrap.onclick = () => {
    const enabled = wrap.getAttribute("aria-pressed") !== "true";
    showTreeWrap(enabled);
    const match = matchedRanges[matchIndex];
    const row = document.activeElement.closest("#structured-payload :is(summary, .tree-leaf)");
    if (row && !row.contains(match?.startContainer)) row.scrollIntoView({block: "nearest", inline: "nearest"});
    else if (match?.getClientRects().length) revealPayloadMatch(match);
    if (sharedInspectors()) return saveInspector("tree_wrap", {tree_wrap: enabled});
    try { localStorage.setItem("katui-tree-wrap", enabled ? "on" : "off"); } catch {}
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
        pane.focus({preventScroll: true});
        movePayloadMatch(0); // Reopen the path if this match was collapsed.
      } else {
        movePayloadMatch(event.shiftKey ? -1 : 1);
      }
    } else if (event.key === "Escape") {
      event.preventDefault();
      closePayloadSearch();
    }
  };
  $("compare-record").onclick = () => {
    flushRecordDraw();
    showComparison([...checkedRecords].map(id => records.get(id)).filter(Boolean));
  };
}
