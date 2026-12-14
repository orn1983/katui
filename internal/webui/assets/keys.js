"use strict";

const rowLists = {topics: "topics", groups: "groups", messages: "records", clusters: "cluster-picker"};
const filterFields = {topics: "filter", groups: "group-filter", messages: "record-filter"};
const rowMovement = {
  ArrowUp: -1, k: -1, ArrowDown: 1, j: 1, PageUp: -10, PageDown: 10, Home: -Infinity, End: Infinity,
};

function action(key, label, run) {
  return {key, label, run};
}

function shortcutCommands(origin = document.activeElement) {
  const catalogRow = (workspace === "topics" || workspace === "groups") &&
    origin?.parentElement === $(workspace) && origin.matches("button[data-row]") ? origin : null;
  const commands = [
    action("/", workspace === "messages" ? "Search records / payload" : "Search", searchWorkspace),
  ];
  if (workspace === "topics") {
    commands.push(action("h", "Internal topics", () => $("internal-topics").click()),
      action("c", "Consume", () => consumeFromTopics(catalogRow)));
    if (canProduce) commands.push(action("p", "Produce", () => actOnCatalogRow(catalogRow, openProduce)));
    if (canAdmin) commands.push(
      action("n", "Create topic", () => $("topic-create").click()),
      action("a", "Manage topic", () => actOnCatalogRow(catalogRow, name => openAdmin(topicActions, name))),
      action("d", "Delete topic", () => actOnCatalogRow(catalogRow, name => openAdmin(topicActions, name, null, "topic-delete"))),
    );
  } else if (workspace === "groups" && canAdmin) {
    commands.push(action("a", "Manage group", () => actOnCatalogRow(catalogRow, name => openAdmin(groupActions, name))));
  } else if (workspace === "messages") {
    commands.push(
      action("c", "Consume options", openConsume),
      action("p", "Pause / previous match", () => {
        if (!$("payload-finder").hidden && document.activeElement.closest(".inspector")) movePayloadMatch(-1);
        else $("pause").click();
      }),
      action("n", "Next payload match", () => movePayloadMatch(1)),
      action("x", "Stop", () => { if (activeReaderStates.has(readerState)) $("tail").click(); }),
      action("f", "Follow newest", () => $("follow-records").click()),
      action("i", "Switch records / inspector", focusRecordPane),
      action("b", "Focus records", () => {
        if (!$("messages-panel").querySelector(".inspector").contains(document.activeElement)) return;
        focusRecordPane();
      }),
      action("z", "Zoom pane", zoomRecordPane),
      action("m", "Change payload view", nextPayloadView),
      action(",", "Toggle color", () => $("toggle-color").click()),
      action("u", "Protobuf schema", openSchema),
      action("T", "Protobuf type", () => {
        const view = $("payload-view");
        if (!view.value.startsWith("proto")) {
          view.value = "proto";
          view.dispatchEvent(new Event("change"));
        }
        $("proto-override").focus();
      }),
      action("g", "Copy raw", copyRawPayload),
      action(".", "Copy view", () => $("copy").click()),
      action("s", "Download value", () => { if (!$("download-payload").hidden) $("download-payload").click(); }),
      action("w", "Pin / compare", () => $("compare-record").click()),
      action("Escape", "Back", backFromMessages),
    );
  } else if (inventories.has(workspace)) {
    commands.push(action("r", "Reload", () => loadInventory(workspace, true)));
    if (canAdmin && (workspace === "acls" || workspace === "scram")) commands.push(
      action("n", "Add", () => inventoryAction(workspace, 0)),
      action("e", workspace === "scram" ? "Rotate password" : "Edit", () => inventoryAction(workspace, 1, origin)),
      action("d", workspace === "scram" ? "Revoke credential" : "Delete", () => inventoryAction(workspace, 2, origin)),
    );
  }
  if (workspace === "clusters") commands.push(action("c", "Connect to focused profile", () => {
    const row = origin?.matches("#cluster-picker button") ? origin :
      $("cluster-picker").querySelector('button[data-row][tabindex="0"]');
    if (row?.hasAttribute("aria-current")) row.focus();
    else row?.click();
  }));
  return commands;
}

function keyName(key) {
  return key === "Escape" ? "Esc" : key;
}

function searchWorkspace() {
  if (workspace === "messages" && document.activeElement.closest(".inspector") && !$("find-payload").disabled) {
    openPayloadSearch();
  } else {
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

async function consumeFromTopics(catalogRow) {
  const row = catalogActionRow(catalogRow, true);
  if (!row) return;
  row.click();
  if (await openMessages()) openConsume();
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

function focusWorkspaceRows() {
  const rows = rowsForWorkspace();
  if (rows.length) focusRow(rows.find(row => row.getAttribute("aria-current") === "true") || rows[0], rows);
  else $(workspace + "-tab").focus();
}

function focusRecordPane() {
  const message = $("messages-panel");
  const inspector = message.querySelector(".inspector");
  const inInspector = inspector.contains(document.activeElement);
  if (message.dataset.zoom) message.dataset.zoom = inInspector ? "records" : "inspector";
  if (inInspector) {
    const rows = rowsForWorkspace();
    if (rows.length) focusRow(rows.find(row => row.getAttribute("aria-current") === "true") || rows[0], rows);
    else $("record-filter").focus();
  } else {
    const view = $("payload").hidden ? $("structured-payload") : $("payload");
    (view.hidden ? $("payload-view") : view).focus();
  }
}

function zoomRecordPane() {
  const panel = $("messages-panel");
  if (panel.dataset.zoom) {
    delete panel.dataset.zoom;
    return;
  }
  panel.dataset.zoom = panel.querySelector(".inspector").contains(document.activeElement) ? "inspector" : "records";
}

function backFromMessages() {
  if ($("messages-panel").dataset.zoom) {
    delete $("messages-panel").dataset.zoom;
  } else {
    showWorkspace("topics");
  }
}

function nextPayloadView() {
  const view = $("payload-view");
  view.selectedIndex = (view.selectedIndex + 1) % view.options.length;
  view.dispatchEvent(new Event("change"));
}

const modalKeys = {
  consume: {
    p: ["consume-partitions", "Partitions"], s: ["consume-start", "Start"], c: ["consume-submit", "Start consuming"],
  },
  "produce-dialog": {
    p: ["produce-partition", "Partition"], k: ["produce-key", "Key"], f: ["produce-type", "Format"],
    v: ["produce-value", "Value"], h: ["add-header", "Add header"], u: ["produce-schema", "Protobuf schema"],
    r: ["produce-review", "Review"], a: ["produce-send", "Send record"],
  },
  "admin-dialog": {r: ["admin-review", "Review"], a: ["admin-apply", "Apply"]},
  "schema-dialog": {b: ["schema-files", "Browse files"], i: ["schema-folder", "Import folder"], l: ["schema-load", "Load schema"]},
};

function handleWorkspaceKey(event) {
  if (event.defaultPrevented || event.isComposing || event.metaKey) return;
  const target = event.target;
  const modal = [...document.querySelectorAll("dialog[open]")].at(-1);
  const paletteKey = event.ctrlKey && !event.altKey && event.key.toLowerCase() === "p";
  if (paletteKey && (!modal || modal.id === "shortcuts")) {
    event.preventDefault();
    if (modal) modal.close();
    else toggleShortcuts();
    return;
  }
  if (event.ctrlKey) return;
  if (modal) {
    if (event.key === "?" && modal.id === "shortcuts" && !event.altKey) {
      event.preventDefault();
      if ($("shortcut-content").dataset.page === "reference") modal.close();
      else showKeyboardReference();
    } else if (modal.id === "shortcuts" && $("shortcut-content").dataset.page === "commands" && !event.altKey) {
      const choices = [...$("shortcut-content").querySelectorAll("button[data-key]")];
      const active = choices.indexOf(document.activeElement);
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        const next = active + (event.key === "ArrowDown" ? 1 : -1);
        choices[Math.max(0, Math.min(choices.length - 1, next))]?.focus();
      } else if ($("tui-shortcuts").checked) {
        const choice = choices.find(button => button.dataset.key === event.key);
        if (choice) {
          event.preventDefault();
          choice.click();
        }
      }
    } else if ($("tui-shortcuts").checked && event.altKey && !event.shiftKey) {
      const key = /^Key[A-Z]$/.test(event.code) ? event.code.slice(3).toLowerCase() : event.key.toLowerCase();
      const binding = modalKeys[modal.id]?.[key];
      const control = binding && $(binding[0]);
      if (control && !control.disabled && !control.closest("[hidden]")) {
        event.preventDefault();
        if (control.matches('button, input[type="file"]')) control.click();
        else control.focus();
      }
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
  if (event.altKey) return;
  if (!textEntry && event.key === "/") {
    event.preventDefault();
    searchWorkspace();
    return;
  }
  const editing = textEntry || (event.key !== "," && target.closest("select"));
  if (editing) {
    if (editing !== search || event.shiftKey) return;
    if (event.key === "Escape") {
      event.preventDefault();
      focusWorkspaceRows();
    } else if (event.key === "Enter" || event.key === "ArrowDown") {
      const rows = rowsForWorkspace();
      if (rows.length) { event.preventDefault(); focusRow(rows[0], rows); }
    }
    return;
  }
  if (event.shiftKey && event.key !== "T") return;
  const useTuiKeys = $("tui-shortcuts").checked;
  if (useTuiKeys && /^[1-6]$/.test(event.key)) {
    event.preventDefault();
    showWorkspace(workspaces[Number(event.key) - 1]);
    return;
  }
  if (!Object.hasOwn(rowMovement, event.key)) {
    const command = useTuiKeys && shortcutCommands().find(item => item.key === event.key);
    if (!command) return;
    event.preventDefault();
    command.run();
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
    action("?", "Keyboard shortcuts", showKeyboardReference),
    action("t", "Change theme", () => $("theme").focus()),
  ];
  const list = document.createElement("ul");
  list.className = "command-list";
  for (const command of entries) {
    const row = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.key = command.key;
    if ($("tui-shortcuts").checked || command.key === "?") button.append(keyHint(keyName(command.key), command.label));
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
    ["/", "Search the current workspace"], ["? / Ctrl+P", "Help & Commands"],
    ["↑ / ↓", "Move through rows"], ["PgUp / PgDn", "Move ten rows"],
    ["Home / End", "First or last row"],
  ];
  if ($("tui-shortcuts").checked) navigation.unshift(["1–6", "Switch workspaces"], ["j / k", "Move through rows"]);
  const sections = [["Navigation", navigation]];
  if ($("tui-shortcuts").checked) {
    sections.push([workspaceLabels[workspaces.indexOf(workspace)],
      shortcutCommands().map(({key, label}) => [keyName(key), label])]);
    const forms = [["consume", "Consume"], ["schema-dialog", "Protobuf schema"]];
    if (canProduce) forms.push(["produce-dialog", "Produce"]);
    if (canAdmin) forms.push(["admin-dialog", "Administration"]);
    for (const [id, name] of forms) sections.push([name,
      Object.entries(modalKeys[id]).map(([key, [, label]]) => ["Alt+" + key.toUpperCase(), label])]);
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
  const tuiKeys = $("tui-shortcuts").checked;
  const compact = document.documentElement.dataset.theme === "tui";
  const content = document.createDocumentFragment();
  const search = workspace === "messages" ? "Search records" : "Search";
  const commands = [action("/", search, () => filterForWorkspace()?.focus())];
  if (tuiKeys) {
    const primaryKeys = {topics: "ch", groups: "a", messages: "cm", clusters: "c", acls: "r", scram: "r"};
    commands.push(...shortcutCommands(null).filter(command => command.key !== "/" &&
      (compact || primaryKeys[workspace].includes(command.key))));
  }
  for (const command of commands) {
    const button = document.createElement("button");
    button.type = "button";
    button.append(keyHint(keyName(command.key), command.label));
    button.onclick = command.run;
    content.append(button);
  }
  content.append(keyHint(tuiKeys ? "↑ ↓ / j k" : "↑ ↓", "Move"));
  if (compact) {
    for (const [key, label] of [["← / →", "Tabs"], ["PgUp / PgDn", "Page"],
      ["Home / End", "First / last"], ["Enter", "Open"], ["Tab / Shift+Tab", "Focus"]]) {
      content.append(keyHint(key, label));
    }
  }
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
  const updateShortcuts = () => {
    document.documentElement.dataset.tuiShortcuts = shortcuts.checked ? "on" : "off";
    if (shortcuts.checked) $("toggle-color").setAttribute("aria-keyshortcuts", ",");
    else $("toggle-color").removeAttribute("aria-keyshortcuts");
    for (const [index, name] of workspaces.entries()) {
      const tab = $(name + "-tab");
      if (shortcuts.checked) tab.setAttribute("aria-keyshortcuts", String(index + 1));
      else tab.removeAttribute("aria-keyshortcuts");
    }
    drawShortcutGuide();
  };
  shortcuts.onchange = () => {
    try { localStorage.setItem("katui-tui-shortcuts", shortcuts.checked ? "on" : "off"); } catch {}
    updateShortcuts();
    $(workspace + "-tab").focus({preventScroll: true});
  };
  updateShortcuts();
  document.addEventListener("keydown", handleWorkspaceKey);
  for (const [id, shortcuts] of Object.entries(modalKeys)) {
    const guide = document.createElement("p");
    guide.className = "dialog-keys";
    const items = Object.entries(shortcuts).map(([key, [, label]]) => "Alt+" + key.toUpperCase() + " " + label);
    guide.textContent = [...items, "Esc Close", "Tab Focus"].join("  ·  ");
    $(id).querySelector(".pane-head").after(guide);
  }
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
