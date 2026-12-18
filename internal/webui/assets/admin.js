"use strict";

const adminNames = {
  "topic-info": "Show info", "topic-create": "Create topic", "topic-configure": "Configure topic", "topic-delete": "Delete topic",
  "group-reset": "Reset offsets", "group-rebalance": "Request rebalance", "group-delete": "Delete consumer group",
  "acl-create": "Create ACL", "acl-edit": "Replace ACL", "acl-delete": "Delete ACL",
  "scram-add": "Add credential", "scram-rotate": "Rotate password", "scram-revoke": "Revoke credential",
};
const groupActions = ["group-reset", "group-rebalance", "group-delete"];
const topicActions = ["topic-info", "topic-configure", "topic-delete"];
let canAdmin = false;
let anonymousKafka = false;
let adminBusy = false;
let adminContext;
let adminReceipt;
let readDraft;
let fieldsRequest;

function showAdminCapability(enabled, anonymous = false) {
  const changed = enabled !== canAdmin || anonymous !== anonymousKafka;
  canAdmin = enabled;
  anonymousKafka = anonymous;
  for (const id of ["topic-create", "group-manage"]) $(id).hidden = !enabled;
  if (changed) {
    $("topic-manage").textContent = enabled ? "Manage topic" : "Show info";
    for (const name of ["acls", "scram"]) updateInventoryActions(name);
    $("scram-panel").querySelector("h2").textContent = canAdmin && anonymousKafka
      ? "SCRAM credentials · Use TLS to add or rotate passwords" : "SCRAM credentials";
    drawShortcutGuide();
  }
}

function describeAccessMode() {
  const access = canAdmin && canProduce ? "Admin + produce" :
    canAdmin ? "Admin enabled" : canProduce ? "Produce enabled" : "Read only";
  $("access-mode").textContent = anonymousKafka ? access + " · Anonymous plaintext" : access;
}

function canEditInventory(name) {
  return canAdmin && (name === "acls" || (name === "scram" && !anonymousKafka));
}

function inventoryAction(name, action, origin = document.activeElement) {
  if (!canAdmin || (action !== 2 && !canEditInventory(name))) return;
  const view = inventories.get(name);
  const actions = name === "acls" ? ["acl-create", "acl-edit", "acl-delete"] : ["scram-add", "scram-rotate", "scram-revoke"];
  if (action === 0) return openAdmin([actions[0]]);
  const binding = origin?.matches("button[data-row]")
    ? view.body.contains(origin) && view.data.rows[Number(origin.dataset.rowIndex)] : view.selected;
  if (binding) openAdmin([actions[action]], "", binding);
}

function openAdmin(actions, target = "", row = null, initial = actions[0]) {
  if ($("admin-dialog").open || (actions === topicActions || actions === groupActions) && !target) return;
  if (!canAdmin) {
    if (initial !== "topic-info") return;
    actions = ["topic-info"];
  }
  adminContext = {target, row};
  const action = $("admin-action");
  $("admin-title").textContent = canAdmin ? "Kafka administration" : "Topic info";
  action.parentElement.hidden = !canAdmin;
  action.replaceChildren(...actions.map(key => new Option(adminNames[key], key)));
  if (actions.length > 1) action.dataset.alt = "o";
  else delete action.dataset.alt;
  action.value = initial;
  $("admin-outcome").hidden = true;
  showAdminDraft();
  renderAdminFields();
  $("admin-dialog").showModal();
}

function showAdminDraft() {
  adminReceipt = null;
  $("admin-confirm-form").reset();
  $("admin-confirm-form").hidden = true;
  $("admin-form").hidden = false;
}

function appendField(container, alt, label, initial = "", choices, options = {}) {
  const wrap = document.createElement("label");
  const input = document.createElement(choices ? "select" : "input");
  if (alt) input.dataset.alt = alt;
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
  container.append(wrap);
  return input;
}

function chooseSettings(container, choices) {
  const controls = document.createElement("div");
  controls.className = "setting-controls";
  const catalog = choices ? new Map(choices.map(row => [row.name, row])) : null;
  const rows = [];
  const key = catalog ? appendField(controls, "b", "Setting", "", [["", "Choose a setting"],
    ...choices.filter(row => row.editable).map(row => row.name)]) :
    appendField(controls, "o", "Setting name");
  const add = document.createElement("button");
  add.type = "button";
  add.dataset.alt = "s";
  add.textContent = "Add setting";
  const list = document.createElement("div");
  list.className = "admin-setting-list";
  controls.append(add);
  container.append(controls, list);
  // Only the last focused setting owns the value and default shortcuts.
  let active;
  function activate(row) {
    if (active) {
      delete active.value.dataset.alt;
      delete active.defaultBox.dataset.alt;
    }
    active = row;
    if (row) {
      row.value.dataset.alt = "v";
      if (row.current) row.defaultBox.dataset.alt = "d";
    }
    updateDialogHints($("admin-dialog"));
  }
  add.onclick = () => {
    const name = key.value.trim();
    if (!name) return;
    const existing = rows.find(row => row.name === name);
    if (existing) {
      (existing.value.disabled ? existing.defaultBox : existing.value).focus();
      return;
    }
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
    const value = appendField(line, "", "New value", current?.value ?? "");
    const defaultBox = document.createElement("input");
    if (current) {
      defaultBox.type = "checkbox";
      defaultBox.onchange = () => {
        value.disabled = defaultBox.checked;
        updateDialogHints($("admin-dialog"));
      };
      const label = document.createElement("label");
      label.className = "inline-control";
      label.append(defaultBox, "Use broker default");
      line.append(label);
    }
    const remove = document.createElement("button");
    remove.type = "button";
    remove.textContent = "Remove setting";
    const row = {name, value, current, defaultBox};
    line.addEventListener("focusin", () => { if (row !== active) activate(row); });
    remove.onclick = () => {
      rows.splice(rows.indexOf(row), 1);
      line.remove();
      activate(row === active ? rows.at(-1) : active);
      key.focus();
    };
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

function showTopicInfo(container, {topic_id, internal, partitions = [], settings = [], settings_error}) {
  container.append($("topic-info-template").content.cloneNode(true));
  const factors = new Set(partitions.map(p => p.replicas?.length).filter(Boolean));
  $("topic-info-summary").textContent = [
    internal && "Internal topic", topic_id && "Topic ID " + topic_id,
    factors.size && "Replication factor " + (factors.size === 1 ? [...factors][0] : "varies"),
  ].filter(Boolean).join(" · ");
  const filter = $("info-filter");
  const table = $("info-table");
  const settingsButton = $("info-settings");
  const partitionsButton = $("info-partitions");
  settingsButton.textContent += " (" + settings.length + ")";
  partitionsButton.textContent += " (" + partitions.length + ")";
  if (settings_error) {
    settingsButton.disabled = true;
    setAdminError("admin-error", "Could not read settings. " + settings_error);
  }
  function select(showSettings) {
    settingsButton.setAttribute("aria-pressed", String(showSettings));
    partitionsButton.setAttribute("aria-pressed", String(!showSettings));
    filter.value = "";
    table.replaceChildren();
    table.setAttribute("aria-label", showSettings ? "Topic settings" : "Partition assignments");
    const headings = showSettings ? ["Setting", "Display", "Current raw", "Source"] :
      ["Partition", "Leader", "Replicas", "In sync", "Offline"];
    const head = table.createTHead().insertRow();
    for (const label of headings) {
      const th = document.createElement("th");
      th.textContent = label;
      head.append(th);
    }
    const body = table.createTBody();
    function addRow(values, style = "") {
      const row = body.insertRow();
      row.className = style;
      for (const value of values) row.insertCell().textContent = value;
    }
    if (showSettings) {
      for (const s of settings) addRow([s.name, s.display, s.raw, s.source + (s.editable ? "" : " · read-only")]);
    } else {
      const brokers = ids => ids?.length ? ids.join(", ") : "—";
      for (const p of partitions) {
        const missing = p.leader == null || p.leader < 0;
        const shortfall = (p.replicas?.length || 0) - (p.in_sync?.length || 0);
        const critical = p.error || missing || !p.in_sync?.length || shortfall > 1;
        const style = replicaHealth(critical, shortfall > 0 || p.offline?.length);
        addRow([p.id, p.error || (missing ? "No leader" : p.leader), brokers(p.replicas),
          brokers(p.in_sync), brokers(p.offline)], style);
      }
    }
    filter.oninput = () => {
      const query = filter.value.trim().toLowerCase();
      let visible = 0;
      for (const row of body.rows) {
        row.hidden = !!query && !Array.from(row.cells).some(cell => cell.textContent.toLowerCase().includes(query));
        if (!row.hidden) visible++;
      }
      $("info-empty").hidden = visible > 0;
      $("info-empty").textContent = query ? "No matching rows." : "No " + (showSettings ? "settings" : "partitions") + " returned by Kafka.";
      table.parentElement.scrollTop = 0;
    };
    filter.oninput();
  }
  settingsButton.onclick = () => select(true);
  partitionsButton.onclick = () => select(false);
  select(!settings_error && settings.length > 0);
}

function aclFields(container, row) {
  const names = ["principal", "kind", "resource", "pattern", "host", "operation", "permission"];
  const before = row && Object.fromEntries(names.map((name, index) => [name, row[index]]));
  const existing = before || {principal: "User:", kind: "TOPIC", resource: "", pattern: "LITERAL", host: "*", operation: "READ", permission: "ALLOW"};
  const fields = {
    principal: appendField(container, "u", "Principal", existing.principal, null, {required: true}),
    kind: appendField(container, "t", "Resource type", existing.kind, ["TOPIC", "GROUP", "CLUSTER", "TRANSACTIONAL_ID", "DELEGATION_TOKEN", "USER"]),
    resource: appendField(container, "n", "Resource", existing.resource, null, {required: true}),
    pattern: appendField(container, "p", "Pattern", existing.pattern, ["LITERAL", "PREFIXED"]),
    host: appendField(container, "h", "Host", existing.host, null, {required: true}),
    operation: appendField(container, "o", "Operation", existing.operation, ["READ", "WRITE", "CREATE", "DELETE", "ALTER", "DESCRIBE",
      "CLUSTER_ACTION", "DESCRIBE_CONFIGS", "ALTER_CONFIGS", "IDEMPOTENT_WRITE", "CREATE_TOKENS", "DESCRIBE_TOKENS", "ALL", "TWO_PHASE_COMMIT"]),
    permission: appendField(container, "e", "Permission", existing.permission, ["ALLOW", "DENY"]),
  };
  return () => ({before, after: Object.fromEntries(Object.entries(fields).map(([name, field]) => [name, field.value]))});
}

function chooseResetPartitions(container, offsets) {
  const controls = document.createElement("div");
  controls.className = "setting-controls";
  const count = document.createElement("span");
  count.setAttribute("role", "status");
  controls.append(count);
  const list = document.createElement("div");
  list.className = "admin-offsets";
  const checks = offsets.map((part, index) => {
    const label = document.createElement("label");
    label.className = "inline-control";
    const check = document.createElement("input");
    check.type = "checkbox";
    check.tabIndex = index ? -1 : 0;
    if (!index) check.dataset.alt = "p";
    label.append(check, part.topic + " [" + part.id + "] · " + part.offset);
    list.append(label);
    return check;
  });
  const selected = () => offsets.filter((_, index) => checks[index].checked);
  function updateCount() {
    count.textContent = selected().length + " / " + checks.length + " committed partitions selected";
  }
  for (const [alt, text] of [["a", "All"], ["n", "None"]]) {
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.alt = alt;
    button.textContent = text;
    button.disabled = !checks.length;
    button.onclick = () => {
      for (const check of checks) check.checked = alt === "a";
      updateCount();
    };
    controls.append(button);
  }
  list.onchange = updateCount;
  bindPartitionList(list);
  updateCount();
  container.append(controls, list);
  return () => selected().map(({topic, id}) => ({topic, id}));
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
  const info = action === "topic-info";
  $("admin-dialog").classList.toggle("topic-info", info);
  $("admin-cancel").textContent = info ? "Close" : "Cancel";
  $("admin-review").hidden = $("admin-review").disabled = info;
  readDraft = info ? null : () => ({action, target});
  if (action === "topic-create") {
    const name = appendField(box, "n", "Topic name", "", null, {required: true});
    const partitions = appendField(box, "p", "Partitions", "1", null, {type: "number", required: true, min: 1, max: 2147483647});
    const replicas = appendField(box, "f", "Replication factor", "1", null, {type: "number", required: true, min: 1, max: 32767});
    const settings = chooseSettings(box);
    readDraft = () => ({action, target: name.value, partitions: Number(partitions.value), replicas: Number(replicas.value), settings: settings()});
  } else if (info || action === "topic-configure" || action === "group-reset") {
    $("admin-review").disabled = true;
    updateDialogHints($("admin-dialog"));
    const loading = document.createElement("p");
    loading.textContent = "Loading current Kafka state…";
    box.append(loading);
    try {
      const view = info ? "topic-info" : action === "topic-configure" ? "settings" : "offsets";
      const data = await loadAdminFields(view, target, request.signal);
      if (request.signal.aborted) return;
      loading.remove();
      if (info) {
        showTopicInfo(box, data);
      } else if (action === "topic-configure") {
        const settings = chooseSettings(box, data.settings || []);
        readDraft = () => ({action, target, settings: settings()});
      } else {
        const mode = appendField(box, "m", "Reset mode", "relative", [["relative", "Relative offset"], ["absolute", "Exact offset"],
          ["timestamp", "Timestamp"], ["earliest", "Retained beginning"], ["latest", "Log end"]]);
        const value = appendField(box, "v", "Offset change or timestamp", "", null, {required: true});
        mode.onchange = () => {
          value.parentElement.hidden = ["earliest", "latest"].includes(mode.value);
          value.disabled = value.parentElement.hidden;
          updateDialogHints($("admin-dialog"));
        };
        const selected = chooseResetPartitions(box, data.offsets || []);
        readDraft = () => ({action, target, mode: mode.value, value: value.value, selected: selected()});
      }
      $("admin-review").disabled = info;
    } catch (error) {
      if (request.signal.aborted) return;
      loading.remove();
      setAdminError("admin-error", error.message);
    }
  } else if (action === "acl-create" || action === "acl-edit") {
    const controls = aclFields(box, action === "acl-edit" ? row : null);
    readDraft = () => ({action, ...controls()});
  } else if (action === "acl-delete" && row) {
    const [principal, kind, resource, pattern, host, operation, permission] = row;
    readDraft = () => ({action, before: {principal, kind, resource, pattern, host, operation, permission}});
  } else if (action === "scram-add") {
    const user = appendField(box, "u", "Username", "", null, {required: true});
    const mechanism = appendField(box, "m", "Mechanism", "SCRAM-SHA-512", ["SCRAM-SHA-256", "SCRAM-SHA-512"]);
    readDraft = () => ({action, target: user.value, mechanism: mechanism.value});
  } else if ((action === "scram-rotate" || action === "scram-revoke") && row) {
    readDraft = () => ({action, target: row[0], mechanism: row[1], iterations: Number(row[2])});
  }
  updateDialogHints($("admin-dialog"));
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
  $("admin-edit").onclick = () => {
    if (adminBusy) return;
    showAdminDraft();
    updateDialogHints($("admin-dialog"));
    $("admin-review").focus();
  };
  $("admin-dialog").oncancel = event => {
    if (adminBusy || !$("admin-confirm-form").hidden) {
      event.preventDefault();
      if (!adminBusy) $("admin-edit").click();
    }
  };
  $("admin-dialog").onclose = () => {
    // A queued close event can arrive after a shortcut reopened the dialog.
    if ($("admin-dialog").open) return;
    fieldsRequest?.abort();
    showAdminDraft();
    $("admin-fields").replaceChildren();
    readDraft = null;
    adminContext = null;
  };
  $("admin-form").onsubmit = async event => {
    event.preventDefault();
    if (!canAdmin || !readDraft || adminBusy || $("admin-review").disabled) return;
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
      updateDialogHints($("admin-dialog"));
      $("admin-confirm").focus();
    } catch (error) {
      setAdminError("admin-error", error.message);
    } finally {
      $("admin-review").disabled = false;
      $("admin-action").disabled = false;
      adminBusy = false;
    }
  };
  // Confirmation input can advance focus, but only explicit Apply can write.
  $("admin-confirm-form").onsubmit = event => event.preventDefault();
  $("admin-confirm-form").onkeydown = event => {
    if (event.key !== "Enter" || event.isComposing) return;
    if (event.repeat) return event.preventDefault();
    if (!event.target.matches("input")) return;
    event.preventDefault();
    if (adminBusy || !adminReceipt) return;
    if (event.target === $("admin-confirm") && !$("admin-passwords").hidden) $("admin-password").focus();
    else if (event.target === $("admin-password")) $("admin-repeat").focus();
    else $("admin-apply").focus();
  };
  $("admin-apply").onclick = async () => {
    if (adminBusy || !adminReceipt || $("admin-confirm-form").hidden) return;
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
