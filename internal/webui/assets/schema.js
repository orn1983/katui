"use strict";

let schemaVersion = 0;
let activeSchema;
let producerSchema;
let schemaCandidate;
let schemaRequest;
let schemaPreview;
let schemaPreviewTimer;
let schemaPreferredType;
let schemaKey;
let schemaRemembered = false;
let activeSchemaSaved = false;
let inspectorQueue = Promise.resolve();
const schemaFileName = /\.(proto|pb|desc|protoset)$/i;

function sharedInspectors() {
  return !hostedSession && overview.shared_inspectors === true;
}

// Bind writes to the topic at the time of the edit. Reading a new topic waits
// for preceding writes, including if the user quickly switches away and back.
function inspectorRequest(action, changes = {}, signal) {
  const body = JSON.stringify({session, topic, action, ...changes});
  const result = inspectorQueue.then(async () => {
    signal?.throwIfAborted();
    const response = await fetch("./inspector", {method: "POST", signal,
      headers: {"Content-Type": "application/json"}, body});
    if (!response.ok) throw new Error((await response.text()).trim());
    return response.json();
  });
  inspectorQueue = result.catch(() => {});
  return result;
}

function inspectorNotice(text) {
  $("schema-notice").textContent = text;
  $("schema-notice").hidden = !text;
}

function saveInspector(action, changes) {
  if (!sharedInspectors() || (!schemaKey && action !== "colors" && action !== "tree_wrap")) return;
  const key = schemaKey;
  inspectorRequest(action, changes).catch(error => {
    if (schemaKey === key) inspectorNotice("Could not save inspector settings. " + error.message);
  });
}

function protoView(value) {
  return value === "auto" || value === "proto" ? value : "proto-tree";
}

function currentSchemaSettings() {
  return {schema_id: activeSchema.id, fallback: $("proto-fallback").value,
    framing: $("proto-framing").value, mode: $("payload-view").value};
}

function setInspectorBusy(busy) {
  for (const id of ["payload-view", "toggle-color", "toggle-tree-wrap", "autoload-large", "csv-delimiter", "csv-custom", "csv-header", "csv-columns-open",
                    "proto-fallback", "proto-override", "proto-framing"]) {
    $(id).disabled = busy;
  }
}

// Store a snapshot of just the selected uploads, never credentials or records.
// IndexedDB can store binary descriptor sets and imported files without base64.
function schemaPreference(key, action, settings) {
  // Identical connection and topic names may belong to different clusters.
  if (hostedSession) key = [hostedSession.scope, ...key];
  return new Promise((resolve, reject) => {
    const open = indexedDB.open("katui", 1);
    open.onupgradeneeded = () => open.result.createObjectStore("protobuf");
    open.onerror = () => reject(open.error);
    open.onsuccess = () => {
      const db = open.result;
      try {
        const tx = db.transaction("protobuf", action === "get" ? "readonly" : "readwrite");
        const store = tx.objectStore("protobuf");
        const request = action === "put" ? store.put(settings, key) : store[action](key);
        tx.oncomplete = () => resolve(request.result);
        tx.onabort = () => reject(tx.error || new Error("Browser storage unavailable."));
      } catch (error) {
        reject(error);
      } finally {
        db.close();
      }
    };
  });
}

function namedSchemaFiles() {
  const paths = new Map();
  for (const file of $("schema-folder").files) {
    const path = file.webkitRelativePath.split("/").slice(1).join("/");
    if (schemaFileName.test(path)) paths.set(path, file);
  }
  // Adding an import directory must never replace an explicitly selected file.
  for (const file of $("schema-files").files) paths.set(file.name, file);
  return paths;
}

function fillSchemaSelect(select, options, previous = select.value) {
  const rows = document.createDocumentFragment();
  for (const [value, label] of options) rows.append(new Option(label, value));
  select.replaceChildren(rows);
  if (options.some(([value]) => value === previous)) select.value = previous;
}

function setProducerTypes(schema, selected = $("produce-type").value) {
  producerSchema = schema;
  const types = schema?.types || [];
  const encoding = $("produce-type");
  fillSchemaSelect(encoding, [["", "Text"], ...types.map(name => [name, "Protobuf · " + name])], selected);
  // Losing a schema must never silently turn a Protobuf draft into a text record.
  if (selected && !types.includes(selected)) {
    const missing = new Option("Unavailable · " + selected, selected);
    missing.disabled = true;
    encoding.add(missing);
    encoding.value = selected;
  }
  updateProduceEncoding();
}

function setInspectorSchema(schema, settings = {}) {
  // Keep a draft bound to its own schema. A topic change must not reinterpret it.
  if (!$("produce-type").value && producerSchema === activeSchema) setProducerTypes(schema);
  activeSchema = schema;
  const types = (schema?.types || []).map(name => [name, name]);
  fillSchemaSelect($("proto-fallback"), types, settings.fallback);
  fillSchemaSelect($("proto-override"), [["", "Auto"], ...types], "");
  $("proto-framing").value = settings.framing || "raw";
  const view = $("payload-view");
  if (settings.mode) view.value = settings.mode;
  else if (schema) view.value = protoView(settings.view);
  else if (view.value.startsWith("proto")) view.value = "auto";
  schemaVersion++;
  drawInspector(records.get(selectedRecord));
  drawShortcutGuide();
}

async function uploadSchema({root, files}, signal, preview) {
  const data = new FormData();
  data.append("root", root);
  for (const [path, file] of files) data.append("file:" + path, file, path.split("/").pop());
  const query = new URLSearchParams({session});
  if (preview) query.set("preview", "1");
  const response = await fetch("./schema?" + query, {method: "POST", body: data, signal});
  if (!response.ok) throw new Error((await response.text()).trim());
  return {...await response.json(), root, files};
}

function resetStreamSchema() {
  cancelSchemaPreview();
  $("field-dialog").close();
  schemaRequest?.abort();
  schemaRequest = schemaKey = schemaCandidate = undefined;
  $("autoload-large").checked = false;
  schemaRemembered = activeSchemaSaved = false;
  setInspectorBusy(false);
  setInspectorSchema();
  setProducerTypes();
  if ($("schema-dialog").open) $("schema-dialog").close();
}

// Migrate earlier browser choices without overwriting settings from the
// terminal. Remove each old copy only after Katui has saved its replacement.
async function migrateInspector(key, prefs, signal) {
  const scope = fieldFormatKey;
  let formats, colors;
  try {
    formats = savedFieldFormats(scope);
    colors = localStorage.getItem("katui-json-colors");
  } catch {}
  if (!prefs.has_preferences && colors === "off") {
    await inspectorRequest("colors", {json_colors_off: true}, signal);
    signal.throwIfAborted();
    prefs.json_colors_off = true;
    localStorage.removeItem("katui-json-colors");
  }
  if (formats?.size) {
    const imported = await inspectorRequest("import", {field_formats: Object.fromEntries(formats)}, signal);
    signal.throwIfAborted();
    prefs.field_formats = imported.field_formats;
    localStorage.removeItem(scope);
  }
  if (prefs.remembered || prefs.skip_schema_import || activeSchema) return;
  const saved = await schemaPreference(key, "get");
  signal.throwIfAborted();
  if (!saved) return;
  const schema = await uploadSchema(saved, signal, false);
  signal.throwIfAborted();
  const fallback = saved.fallback || schema.types[0], framing = saved.framing || "raw";
  prefs.schema = {...schema, fallback, framing};
  prefs.mode ||= protoView(saved.view);
  await inspectorRequest("schema", {schema_id: schema.id, fallback, framing, mode: prefs.mode, migration: true}, signal);
  signal.throwIfAborted();
  prefs.remembered = true;
  await schemaPreference(key, "delete");
}

async function restoreSharedInspector(key, signal) {
  const prefs = await inspectorRequest("get", {}, signal);
  signal.throwIfAborted();
  try {
    await migrateInspector(key, prefs, signal);
  } catch (error) {
    prefs.warning ||= "Could not import previous browser settings. " + error.message;
  }
  signal.throwIfAborted();
  setCSVOptions(prefs);
  showColors(!prefs.json_colors_off);
  showTreeWrap(prefs.tree_wrap ?? true);
  $("autoload-large").checked = !!prefs.autoload_large;
  loadFieldFormats(key, prefs.field_formats);
  schemaRemembered = !!prefs.remembered;
  activeSchemaSaved = schemaRemembered && !!prefs.schema;
  if (prefs.schema || !activeSchema) {
    const mode = prefs.mode || (prefs.schema ? "proto-tree" : "auto");
    setInspectorSchema(prefs.schema, {...prefs.schema, mode});
  } else {
    drawInspector(records.get(selectedRecord));
  }
  if (prefs.warning) inspectorNotice(prefs.warning);
}

// The server owns compiled schemas only for the current event stream. Re-load
// the saved copy on topic entry or reconnect, ignoring superseded lookups.
async function restoreTopicSchema() {
  if (!topic || !overview.connection || stream?.readyState !== EventSource.OPEN) return;
  const key = [overview.connection, topic];
  if (schemaKey && schemaKey[0] === key[0] && schemaKey[1] === key[1]) return;
  cancelSchemaPreview();
  schemaRequest?.abort();
  // A schema chosen in an empty Messages workspace belongs to the first topic.
  $("autoload-large").checked = false;
  if (schemaKey) {
    if (sharedInspectors()) setCSVOptions({});
    setInspectorSchema(undefined, sharedInspectors() ? {mode: "auto"} : {});
  }
  schemaKey = key;
  loadFieldFormats(key);
  schemaRemembered = activeSchemaSaved = false;
  $("schema-notice").hidden = true;
  const request = new AbortController();
  schemaRequest = request;
  try {
    if (sharedInspectors()) {
      setInspectorBusy(true);
      return await restoreSharedInspector(key, request.signal);
    }
    try { $("autoload-large").checked = localStorage.getItem(autoloadKey(key)) === "on"; } catch {}
    const saved = await schemaPreference(key, "get");
    if (!saved || request.signal.aborted) return;
    schemaRemembered = true;
    const schema = await uploadSchema(saved, request.signal, false);
    if (request.signal.aborted) return;
    activeSchemaSaved = true;
    setInspectorSchema(schema, saved);
  } catch (error) {
    if (request.signal.aborted) return;
    inspectorNotice(sharedInspectors() ? "Could not load all inspector settings. " + error.message : schemaRemembered
      ? "Could not reload the saved schema. Open Protobuf schema to replace or forget it. " + error.message
      : "Browser storage is unavailable. Protobuf settings will only last for this tab.");
  } finally {
    if (schemaRequest === request) {
      schemaRequest = undefined;
      setInspectorBusy(false);
      if ($("schema-dialog").open) initSchemaSelection();
    }
  }
}

function updateSchemaStorageNote() {
  const destination = sharedInspectors() ? "Katui web and terminal" : "this browser";
  $("schema-storage-note").textContent = $("schema-remember").checked
    ? "Save the schema and decoding settings for " + topic + " in " + destination + "."
    : "Apply in this tab only." + (schemaRemembered ? " Use Forget to remove the saved schema." : "");
}

function initSchemaSelection() {
  const producer = $("produce-dialog").open;
  schemaPreferredType = $(producer ? "produce-type" : "proto-fallback").value;
  $("schema-title").textContent = producer ? "Produce · Protobuf schema" : "Inspect · Protobuf schema";
  $("schema-type-label").textContent = producer ? "Message type" : "Fallback type";
  $("schema-framing").value = $("proto-framing").value;
  $("schema-framing-label").hidden = $("schema-auto").hidden = producer;
  $("schema-auto").textContent = $("payload-view").value === "auto"
    ? "Auto checks for a matching message type in Kafka headers, then JSON and XML, then the fallback type."
    : "With Type set to Auto, a matching Kafka header selects the message type. The fallback applies when no type matches or headers disagree.";
  $("schema-storage").hidden = producer || !schemaKey;
  $("schema-remember").checked = activeSchemaSaved;
  updateSchemaStorageNote();
  $("schema-forget").hidden = producer || !schemaRemembered;
  showSchemaCandidate(producer ? producerSchema || activeSchema : activeSchema);
}

function showSchemaCandidate(schema) {
  schemaCandidate = schema;
  fillSchemaSelect($("schema-type"), (schema?.types || []).map(name => [name, name]), schemaPreferredType);
  $("schema-options").hidden = !schema;
  $("schema-state").textContent = schema
    ? "Loaded " + schema.types.length + (schema.types.length === 1 ? " message type" : " message types") + " from " + schema.root + "."
    : "Katui automatically uploads selected schemas, pasted text and schema files in the import folder for parsing.";
  setSchemaBusy(!!schemaRequest);
  updateDialogHints($("schema-dialog"));
}

function setSchemaBusy(busy) {
  $("schema-inputs").disabled = $("schema-options").disabled = busy;
  $("schema-close").disabled = busy;
  $("schema-forget").disabled = busy;
  $("schema-apply").disabled = busy || !schemaCandidate;
}

function openSchema() {
  const dialog = $("schema-dialog");
  if (dialog.open) return;
  cancelSchemaPreview();
  $("schema-form").reset();
  $("schema-root").replaceChildren();
  $("schema-root-label").hidden = $("schema-error").hidden = true;
  initSchemaSelection();
  dialog.showModal();
}

function cancelSchemaPreview() {
  clearTimeout(schemaPreviewTimer);
  schemaPreview?.abort();
  schemaPreview = undefined;
}

function schemaOptionsChanged({target}) {
  cancelSchemaPreview();
  const picker = $("schema-files");
  const source = $("schema-source");
  const root = $("schema-root");
  if (target === picker && picker.files.length) source.value = "";
  if (target === picker || target === $("schema-folder")) {
    const roots = [...namedSchemaFiles().keys()].sort();
    const preferred = target === picker ? picker.files[0]?.name : root.value;
    fillSchemaSelect(root, roots.map(name => [name, name]), preferred);
  }
  $("schema-root-label").hidden = !root.length || !!source.value.trim();
  $("schema-error").hidden = true;
  showSchemaCandidate(undefined);
  if (!root.length && !source.value.trim()) return;
  $("schema-state").textContent = "Reading message types…";
  $("schema-forget").disabled = true;
  const load = () => runSchemaAction(loadSchemaCandidate, {preview: true});
  if (target === source) schemaPreviewTimer = setTimeout(load, 300);
  else load();
}

async function runSchemaAction(action, {preview = false} = {}) {
  if (schemaRequest || schemaPreview) return;
  const request = new AbortController();
  // Keep editing and Cancel available while a preview is in flight.
  if (preview) schemaPreview = request;
  else {
    schemaRequest = request;
    setSchemaBusy(true);
  }
  $("schema-error").hidden = true;
  try {
    await action(request.signal);
  } catch (error) {
    if (request.signal.aborted) return;
    if (preview) $("schema-state").textContent = "";
    $("schema-error").textContent = error.message;
    $("schema-error").hidden = false;
  } finally {
    if (!request.signal.aborted) {
      schemaRequest = schemaPreview = undefined;
      setSchemaBusy(false);
    }
  }
}

async function loadSchemaCandidate(signal) {
  const source = $("schema-source").value;
  const files = namedSchemaFiles();
  let root = $("schema-root").value;
  if (source.trim()) {
    root = "message.proto";
    files.set(root, new Blob([source]));
  }
  if (!files.has(root) || files.size > 64 || [...files.values()].reduce((sum, file) => sum + file.size, 0) > 8 * 1024 * 1024) {
    throw new Error("Choose a root and up to 64 files totaling at most 8 MiB.");
  }
  // Detach from file handles so a later save still matches the compiled bytes.
  for (const [path, file] of files) {
    if (!schemaFileName.test(path)) throw new Error("Choose .proto, .pb, .desc or .protoset files.");
    files.set(path, new Blob([await file.arrayBuffer()]));
    signal.throwIfAborted();
  }
  const schema = await uploadSchema({root, files}, signal, true);
  if (signal.aborted) return;
  showSchemaCandidate(schema);
  if (document.activeElement.matches("#schema-files, #schema-folder")) $("schema-type").focus();
}

async function forgetSchema(signal) {
  const key = schemaKey;
  if (sharedInspectors()) {
    await inspectorRequest("forget", {}, signal);
    // Katui now skips legacy imports, even when browser storage is unavailable.
    try { await schemaPreference(key, "delete"); } catch {}
  } else {
    await schemaPreference(key, "delete");
  }
  if (signal.aborted) return;
  schemaRemembered = activeSchemaSaved = $("schema-remember").checked = false;
  updateSchemaStorageNote();
  $("schema-forget").hidden = $("schema-notice").hidden = true;
  $("schema-state").textContent = "Removed the saved schema." + (activeSchema ? " The current tab can still use it." : "");
}

async function applySchema(signal) {
  const producer = $("produce-dialog").open;
  const schema = schemaCandidate;
  const message = $("schema-type").value;
  if (!schema?.types.includes(message)) throw new Error("Choose a schema and a message type.");
  const response = await fetch("./schema/apply", {method: "POST", signal,
    headers: {"Content-Type": "application/json"}, body: JSON.stringify({session, id: schema.id, producer})});
  if (!response.ok) throw new Error((await response.text()).trim());
  if (signal.aborted) return;
  if (producer) {
    setProducerTypes(schema, message);
  } else {
    const view = protoView($("payload-view").value);
    const settings = {fallback: message, framing: $("schema-framing").value, view};
    setInspectorSchema(schema, settings);
    activeSchemaSaved = false;
    $("schema-notice").hidden = true;
    if (schemaKey && $("schema-remember").checked) {
      if (sharedInspectors()) await inspectorRequest("schema", currentSchemaSettings(), signal);
      else await schemaPreference(schemaKey, "put", {...settings, root: schema.root, files: schema.files});
      if (signal.aborted) return;
      schemaRemembered = activeSchemaSaved = true;
    }
  }
  if (!signal.aborted) $("schema-dialog").close();
}

function initSchema() {
  $("schema-remember").onchange = updateSchemaStorageNote;
  $("inspect-schema").onclick = openSchema;
  $("produce-schema").onclick = openSchema;
  $("schema-close").onclick = () => { if (!schemaRequest) $("schema-dialog").close(); };
  $("schema-dialog").oncancel = event => { if (schemaRequest) event.preventDefault(); };
  $("schema-dialog").onclose = () => {
    if ($("schema-dialog").open) return;
    cancelSchemaPreview();
    schemaCandidate = undefined;
    $("schema-form").reset();
  };
  $("schema-files").onchange = $("schema-folder").onchange = $("schema-root").onchange = schemaOptionsChanged;
  $("schema-source").oninput = schemaOptionsChanged;
  $("schema-type").onchange = () => { schemaPreferredType = $("schema-type").value; };
  for (const field of ["fallback", "override", "framing"]) {
    $("proto-" + field).onchange = () => {
      drawInspector(records.get(selectedRecord));
      if (activeSchemaSaved && field !== "override") saveInspector(field, currentSchemaSettings());
    };
  }
  $("schema-apply").onclick = () => runSchemaAction(applySchema);
  $("schema-forget").onclick = () => runSchemaAction(forgetSchema);
  setProducerTypes();
  fillSchemaSelect($("proto-override"), [["", "Auto"]]);
}
