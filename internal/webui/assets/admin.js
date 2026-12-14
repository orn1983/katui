"use strict";

const adminNames = {
  "topic-create": "Create topic", "topic-configure": "Configure topic", "topic-delete": "Delete topic",
  "group-reset": "Reset offsets", "group-rebalance": "Request rebalance", "group-delete": "Delete consumer group",
  "acl-create": "Create ACL", "acl-edit": "Replace ACL", "acl-delete": "Delete ACL",
  "scram-add": "Add credential", "scram-rotate": "Rotate password", "scram-revoke": "Revoke credential",
};
const groupActions = ["group-reset", "group-rebalance", "group-delete"];
const topicActions = ["topic-configure", "topic-delete"];
let canAdmin = false;
let adminBusy = false;
let adminContext;
let adminReceipt;
let readDraft;
let fieldsRequest;

function showAdminCapability(enabled) {
  const changed = enabled !== canAdmin;
  canAdmin = enabled;
  for (const id of ["topic-create", "topic-manage", "group-manage"]) $(id).hidden = !enabled;
  for (const name of ["acls", "scram"]) updateInventoryActions(name);
  if (changed) drawShortcutGuide();
}

function describeAccessMode() {
  $("access-mode").textContent = canAdmin && canProduce ? "Admin + produce" :
    canAdmin ? "Admin enabled" : canProduce ? "Produce enabled" : "Read only";
}

function inventoryAction(name, action, origin = document.activeElement) {
  const view = inventories.get(name);
  const actions = name === "acls" ? ["acl-create", "acl-edit", "acl-delete"] : ["scram-add", "scram-rotate", "scram-revoke"];
  if (action === 0) return openAdmin([actions[0]]);
  const binding = origin?.matches("button[data-row]")
    ? view.body.contains(origin) && view.data.rows[Number(origin.dataset.rowIndex)] : view.selected;
  if (binding) openAdmin([actions[action]], "", binding);
}

function openAdmin(actions, target = "", row = null, initial = actions[0]) {
  if (!canAdmin || $("admin-dialog").open || (actions === topicActions || actions === groupActions) && !target) return;
  adminContext = {target, row};
  const action = $("admin-action");
  action.replaceChildren(...actions.map(key => new Option(adminNames[key], key)));
  action.value = initial;
  $("admin-outcome").hidden = true;
  showAdminDraft();
  $("admin-dialog").showModal();
  renderAdminFields();
}

function showAdminDraft() {
  adminReceipt = null;
  $("admin-confirm-form").reset();
  $("admin-confirm-form").hidden = true;
  $("admin-form").hidden = false;
}

function formField(label, initial = "", choices, options = {}) {
  const wrap = document.createElement("label");
  const input = document.createElement(choices ? "select" : "input");
  if (choices) {
    for (const choice of choices) {
      const [value, text] = Array.isArray(choice) ? choice : [choice, choice];
      input.append(new Option(text, value));
    }
  } else {
    input.type = options.type || "text";
    input.required = !!options.required;
    if (options.min != null) input.min = options.min;
    if (options.max != null) input.max = options.max;
  }
  input.value = initial;
  wrap.append(document.createTextNode(label + " "), input);
  return {wrap, input};
}

function appendField(container, ...args) {
  const field = formField(...args);
  container.append(field.wrap);
  return field.input;
}

function chooseSettings(container, choices) {
  const controls = document.createElement("div");
  controls.className = "setting-controls";
  const catalog = choices ? new Map(choices.map(row => [row.name, row])) : null;
  const rows = [];
  const key = catalog ? appendField(controls, "Setting", "", [["", "Choose a setting"],
    ...choices.filter(row => row.editable).map(row => row.name)]) :
    appendField(controls, "Setting name");
  const add = document.createElement("button");
  add.type = "button";
  add.textContent = "Add setting";
  const list = document.createElement("div");
  list.className = "admin-setting-list";
  controls.append(add);
  container.append(controls, list);
  add.onclick = () => {
    const name = key.value.trim();
    if (!name || rows.some(row => row.name === name)) return;
    const line = document.createElement("fieldset");
    const title = document.createElement("legend");
    title.textContent = name;
    line.append(title);
    const current = catalog?.get(name);
    if (current) {
      const caption = document.createElement("p");
      caption.textContent = "Current " + current.display + " · " + current.source;
      line.append(caption);
    }
    const value = appendField(line, "New value", current?.value ?? "");
    const defaultBox = document.createElement("input");
    if (current) {
      defaultBox.type = "checkbox";
      defaultBox.onchange = () => { value.disabled = defaultBox.checked; };
      const label = document.createElement("label");
      label.className = "inline-control";
      label.append(defaultBox, "Use broker default");
      line.append(label);
    }
    const remove = document.createElement("button");
    remove.type = "button";
    remove.textContent = "Remove setting";
    const row = {name, value, current, defaultBox};
    remove.onclick = () => { rows.splice(rows.indexOf(row), 1); line.remove(); key.focus(); };
    line.append(remove);
    list.append(line);
    rows.push(row);
    value.focus();
  };
  return () => Object.fromEntries(rows.filter(row => !row.current || row.defaultBox.checked || row.value.value !== row.current.value)
    .map(row => [row.name, row.defaultBox.checked ? null : row.value.value]));
}

async function loadAdminFields(view, target, signal) {
  const response = await fetch("./admin/fields/" + view + "?" + new URLSearchParams({target}), {signal});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function aclFields(container, row) {
  const names = ["principal", "kind", "resource", "pattern", "host", "operation", "permission"];
  const before = row && Object.fromEntries(names.map((name, index) => [name, row[index]]));
  const existing = before || {principal: "User:", kind: "TOPIC", resource: "", pattern: "LITERAL", host: "*", operation: "READ", permission: "ALLOW"};
  const fields = {
    principal: appendField(container, "Principal", existing.principal, null, {required: true}),
    kind: appendField(container, "Resource type", existing.kind, ["TOPIC", "GROUP", "CLUSTER", "TRANSACTIONAL_ID", "DELEGATION_TOKEN", "USER"]),
    resource: appendField(container, "Resource", existing.resource, null, {required: true}),
    pattern: appendField(container, "Pattern", existing.pattern, ["LITERAL", "PREFIXED"]),
    host: appendField(container, "Host", existing.host, null, {required: true}),
    operation: appendField(container, "Operation", existing.operation, ["READ", "WRITE", "CREATE", "DELETE", "ALTER", "DESCRIBE",
      "CLUSTER_ACTION", "DESCRIBE_CONFIGS", "ALTER_CONFIGS", "IDEMPOTENT_WRITE", "CREATE_TOKENS", "DESCRIBE_TOKENS", "ALL", "TWO_PHASE_COMMIT"]),
    permission: appendField(container, "Permission", existing.permission, ["ALLOW", "DENY"]),
  };
  return () => ({before, after: Object.fromEntries(Object.entries(fields).map(([name, field]) => [name, field.value]))});
}

async function renderAdminFields() {
  fieldsRequest?.abort();
  const request = new AbortController();
  fieldsRequest = request;
  const {target, row} = adminContext;
  const action = $("admin-action").value;
  const box = $("admin-fields");
  const targetBox = $("admin-target");
  targetBox.textContent = target || (row ? row[0] + " · " + (row[1] || "") : "");
  targetBox.hidden = !targetBox.textContent;
  box.replaceChildren();
  $("admin-error").hidden = true;
  readDraft = () => ({action, target});
  $("admin-review").disabled = false;
  if (action === "topic-create") {
    const name = appendField(box, "Topic name", "", null, {required: true});
    const partitions = appendField(box, "Partitions", "1", null, {type: "number", required: true, min: 1, max: 2147483647});
    const replicas = appendField(box, "Replication factor", "1", null, {type: "number", required: true, min: 1, max: 32767});
    const settings = chooseSettings(box);
    readDraft = () => ({action, target: name.value, partitions: Number(partitions.value), replicas: Number(replicas.value), settings: settings()});
  } else if (action === "topic-configure" || action === "group-reset") {
    $("admin-review").disabled = true;
    const loading = document.createElement("p");
    loading.textContent = "Loading current Kafka state…";
    box.append(loading);
    try {
      const data = await loadAdminFields(action === "topic-configure" ? "settings" : "offsets", target, request.signal);
      if (request.signal.aborted) return;
      loading.remove();
      if (action === "topic-configure") {
        const settings = chooseSettings(box, data.settings || []);
        readDraft = () => ({action, target, settings: settings()});
      } else {
        const mode = appendField(box, "Reset mode", "relative", [["relative", "Relative offset"], ["absolute", "Exact offset"],
          ["timestamp", "Timestamp"], ["earliest", "Retained beginning"], ["latest", "Log end"]]);
        const value = appendField(box, "Offset change or timestamp", "", null, {required: true});
        mode.onchange = () => { value.parentElement.hidden = ["earliest", "latest"].includes(mode.value); value.disabled = value.parentElement.hidden; };
        const heading = document.createElement("p");
        heading.textContent = "Select committed partitions";
        const all = document.createElement("input");
        all.type = "checkbox";
        const allLabel = document.createElement("label");
        allLabel.className = "inline-control";
        allLabel.append(all, "Select all");
        const fieldset = document.createElement("div");
        fieldset.className = "admin-offsets";
        const parts = (data.offsets || []).map(part => {
          const label = document.createElement("label");
          label.className = "inline-control";
          const check = document.createElement("input");
          check.type = "checkbox";
          check.onchange = () => {
            const selected = parts.filter(item => item.check.checked).length;
            all.checked = selected === parts.length;
            all.indeterminate = selected > 0 && !all.checked;
          };
          label.append(check, part.topic + " [" + part.id + "] · " + part.offset);
          fieldset.append(label);
          return {part, check};
        });
        all.onchange = () => parts.forEach(({check}) => { check.checked = all.checked; });
        box.append(heading, allLabel, fieldset);
        readDraft = () => ({action, target, mode: mode.value, value: value.value,
          selected: parts.filter(item => item.check.checked).map(({part}) => ({topic: part.topic, id: part.id}))});
      }
      $("admin-review").disabled = false;
    } catch (error) {
      if (!request.signal.aborted) setAdminError("admin-error", error.message);
    }
  } else if (action === "acl-create" || action === "acl-edit") {
    const controls = aclFields(box, action === "acl-edit" ? row : null);
    readDraft = () => ({action, ...controls()});
  } else if (action === "acl-delete" && row) {
    const [principal, kind, resource, pattern, host, operation, permission] = row;
    readDraft = () => ({action, before: {principal, kind, resource, pattern, host, operation, permission}});
  } else if (action === "scram-add") {
    const user = appendField(box, "Username", "", null, {required: true});
    const mechanism = appendField(box, "Mechanism", "SCRAM-SHA-512", ["SCRAM-SHA-256", "SCRAM-SHA-512"]);
    readDraft = () => ({action, target: user.value, mechanism: mechanism.value});
  } else if ((action === "scram-rotate" || action === "scram-revoke") && row) {
    readDraft = () => ({action, target: row[0], mechanism: row[1], iterations: Number(row[2])});
  }
}

function setAdminError(id, message) {
  $(id).textContent = message;
  $(id).hidden = !message;
}

async function adminCommand(path, data) {
  const response = await fetch("./admin/" + path, {method: "POST", headers: {"Content-Type": "application/json"},
    body: JSON.stringify({session, ...data})});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function initAdmin() {
  $("topic-create").onclick = () => openAdmin(["topic-create"]);
  $("topic-manage").onclick = () => openAdmin(topicActions, selectedTopic);
  $("group-manage").onclick = () => openAdmin(groupActions, selectedGroup);
  $("admin-action").onchange = renderAdminFields;
  $("admin-cancel").onclick = () => { if (!adminBusy) $("admin-dialog").close(); };
  $("admin-edit").onclick = () => { if (!adminBusy) showAdminDraft(); };
  $("admin-dialog").oncancel = event => { if (adminBusy) event.preventDefault(); };
  $("admin-dialog").onclose = () => {
    fieldsRequest?.abort();
    showAdminDraft();
    $("admin-fields").replaceChildren();
    readDraft = null;
    adminContext = null;
  };
  $("admin-form").onsubmit = async event => {
    event.preventDefault();
    if (adminBusy || $("admin-review").disabled) return;
    adminBusy = true;
    $("admin-review").disabled = true;
    $("admin-action").disabled = true;
    setAdminError("admin-error", "");
    try {
      adminReceipt = await adminCommand("review", {draft: readDraft()});
      $("admin-summary").textContent = adminReceipt.summary;
      $("admin-phrase").textContent = adminReceipt.confirm;
      $("admin-form").hidden = true;
      $("admin-confirm-form").hidden = false;
      $("admin-confirm-form").reset();
      $("admin-passwords").hidden = !adminReceipt.password;
      setAdminError("admin-apply-error", "");
      $("admin-apply").disabled = adminReceipt.password && !window.isSecureContext;
      if ($("admin-apply").disabled) setAdminError("admin-apply-error", "Use HTTPS to enter a Kafka password.");
      $("admin-confirm").focus();
    } catch (error) {
      setAdminError("admin-error", error.message);
    } finally {
      $("admin-review").disabled = false;
      $("admin-action").disabled = false;
      adminBusy = false;
    }
  };
  $("admin-confirm-form").onsubmit = async event => {
    event.preventDefault();
    if (adminBusy || !adminReceipt) return;
    const confirm = $("admin-confirm").value;
    const password = adminReceipt.password ? $("admin-password").value : "";
    if (confirm !== adminReceipt.confirm || (adminReceipt.password && (!password || password !== $("admin-repeat").value))) {
      setAdminError("admin-apply-error", "Enter the exact confirmation and matching passwords when required.");
      return;
    }
    adminBusy = true;
    $("admin-apply").disabled = true;
    try {
      const result = await adminCommand("apply", {token: adminReceipt.token, confirm, password});
      if (!result.accepted) {
        setAdminError("admin-apply-error", result.message);
        adminReceipt = null;
        return;
      }
      if (inventories.has(workspace)) loadInventory(workspace, true);
      $("admin-dialog").close();
      $("admin-outcome").textContent = result.message;
      $("admin-outcome").hidden = false;
    } catch (error) {
      adminReceipt = null;
      setAdminError("admin-apply-error", error instanceof TypeError ?
        "Kafka did not confirm the result. Reload and check before reviewing again." : error.message);
    } finally {
      $("admin-password").value = "";
      $("admin-repeat").value = "";
      adminBusy = false;
    }
  };
}
