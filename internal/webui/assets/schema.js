"use strict";

let schemaVersion = 0;
let schemaRequest;

function openSchema() {
  const dialog = $("schema-dialog");
  if (!dialog.open) {
    $("schema-error").hidden = true;
    dialog.showModal();
  }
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

function fillSchemaSelect(select, options) {
  const previous = select.value;
  const rows = document.createDocumentFragment();
  for (const [value, label] of options) rows.append(new Option(label, value));
  select.replaceChildren(rows);
  if (options.some(([value]) => value === previous)) select.value = previous;
}

function schemaOptionsChanged() {
  const roots = [...namedSchemaFiles().keys()].sort();
  fillSchemaSelect($("schema-root"), roots.map(name => [name, name]));
  $("schema-root-label").hidden = !roots.length || !!$("schema-source").value.trim();
  updateDialogHints($("schema-dialog"));
}

function setSchemaTypes(types) {
  fillSchemaSelect($("proto-fallback"), types.map(name => [name, name]));
  fillSchemaSelect($("proto-override"), [["", "Auto"], ...types.map(name => [name, name])]);
  // Losing a schema must never silently turn a Protobuf draft into a text record.
  const encoding = $("produce-type");
  const previous = encoding.value;
  fillSchemaSelect(encoding, [["", "Text"], ...types.map(name => [name, "Protobuf · " + name])]);
  if (previous && !types.includes(previous)) {
    const missing = new Option("Unavailable · " + previous, previous);
    missing.disabled = true;
    encoding.add(missing);
    encoding.value = previous;
  }
  updateProduceEncoding();
  schemaVersion++;
  $("schema-state").textContent = "Loaded " + types.length + (types.length === 1 ? " message type." : " message types.");
  drawPayloadOptions(records.get(selectedRecord));
}

function resetStreamSchema() {
  schemaRequest?.abort();
  schemaRequest = undefined;
  $("schema-load").disabled = false;
  if ($("proto-override").options.length <= 1) return;
  setSchemaTypes([]);
  $("schema-state").textContent = "The connection changed. Load the schema again.";
}

function initSchema() {
  $("inspect-schema").onclick = openSchema;
  $("produce-schema").onclick = openSchema;
  $("schema-close").onclick = () => { if (!schemaRequest) $("schema-dialog").close(); };
  $("schema-dialog").oncancel = event => { if (schemaRequest) event.preventDefault(); };
  $("schema-files").onchange = schemaOptionsChanged;
  $("schema-folder").onchange = schemaOptionsChanged;
  $("schema-source").oninput = schemaOptionsChanged;
  for (const id of ["proto-fallback", "proto-override", "proto-framing"]) {
    $(id).onchange = () => drawPayloadOptions(records.get(selectedRecord));
  }
  $("schema-form").onsubmit = async event => {
    event.preventDefault();
    if (schemaRequest) return;
    const error = $("schema-error");
    error.hidden = true;
    const source = $("schema-source").value;
    const files = namedSchemaFiles();
    let root = $("schema-root").value;
    if (source.trim()) {
      root = "message.proto";
      files.set(root, new File([source], root));
    }
    if (!files.has(root) || files.size > 64 || [...files.values()].reduce((sum, file) => sum + file.size, 0) > 8 * 1024 * 1024) {
      error.textContent = "Choose a root and up to 64 files totaling at most 8 MiB.";
      error.hidden = false;
      return;
    }
    const data = new FormData();
    data.append("root", root);
    for (const [path, file] of files) data.append("file:" + path, file);
    const request = new AbortController();
    schemaRequest = request;
    $("schema-load").disabled = true;
    try {
      const response = await fetch("./schema?" + new URLSearchParams({session}), {
        method: "POST", body: data, signal: request.signal,
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      const schema = await response.json();
      if (schemaRequest === request) setSchemaTypes(schema.types);
    } catch (failure) {
      if (schemaRequest !== request) return;
      error.textContent = failure.message;
      error.hidden = false;
    } finally {
      if (schemaRequest === request) {
        schemaRequest = undefined;
        $("schema-load").disabled = false;
      }
    }
  };
  setSchemaTypes([]);
  $("schema-state").textContent = "";
}
