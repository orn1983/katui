"use strict";

let schemaVersion = 0;
let activeSchema;
let producerSchema;
let schemaCandidate;
let schemaRequest;
let schemaKey;
let schemaRemembered = false;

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
  for (const file of $("schema-files").files) paths.set(file.name, file);
  for (const file of $("schema-folder").files) {
    const path = file.webkitRelativePath.split("/").slice(1).join("/");
    if (/\.(proto|pb|desc|protoset)$/i.test(path)) paths.set(path, file);
  }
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
  if (schema) view.value = settings.view;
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
  schemaRequest?.abort();
  schemaRequest = schemaKey = schemaCandidate = undefined;
  schemaRemembered = false;
  setInspectorSchema();
  setProducerTypes();
  if ($("schema-dialog").open) $("schema-dialog").close();
}

// The server owns compiled schemas only for the current event stream. Re-load
// the saved copy on topic entry or reconnect, ignoring superseded lookups.
async function restoreTopicSchema() {
  if (!topic || !overview.connection || stream?.readyState !== EventSource.OPEN) return;
  const key = [overview.connection, topic];
  if (schemaKey && schemaKey[0] === key[0] && schemaKey[1] === key[1]) return;
  schemaRequest?.abort();
  // A schema chosen in an empty Messages workspace belongs to the first topic.
  if (schemaKey) setInspectorSchema();
  schemaKey = key;
  schemaRemembered = false;
  $("schema-notice").hidden = true;
  const request = new AbortController();
  schemaRequest = request;
  try {
    const saved = await schemaPreference(key, "get");
    if (!saved || request.signal.aborted) return;
    schemaRemembered = true;
    const schema = await uploadSchema(saved, request.signal, false);
    if (!request.signal.aborted) setInspectorSchema(schema, saved);
  } catch (error) {
    if (request.signal.aborted) return;
    $("schema-notice").textContent = schemaRemembered
      ? "Could not reload the saved schema. Open Protobuf schema to replace or forget it. " + error.message
      : "Browser storage is unavailable. Protobuf settings will only last for this tab.";
    $("schema-notice").hidden = false;
  } finally {
    if (schemaRequest === request) {
      schemaRequest = undefined;
      if ($("schema-dialog").open) showSchemaCandidate(currentDialogSchema());
    }
  }
}

function currentDialogSchema() {
  return $("produce-dialog").open ? producerSchema || activeSchema : activeSchema;
}

function showSchemaCandidate(schema) {
  schemaCandidate = schema;
  const producer = $("produce-dialog").open;
  const selected = $(producer ? "produce-type" : "proto-fallback").value;
  fillSchemaSelect($("schema-type"), (schema?.types || []).map(name => [name, name]), selected);
  $("schema-title").textContent = producer ? "Produce · Protobuf schema" : "Inspect · Protobuf schema";
  $("schema-type-label").textContent = producer ? "Message type" : "Fallback type";
  $("schema-framing").value = $("proto-framing").value;
  $("schema-framing-label").hidden = $("schema-auto").hidden = producer;
  $("schema-storage").hidden = producer || !schemaKey;
  $("schema-remember").checked = schemaRemembered;
  $("schema-storage-note").textContent = "Save a copy of the uploaded files in this browser and reload them for " + topic + " on " + (schemaKey?.[0] || "") + ".";
  $("schema-forget").hidden = producer || !schemaRemembered;
  $("schema-options").hidden = !schema;
  $("schema-state").textContent = schema
    ? "Loaded " + schema.types.length + (schema.types.length === 1 ? " message type" : " message types") + " from " + schema.root + "."
    : "Choose a file or paste a schema, then load it to select a message type.";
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
  $("schema-form").reset();
  $("schema-root-label").hidden = $("schema-error").hidden = true;
  showSchemaCandidate(currentDialogSchema());
  dialog.showModal();
}

function schemaOptionsChanged() {
  const roots = [...namedSchemaFiles().keys()].sort();
  fillSchemaSelect($("schema-root"), roots.map(name => [name, name]));
  $("schema-root-label").hidden = !roots.length || !!$("schema-source").value.trim();
  $("schema-error").hidden = true;
  showSchemaCandidate(undefined);
}

async function runSchemaAction(action) {
  if (schemaRequest) return;
  const request = new AbortController();
  schemaRequest = request;
  setSchemaBusy(true);
  $("schema-error").hidden = true;
  try {
    await action(request.signal);
  } catch (error) {
    if (request.signal.aborted) return;
    $("schema-error").textContent = error.message;
    $("schema-error").hidden = false;
  } finally {
    if (schemaRequest === request) {
      schemaRequest = undefined;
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
  for (const [path, file] of files) files.set(path, new Blob([await file.arrayBuffer()]));
  const schema = await uploadSchema({root, files}, signal, true);
  if (signal.aborted) return;
  showSchemaCandidate(schema);
}

async function forgetSchema(signal) {
  await schemaPreference(schemaKey, "delete");
  if (signal.aborted) return;
  schemaRemembered = $("schema-remember").checked = false;
  $("schema-forget").hidden = $("schema-notice").hidden = true;
  $("schema-state").textContent = "Removed the saved copy from this browser.";
}

async function applySchema(signal) {
  const producer = $("produce-dialog").open;
  const schema = schemaCandidate;
  const message = $("schema-type").value;
  if (!schema?.types.includes(message)) throw new Error("Load a schema and choose a message type.");
  const response = await fetch("./schema/apply", {method: "POST", signal,
    headers: {"Content-Type": "application/json"}, body: JSON.stringify({session, id: schema.id, producer})});
  if (!response.ok) throw new Error((await response.text()).trim());
  if (signal.aborted) return;
  if (producer) {
    setProducerTypes(schema, message);
  } else {
    const view = $("payload-view").value === "proto-tree" ? "proto-tree" : "proto";
    const settings = {fallback: message, framing: $("schema-framing").value, view};
    setInspectorSchema(schema, settings);
    $("schema-notice").hidden = true;
    if (schemaKey && $("schema-remember").checked) {
      try {
        await schemaPreference(schemaKey, "put", {...settings, root: schema.root, files: schema.files});
        if (signal.aborted) return;
        schemaRemembered = true;
      } catch {
        throw new Error("Applied for this tab, but the browser could not save the schema. Check storage permissions or space.");
      }
    } else if (schemaRemembered) await forgetSchema(signal);
  }
  if (!signal.aborted) $("schema-dialog").close();
}

function initSchema() {
  $("inspect-schema").onclick = openSchema;
  $("produce-schema").onclick = openSchema;
  $("schema-close").onclick = () => { if (!schemaRequest) $("schema-dialog").close(); };
  $("schema-dialog").oncancel = event => { if (schemaRequest) event.preventDefault(); };
  $("schema-dialog").onclose = () => {
    if ($("schema-dialog").open) return;
    schemaCandidate = undefined;
    $("schema-form").reset();
  };
  $("schema-files").onchange = () => {
    if ($("schema-files").files.length) $("schema-source").value = "";
    schemaOptionsChanged();
  };
  $("schema-folder").onchange = $("schema-root").onchange = schemaOptionsChanged;
  $("schema-source").oninput = schemaOptionsChanged;
  for (const id of ["proto-fallback", "proto-override", "proto-framing"]) {
    $(id).onchange = () => drawInspector(records.get(selectedRecord));
  }
  $("schema-form").onsubmit = async event => {
    event.preventDefault();
    await runSchemaAction(loadSchemaCandidate);
    if (schemaCandidate && $("schema-error").hidden) $("schema-type").focus();
  };
  $("schema-apply").onclick = () => runSchemaAction(applySchema);
  $("schema-forget").onclick = () => runSchemaAction(forgetSchema);
  setProducerTypes();
  fillSchemaSelect($("proto-override"), [["", "Auto"]]);
}
