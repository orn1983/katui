"use strict";

const rowLists = {topics: "topics", groups: "groups", messages: "records", clusters: "cluster-picker"};
const filterFields = {topics: "filter", groups: "group-filter", messages: "record-filter"};
const rowMovement = {
  ArrowUp: -1, k: -1, ArrowDown: 1, j: 1, PageUp: -10, PageDown: 10, Home: -Infinity, End: Infinity,
};

function action(key, label, run) {
  return {key, label, run};
}

function inspectorVisible() {
  return workspace === "messages" && $("messages-panel").dataset.zoom !== "records" && !$("comparison").open;
}

function shortcutCommands(origin = document.activeElement) {
  const catalogRow = (workspace === "topics" || workspace === "groups") &&
    origin?.parentElement === $(workspace) && origin.matches("button[data-row]") ? origin : null;
  const commands = [
    action("/", "Search", searchWorkspace),
  ];
  if (workspace === "topics") {
    commands.push(action("g", "Consumers", () => {
      const row = catalogActionRow(catalogRow, true);
      if (row) { row.click(); showWorkspace("groups", row.title); }
    }), action("c", "Consume", () => consumeFromTopics(catalogRow, origin)));
    if (canProduce) commands.push(action("p", "Produce", () => actOnCatalogRow(catalogRow, openProduce)));
    commands.push(action("a", canAdmin ? "Manage" : "Show info", () => actOnCatalogRow(catalogRow, name => openAdmin(topicActions, name))));
    if (canAdmin) commands.push(
      action("n", "Create", () => $("topic-create").click()),
      action("d", "Delete", () => actOnCatalogRow(catalogRow, name => openAdmin(topicActions, name, null, "topic-delete"))),
    );
    commands.push(action("h", $("internal-topics").checked ? "Hide internal" : "Show internal", () => $("internal-topics").click()));
  } else if (workspace === "groups") {
    if (selectedGroup && (!catalogRow || catalogRow.title === selectedGroup) &&
        !$("group-metrics").hidden && !$("group-details").hidden) {
      commands.push(action("c", "Consume partition", () => consumePartition("group")));
    }
    if (canAdmin) commands.push(action("a", "Manage group", () => actOnCatalogRow(catalogRow, name => openAdmin(groupActions, name))));
  } else if (workspace === "messages") {
    commands.push(
      action("c", "Consume", openConsume),
      action("p", "Pause / resume", () => {
        if (!$("payload-finder").hidden && document.activeElement.closest(".inspector")) movePayloadMatch(-1);
        else $("pause").click();
      }),
      action("a", "Select visible records", () => checkVisibleRecords(true)),
      action("n", "Uncheck records / next match", () => {
        if (origin?.closest(".inspector")) movePayloadMatch(1);
        else checkVisibleRecords(false);
      }),
      action("N", "Previous payload match", () => movePayloadMatch(-1)),
      action("x", "Stop", () => { if (activeReaderStates.has(readerState)) $("tail").click(); }),
      action("f", "Follow", () => $("follow-records").click()),
      action("i", "Records / payload", focusRecordPane),
      action("b", "Records", focusRecords),
      action("z", "Zoom", zoomRecordPane),
      action("m", "Change payload view", () => cycleSelect($("payload-view"))),
      action(",", "Toggle color", () => $("toggle-color").click()),
      action("u", "Protobuf schema", openSchema),
      action("T", "Protobuf type", () => {
        const view = $("payload-view");
        if (view.disabled) return;
        if (!view.value.startsWith("proto")) {
          view.value = "proto-tree";
          view.dispatchEvent(new Event("change"));
        }
        if ($("proto-override").length <= 1) openSchema();
        else $("proto-override").focus();
      }),
      action("g", "Copy raw", copyRawPayload),
      action("v", "Load full message", loadFullMessage),
      action("L", "Autoload large messages for this topic", () => $("autoload-large").click()),
      action(".", "Copy view", () => $("copy").click()),
      action("s", "Download value", () => { if (!$("download-payload").hidden) $("download-payload").click(); }),
      action("w", "Compare checked", () => { flushRecordDraw(); $("compare-record").click(); }),
      action("Escape", "Back", backFromMessages),
    );
    if (inspectorVisible() && !$("toggle-tree-wrap").hidden) {
      commands.push(action("W", "Toggle tree word wrap", () => $("toggle-tree-wrap").click()));
    }
    if (!$("csv-options").hidden) commands.push(
      action("d", "Delimiter", () => $("csv-delimiter").focus()),
      action("o", "CSV columns", () => $("csv-columns-open").click()),
    );
  } else if (inventories.has(workspace)) {
    commands.push(action("r", "Reload", () => loadInventory(workspace, true)));
    if (canEditInventory(workspace)) commands.push(
      action("n", "Add", () => inventoryAction(workspace, 0)),
      action("e", workspace === "scram" ? "Rotate password" : "Edit", () => inventoryAction(workspace, 1, origin)),
    );
    if (canAdmin && (workspace === "acls" || workspace === "scram")) {
      commands.push(action("d", workspace === "scram" ? "Revoke credential" : "Delete", () => inventoryAction(workspace, 2, origin)));
    }
  }
  if (workspace === "topics" || workspace === "groups") {
    const kind = workspace === "topics" ? "topic" : "group";
    commands.push(
      action("s", "Sort", () => cycleSelect($(kind + "-sort"))),
      action("r", "Refresh", () => $("reconnect").hidden ? watchDetails(true) : $("reconnect").click()),
      action("z", "Zoom partitions", () => zoomCatalog(kind, catalogRow)),
      action("Escape", "Back", () => closeDetails(kind)),
    );
  }
  if (workspace !== "messages") commands.push(action("b", "Focus list", focusWorkspaceRows));
  if (workspace === "clusters") commands.push(
    action("Escape", "Back", () => showWorkspace(backTo.clusters, groupTopic)),
    action("c", hostedSession ? "Switch cluster" : "Connect", () => {
      if (hostedSession) return $("switch-cluster").click();
      const row = origin?.matches("#cluster-picker button") ? origin :
        $("cluster-picker").querySelector('button[data-row][tabindex="0"]');
      if (row?.hasAttribute("aria-current")) row.focus();
      else row?.click();
    }),
  );
  return commands;
}

function keyName(key) {
  return key === "Escape" ? "Esc" : key;
}

function searchWorkspace() {
  if (workspace === "messages" && (document.activeElement.closest(".inspector") ||
      $("messages-panel").dataset.zoom === "inspector") && !$("find-payload").disabled) {
    openPayloadSearch();
  } else {
    if (workspace === "topics" || workspace === "groups") delete $(workspace + "-panel").dataset.zoom;
    filterForWorkspace()?.focus();
  }
}

function catalogActionRow(origin, useFirst = false) {
  const list = $(workspace);
  // A refresh can remove the focused row while Help & Commands is open.
  // Never redirect that command to a different topic or group.
  if (origin) {
    if (list.contains(origin)) return origin;
    $(workspace === "topics" ? "topic-state" : "group-state").textContent =
      "The focused item is no longer available. Choose another row.";
    return null;
  }
  return list.querySelector('[aria-current="true"]') || (useFirst ? list.firstElementChild : null);
}

function actOnCatalogRow(catalogRow, run) {
  const row = catalogActionRow(catalogRow);
  if (!row) return;
  row.click();
  run(row.title);
}

function cycleSelect(control) {
  if (control.disabled) return;
  control.selectedIndex = (control.selectedIndex + 1) % control.options.length;
  control.dispatchEvent(new Event("change"));
}

function zoomCatalog(kind, origin) {
  const panel = $(workspace + "-panel");
  if (panel.dataset.zoom) {
    delete panel.dataset.zoom;
  } else {
    if (origin || $(kind + "-details").hidden) catalogActionRow(origin, true)?.click();
    if ($(kind + "-details").hidden) return;
    panel.dataset.zoom = "details";
  }
  const metrics = $(kind + "-metrics");
  (metrics.hidden ? $(kind + "-zoom") : metrics).focus({preventScroll: true});
  $(kind + "-rows").querySelector("[data-current]")?.scrollIntoView({block: "nearest"});
}

function closeDetails(kind) {
  if ($(workspace + "-panel").dataset.zoom) return zoomCatalog(kind);
  if (kind === "group" && groupTopic) return $("back-to-topic").click();
  focusWorkspaceRows();
  if (kind === "topic") selectedTopic = "";
  else selectedGroup = "";
  drawOverview();
  if (kind === "topic") drawTopicDetails();
  else drawGroupDetails();
  watchDetails();
}

function consumePartition(kind) {
  const key = $(kind + "-chart-partition").value;
  const detail = kind === "topic" ? topicDetail : groupDetail;
  const part = detail?.partitions?.find(p => partitionKey(p) === key);
  if (!part || detail.name !== (kind === "topic" ? selectedTopic : selectedGroup)) return;
  const name = kind === "topic" ? selectedTopic : part.topic;
  return openMessages(name, {partition: part.id});
}

function consumeFromTopics(catalogRow, origin) {
  if (origin?.closest("#topic-metrics, #topic-history, #topic-chart-picker") && !$("topic-metrics").hidden) {
    return consumePartition("topic");
  }
  const row = catalogActionRow(catalogRow, true);
  if (!row) return;
  row.click();
  return openMessages(selectedTopic, {consume: true});
}

function filterForWorkspace() {
  return filterFields[workspace] ? $(filterFields[workspace]) : inventories.get(workspace)?.filter;
}

function rowsForWorkspace() {
  const list = rowLists[workspace] ? $(rowLists[workspace]) : inventories.get(workspace)?.body;
  return list ? [...list.querySelectorAll("button[data-row]:not([hidden])")] : [];
}

function updateRowStops(list) {
  for (const row of list.querySelectorAll("button[data-row]")) row.tabIndex = -1;
  const rows = [...list.querySelectorAll("button[data-row]:not([hidden])")];
  const active = rows.find(row => row === document.activeElement)
    || rows.find(row => row.getAttribute("aria-current") === "true") || rows[0];
  if (active) active.tabIndex = 0;
}

function focusRow(row, rows) {
  if (!row) return;
  const previous = rows.find(sibling => sibling.tabIndex === 0);
  if (previous !== row) {
    if (previous) previous.tabIndex = -1;
    row.tabIndex = 0;
  }
  row.focus();
}

function moveRow(rows, distance) {
  const current = rows.indexOf(document.activeElement);
  const origin = current >= 0 ? current : rows.findIndex(row => row.getAttribute("aria-current") === "true");
  const index = origin < 0 && Number.isFinite(distance) ? 0 :
    Math.max(0, Math.min(rows.length - 1, origin + distance));
  focusRow(rows[index], rows);
}

// Pickers form one Tab stop. Moving focus must preserve any checks.
function bindChoiceList(list, selector) {
  const inputs = () => [...list.querySelectorAll(selector)];
  list.addEventListener("focusin", event => {
    if (event.target.matches(selector) && event.target.tabIndex !== 0) focusRow(event.target, inputs());
  });
  list.onkeydown = event => {
    if (event.isComposing || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    if (event.key === "Enter") {
      event.preventDefault();
      if (!event.repeat) event.target.click();
    } else if (Object.hasOwn(rowMovement, event.key) && ($("tui-shortcuts").checked || !/^[jk]$/.test(event.key))) {
      event.preventDefault();
      moveRow(inputs(), rowMovement[event.key]);
    }
  };
}

function focusWorkspaceRows() {
  if (workspace === "topics" || workspace === "groups") delete $(workspace + "-panel").dataset.zoom;
  const rows = rowsForWorkspace();
  if (rows.length) focusRow(rows.find(row => row.getAttribute("aria-current") === "true") || rows[0], rows);
  else $(workspace + "-tab").focus();
}

function focusRecords() {
  if ($("messages-panel").dataset.zoom) $("messages-panel").dataset.zoom = "records";
  if (rowsForWorkspace().length) focusWorkspaceRows();
  else $("record-filter").focus();
}

function focusRecordPane() {
  const message = $("messages-panel");
  const inspector = message.querySelector(".inspector");
  const inInspector = inspector.contains(document.activeElement);
  if (message.dataset.zoom) message.dataset.zoom = inInspector ? "records" : "inspector";
  if (inInspector) {
    focusRecords();
  } else {
    drawInspector(records.get(selectedRecord));
    const view = $("payload").hidden ? $("structured-payload") : $("payload");
    (view.hidden ? $("payload-view") : view).focus();
  }
}

function zoomRecordPane() {
  const panel = $("messages-panel");
  if (panel.dataset.zoom) {
    delete panel.dataset.zoom;
    drawInspector(records.get(selectedRecord));
    return;
  }
  panel.dataset.zoom = panel.querySelector(".inspector").contains(document.activeElement) ? "inspector" : "records";
}

function backFromMessages() {
  if ($("messages-panel").dataset.zoom) {
    zoomRecordPane();
  } else {
    showWorkspace(backTo.messages, groupTopic);
    focusWorkspaceRows();
  }
}

const modalKeys = {
  consume: {
    p: ["consume-partitions", "Partitions"], a: ["consume-all", "Select all partitions"], n: ["consume-none", "Select none"],
    s: ["consume-start", "Start"], r: ["consume-position", "Recent per partition", "recent"],
    t: ["consume-position", "ISO 8601 timestamp", "timestamp"], e: ["consume-position", "Offset per partition", "offset"],
    k: ["consume-key", "Key filter"], o: ["consume-key-op", "Key operator"],
    v: ["consume-value", "Value filter"], w: ["consume-value-op", "Value operator"],
    l: ["consume-limit", "Matching limit"], f: ["consume-follow", "Keep following"],
    c: ["consume-submit", "Start reading"],
  },
  "produce-dialog": {
    p: ["produce-partition", "Partition"], k: ["produce-key", "Key"], f: ["produce-type", "Format"],
    v: ["produce-value", "Value"], h: ["add-header", "Add header"], u: ["produce-schema", "Protobuf schema"],
    r: ["produce-review", "Review"], a: ["produce-send", "Send record"],
  },
  "admin-dialog": {
    r: ["admin-review", "Review"], a: ["admin-apply", "Apply reviewed change"],
    p: ["admin-password", "Password"], c: ["admin-repeat", "Repeat password"],
  },
  "csv-columns-dialog": {a: ["csv-columns-apply", "Apply columns"]},
  "schema-dialog": {
    b: ["schema-files", "Browse files"], i: ["schema-folder", "Import folder"],
    r: ["schema-root", "Root file"], p: ["schema-source", "Paste schema"],
    m: ["schema-type", "Fallback or producer message type"], f: ["schema-framing", "Wire format"],
    s: ["schema-remember", "Remember for this topic"], a: ["schema-apply", "Apply schema"],
  },
};

// The active controls carry their own bindings. Hidden review forms and
// inactive settings rows must never win a shortcut shared with the draft.
function updateDialogHints(dialog) {
  const enabled = $("tui-shortcuts").checked;
  for (const el of dialog.querySelectorAll("[data-keycap]")) delete el.dataset.keycap;
  for (const el of dialog.querySelectorAll("[aria-keyshortcuts]")) el.removeAttribute("aria-keyshortcuts");
  if (!enabled) return;
  for (const control of dialog.querySelectorAll("[data-alt]")) {
    const key = control.dataset.alt;
    if (!key || control.closest("[hidden]") || (control.id === "consume-follow" && control.disabled)) continue;
    const alt = "Alt+" + key.toUpperCase();
    const plain = control.id === "consume-all" || control.id === "consume-none";
    const label = control.id === "consume-partitions" ? $("consume-partitions-label") :
      control.labels?.[0] || control;
    const target = label.closest(".consume-fields") ? label.firstElementChild : label;
    target.dataset.keycap = plain ? key : alt;
    control.setAttribute("aria-keyshortcuts", plain ? key + " " + alt : alt);
  }
}

function updateConsumeHints() {
  const position = $("consume-position-label");
  position.hidden = true;
  delete $("consume-position").dataset.alt;
  for (const [key, [id, label, mode]] of Object.entries(modalKeys.consume)) {
    if (!mode || mode !== positionMode) continue;
    position.firstElementChild.textContent = label;
    position.hidden = false;
    $(id).dataset.alt = key;
  }
  updateDialogHints($("consume"));
}

function altLetter(event) {
  // Option on macOS can produce a symbol instead of the printed letter.
  return /^Key[A-Z]$/.test(event.code) ? event.code.slice(3).toLowerCase() : event.key.toLowerCase();
}

function runDialogShortcut(dialog, event) {
  const key = altLetter(event);
  const control = [...dialog.querySelectorAll("[data-alt]")].find(el =>
    el.dataset.alt === key && !el.matches(":disabled") && !el.closest("[hidden]"));
  if (!control) return;
  event.preventDefault();
  if (event.repeat) return;
  if (control.id === "consume-partitions") control.querySelector('[tabindex="0"]')?.focus();
  else if (control.matches('button, input[type="file"]') || control.id === "schema-remember") control.click();
  else control.focus();
}

function handleConsumeKey(event) {
  const {key, target} = event;
  if (event.shiftKey || !$("tui-shortcuts").checked) return;
  if ((key === "a" || key === "n") && target.matches("input[type=checkbox], button")) {
    event.preventDefault();
    checkPartitions(key === "a");
  }
  if (target === $("consume-start") && (key === "j" || key === "k")) {
    event.preventDefault();
    const next = target.selectedIndex + (key === "j" ? 1 : -1);
    if (target.options[next]) {
      target.selectedIndex = next;
      target.dispatchEvent(new Event("change"));
    }
  }
}

function navigatePartitions(event, kind) {
  const select = $(kind + "-chart-partition");
  const key = event.key;
  if (!select.length) return false;
  if (Object.hasOwn(rowMovement, key)) {
    select.selectedIndex = Math.max(0, Math.min(select.length - 1, select.selectedIndex + rowMovement[key]));
    select.dispatchEvent(new Event("change"));
    $(kind + "-rows").querySelector("[data-current]")?.scrollIntoView({block: "nearest"});
  } else if (key === "Enter") {
    if (!event.repeat) zoomCatalog(kind);
  } else return false;
  event.preventDefault();
  return true;
}

function handleWorkspaceKey(event) {
  if (event.defaultPrevented || event.isComposing || event.metaKey) return;
  const target = event.target;
  const modal = target.closest("dialog[open]") || document.querySelector("dialog[open]");
  const useTuiKeys = $("tui-shortcuts").checked;
  if (!modal && useTuiKeys && target.closest("#payload, #structured-payload") && handlePayloadSelection(event)) return;
  const paletteKey = useTuiKeys && event.ctrlKey && !event.altKey && event.key.toLowerCase() === "p";
  if (paletteKey && (!modal || modal.id === "shortcuts")) {
    event.preventDefault();
    if (modal) modal.close();
    else toggleShortcuts();
    return;
  }
  if (event.ctrlKey) return;
  if (modal) {
    if (modal.id === "consume" && !event.altKey) {
      handleConsumeKey(event);
      return;
    }
    if (event.key === "?" && modal.id === "shortcuts" && !event.altKey) {
      event.preventDefault();
      if ($("shortcut-content").dataset.page === "reference") modal.close();
      else showKeyboardReference();
    } else if (modal.id === "shortcuts" && $("shortcut-content").dataset.page === "commands" && !event.altKey) {
      const choices = [...$("shortcut-content").querySelectorAll("button[data-key]")];
      if (event.key === "Escape") return;
      if (Object.hasOwn(rowMovement, event.key) && ($("tui-shortcuts").checked || !/^[jk]$/.test(event.key))) {
        event.preventDefault();
        moveRow(choices, rowMovement[event.key]);
      } else if ($("tui-shortcuts").checked) {
        const choice = choices.find(button => button.dataset.key === event.key);
        if (choice) {
          event.preventDefault();
          if (!event.repeat) choice.click();
        }
      }
    } else if ($("tui-shortcuts").checked && event.altKey && !event.shiftKey) {
      runDialogShortcut(modal, event);
    }
    return;
  }

  const search = filterForWorkspace();
  const textEntry = target.closest("input:not([type=checkbox]):not([type=radio]), textarea, [contenteditable]:not([contenteditable=false])");
  // Browser dropdowns may keep focus after a choice. Global commands with
  // punctuation still work there, while letter and arrow type-ahead stay native.
  if (!textEntry && !event.altKey && event.key === "?") {
    event.preventDefault();
    toggleShortcuts();
    return;
  }
  if (event.altKey) {
    if (!useTuiKeys || workspace !== "messages" || event.shiftKey || textEntry) return;
    const letter = altLetter(event);
    if (letter === "h" && !$("csv-options").hidden) {
      event.preventDefault();
      if (!event.repeat) $("csv-header").click();
    } else if (letter === "b" && !$("proto-options").hidden) {
      event.preventDefault();
      if (!event.repeat) { openSchema(); $("schema-files").click(); }
    } else if (letter === "m" && !$("proto-options").hidden && activeSchema) {
      event.preventDefault();
      $("proto-fallback").focus();
    }
    return;
  }
  if (!textEntry && event.key === "/") {
    event.preventDefault();
    searchWorkspace();
    return;
  }
  const zoomKey = useTuiKeys && event.key === "z" && target.closest(".chart-picker, .inspector");
  const editing = textEntry || (event.key !== "," && !zoomKey && target.closest("select"));
  if (editing) {
    if (event.shiftKey) return;
    if (useTuiKeys && target.matches("select") && event.key === "Escape") {
      event.preventDefault();
      if (target.closest(".inspector")) payloadPane().focus();
      else focusWorkspaceRows();
      return;
    }
    if (editing !== search) return;
    if (event.key === "Escape") {
      event.preventDefault();
      focusWorkspaceRows();
    } else if (event.key === "Enter" || event.key === "ArrowDown") {
      if (workspace === "messages") flushRecordDraw();
      const rows = rowsForWorkspace();
      if (rows.length) { event.preventDefault(); focusRow(rows[0], rows); }
    }
    return;
  }
  if (useTuiKeys && event.key === "F" && target.matches("button.tree-leaf")) {
    event.preventDefault();
    if (!event.repeat) target.click();
    return;
  }
  if (useTuiKeys && !$("tree-actions").hidden && target.closest("#structured-payload, #tree-actions") && window.getSelection().isCollapsed) {
    const command = treeCommands.find(item => item.key === event.key);
    if (command) {
      event.preventDefault();
      if (!event.repeat) command.run();
      return;
    }
  }
  if (event.shiftKey && !["T", "N", "W", "L"].includes(event.key)) return;
  if (useTuiKeys && event.key === " " && target.matches("#records button")) {
    event.preventDefault();
    if (!event.repeat) target.previousElementSibling.click();
    return;
  }
  if (useTuiKeys && target.closest("#payload, #structured-payload") && navigatePayload(event)) return;
  if (useTuiKeys && (workspace === "topics" || workspace === "groups")) {
    const kind = workspace === "topics" ? "topic" : "group";
    const metrics = $(kind + "-metrics");
    if (target === metrics && navigatePartitions(event, kind)) return;
    if (event.key === "Tab" && target.matches("button[data-row][aria-current=true]") && !metrics.hidden) {
      event.preventDefault();
      metrics.focus();
      return;
    }
  }
  if (useTuiKeys && event.key === "Enter" && target.matches("button[data-row]")) {
    if (canEditInventory(workspace)) {
      event.preventDefault();
      if (!event.repeat) inventoryAction(workspace, 1, target);
      return;
    }
    if (workspace === "messages") {
      event.preventDefault();
      target.click();
      focusRecordPane();
      return;
    }
  }
  if (useTuiKeys && /^[1-6]$/.test(event.key)) {
    event.preventDefault();
    showWorkspace(workspaces[Number(event.key) - 1]);
    return;
  }
  if (!Object.hasOwn(rowMovement, event.key)) {
    const command = useTuiKeys && shortcutCommands().find(item => item.key === event.key);
    if (!command) return;
    event.preventDefault();
    if (!event.repeat) command.run();
    return;
  }
  if (!useTuiKeys && /^[jk]$/.test(event.key)) return;
  const fromRows = target.closest("button[data-row], [role=tab]") || target === document.body;
  const fromToolbar = target.closest("button") && !target.closest(".inspector");
  if (!fromRows && !fromToolbar) return;
  const rows = rowsForWorkspace();
  if (!rows.length) return;
  event.preventDefault();
  if (workspace === "messages" && $("follow-records").checked) {
    $("follow-records").checked = false;
    scheduleDraw();
  }
  moveRow(rows, rowMovement[event.key]);
  if (workspace === "messages" && $("records").contains(document.activeElement)) document.activeElement.click();
}

function toggleShortcuts() {
  const dialog = $("shortcuts");
  if (dialog.open) {
    dialog.close();
    return;
  }
  const content = $("shortcut-content");
  content.dataset.page = "commands";
  $("shortcuts-title").textContent = "Help & Commands";
  const entries = [
    ...workspaces.map((name, index) => action(String(index + 1), workspaceLabels[index], () => showWorkspace(name))),
    ...shortcutCommands(),
    ...(inspectorVisible() && !$("tree-actions").hidden ? treeCommands : []),
    action("?", "Keyboard shortcuts", showKeyboardReference),
    action("t", "Change theme", () => $("theme").focus()),
  ];
  if (workspace === "messages" && records.size) entries.push(action("", "Clear record buffer", clearRecords));
  const list = document.createElement("ul");
  list.className = "command-list";
  for (const command of entries) {
    const row = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.key = command.key;
    if (command.key && ($("tui-shortcuts").checked || command.key === "?")) button.append(keyHint(keyName(command.key), command.label));
    else button.textContent = command.label;
    button.onclick = () => {
      if (command.run !== showKeyboardReference) dialog.close();
      command.run();
    };
    row.append(button);
    list.append(row);
  }
  content.replaceChildren(list);
  dialog.showModal();
  list.querySelector("button").focus();
}

const workspaceLabels = ["Topics", "Consumer Groups", "Messages", "Clusters", "ACLs", "SCRAM Users"];

function showKeyboardReference() {
  const content = $("shortcut-content");
  content.dataset.page = "reference";
  $("shortcuts-title").textContent = "Keyboard shortcuts";
  const navigation = [
    ["Tab / Shift+Tab", "Move focus"], ["Enter / Esc", "Open, go back, or cancel"],
    ["/", "Search the current workspace"], [$("tui-shortcuts").checked ? "? / Ctrl+P" : "?", "Help & Commands"],
    ["↑ / ↓", "Move through rows"], ["PgUp / PgDn", "Move ten rows"],
    ["Home / End", "First or last row"],
  ];
  navigation.push(["← / →", "Switch workspaces on the tab bar"]);
  if ($("tui-shortcuts").checked) navigation.unshift(["1–6", "Switch workspaces"], ["j / k", "Move through rows"]);
  const sections = [["Navigation", navigation]];
  if ($("tui-shortcuts").checked) {
    sections.push([workspaceLabels[workspaces.indexOf(workspace)],
      shortcutCommands().map(({key, label}) => [keyName(key), label])]);
    if (workspace === "messages") sections.push(["Inspector", [
      ["Space / a / n", "Check record / check visible / uncheck all in the list"],
      ["w", "Compare checked records"], ["1 / 2", "Payloads / metadata in comparison"],
      ["← / →", "Previous / next comparison"], ["f", "Pin or unpin the left record in comparison"],
      ["v / V", "Load the left / right message in comparison"],
      ["Arrows / hjkl", "Scroll text or navigate the tree"], ["Enter", "Inspect record or return from Find"],
      ["o / O", "Expand / collapse immediate child branches in a tree"],
      ["r / R", "Expand / collapse the selected subtree"], ["+ / -", "Expand / collapse the entire tree"],
      ["n / N", "Next / previous match"], ["Alt+B", "Browse Protobuf files in Protobuf view"],
      ["Alt+M / T", "Protobuf fallback / override"],
      ["F / Enter", "Format the selected Protobuf bytes field"],
      ["s", "Toggle Remember in the field picker"],
      ["Ctrl+A / y", "Select the payload / copy the selection"],
      ["Alt+← → / Ctrl+← →", "Pan eight columns / half a pane"],
      ["d / Alt+H", "CSV delimiter / toggle header"],
    ]]);
    if (workspace === "topics" || workspace === "groups") sections.push(["Partitions", [
      ["Tab", "Open the selected row's partitions"], ["↑ ↓ / j k", "Select partition and chart"],
      ["c", "Consume selected partition"], ["Enter / z", "Zoom or restore partition details"],
    ]]);
    const forms = [["consume", "Consume"], ["schema-dialog", "Protobuf schema"], ["csv-columns-dialog", "CSV columns"]];
    if (canProduce) forms.push(["produce-dialog", "Produce"]);
    if (canAdmin) forms.push(["admin-dialog", "Administration"]);
    for (const [id, name] of forms) {
      const rows = Object.entries(modalKeys[id]).map(([key, [, label]]) => ["Alt+" + key.toUpperCase(), label]);
      if (id === "consume") rows.unshift(["a / n", "All / none outside text fields"], ["Space / Enter", "Toggle partition"],
        ["↑ ↓ / j k", "Move in partitions or change Start"]);
      if (id === "admin-dialog") rows.unshift(
        ["Alt+O", "Find a setting in Create topic, or focus Action"],
        ["Alt+F", "Filter topic info"],
        ["Alt+B", "Find a setting in Configure topic"],
        ["↑ ↓ / j k", "Move through setting results"],
        ["Enter / Alt+S", "Choose a setting"],
        ["Alt+V", "Focus the active value"],
        ["Alt+D", "Focus Use broker default, then Space to toggle"],
      );
      sections.push([name, rows]);
    }
  }
  content.replaceChildren();
  for (const [heading, rows] of sections) {
    const title = document.createElement("h3");
    title.textContent = heading;
    const list = document.createElement("dl");
    for (const [key, label] of rows) {
      const term = document.createElement("dt");
      const hint = document.createElement("kbd");
      hint.textContent = key;
      term.append(hint);
      const description = document.createElement("dd");
      description.textContent = label;
      list.append(term, description);
    }
    content.append(title, list);
  }
  $("shortcuts").querySelector("button").focus();
}

function drawShortcutGuide() {
  const guide = $("key-guide");
  const enabled = $("tui-shortcuts").checked;
  const terminal = document.documentElement.dataset.theme === "tui";
  const primary = {topics: "ch", groups: "a", messages: "cm", clusters: "c", acls: "r", scram: "r"};
  const content = document.createDocumentFragment();
  if (terminal && (workspace === "topics" || workspace === "groups")) {
    content.append(keyHint("Enter", "Open"));
    if (enabled) content.append(keyHint("Tab", "Partitions"));
  }
  for (const {key, label} of shortcutCommands(null)) {
    if (key !== "/" && !enabled) continue;
    if (key !== "/" && !terminal && !primary[workspace].includes(key)) continue;
    // Inspector commands are labeled in their own pane.
    if (terminal && workspace === "messages" && key !== "Escape" && !"/cpxfibzw".includes(key)) continue;
    const button = document.createElement("button");
    button.type = "button";
    button.append(keyHint(keyName(key), label));
    // Capture before the pointer moves focus, so a shortcut and a click
    // always target the same row, even if the next sample removes it.
    let origin;
    button.onpointerdown = () => { origin = document.activeElement; };
    button.onmousedown = event => event.preventDefault();
    button.onclick = event => {
      const command = shortcutCommands(event.detail ? origin : document.activeElement).find(item => item.key === key);
      origin = null;
      command?.run();
    };
    content.append(button);
  }
  content.append(keyHint(enabled ? "↑ ↓ / j k" : "↑ ↓", "Move"));
  guide.replaceChildren(content);
}

function keyHint(key, label) {
  const hint = document.createElement("span");
  const badge = document.createElement("kbd");
  badge.textContent = key;
  hint.append(badge, document.createTextNode(" " + label));
  return hint;
}

function displayPreferences() {
  try {
    const stored = localStorage.getItem("katui-theme");
    const compact = stored === "terminal" || (!stored && localStorage.getItem("katui-layout") === "console");
    return {theme: compact ? "tui" : stored || "midnight", shortcuts: localStorage.getItem("katui-tui-shortcuts") !== "off"};
  } catch {
    return {theme: "midnight", shortcuts: true};
  }
}

function initKeyboard() {
  for (const kind of ["topic", "group"]) $(kind + "-zoom").onclick = () => zoomCatalog(kind);
  for (const [index, name] of workspaces.entries()) {
    const tab = $(name + "-tab");
    const hint = document.createElement("kbd");
    hint.className = "tab-key";
    hint.setAttribute("aria-hidden", "true");
    hint.textContent = index + 1;
    tab.prepend(hint);
    tab.onclick = () => showWorkspace(name);
    tab.onkeydown = event => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const count = workspaces.length;
      const targets = {ArrowLeft: (index + count - 1) % count, ArrowRight: (index + 1) % count};
      if (!Object.hasOwn(targets, event.key)) return;
      event.preventDefault();
      showWorkspace(workspaces[targets[event.key]]);
    };
  }
  const preferences = displayPreferences();
  const shortcuts = $("tui-shortcuts");
  shortcuts.checked = preferences.shortcuts;
  const keyed = [...document.querySelectorAll("[aria-keyshortcuts]")].filter(el =>
    !el.closest("dialog") && !["/", "Shift+/"].includes(el.getAttribute("aria-keyshortcuts")));
  const bindings = keyed.map(el => [el, el.getAttribute("aria-keyshortcuts")]);
  bindings.push([$("toggle-color"), ","], [$("topic-consumers"), "g"], [$("copy"), "."],
    [$("download-payload"), "s"], [$("csv-delimiter"), "d"], [$("csv-header"), "Alt+h"], [$("csv-columns-open"), "o"]);
  const updateShortcuts = () => {
    document.documentElement.dataset.tuiShortcuts = shortcuts.checked ? "on" : "off";
    for (const id of Object.keys(modalKeys)) updateDialogHints($(id));
    for (const [control, keys] of bindings) {
      if (shortcuts.checked) control.setAttribute("aria-keyshortcuts", keys);
      else control.removeAttribute("aria-keyshortcuts");
    }
    drawShortcutGuide();
  };
  shortcuts.onchange = () => {
    try { localStorage.setItem("katui-tui-shortcuts", shortcuts.checked ? "on" : "off"); } catch {}
    updateShortcuts();
    $(workspace + "-tab").focus({preventScroll: true});
  };
  for (const bindings of Object.values(modalKeys)) {
    for (const [key, [id, , mode]] of Object.entries(bindings)) {
      if (!mode) $(id).dataset.alt = key;
    }
  }
  updateConsumeHints();
  updateShortcuts();
  document.addEventListener("keydown", handleWorkspaceKey);
  $("help-button").onmousedown = event => event.preventDefault();
  $("help-button").onclick = toggleShortcuts;
  const theme = $("theme");
  if ([...theme.options].some(option => option.value === preferences.theme)) theme.value = preferences.theme;
  const applyTheme = () => {
    document.documentElement.dataset.theme = theme.value;
    drawShortcutGuide();
    drawTopicDetails();
    drawGroupDetails();
  };
  theme.onchange = () => {
    try { localStorage.setItem("katui-theme", theme.value); } catch {}
    applyTheme();
    $(workspace + "-tab").focus({preventScroll: true});
  };
  applyTheme();
}
