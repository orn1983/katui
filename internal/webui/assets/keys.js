"use strict";

const rowLists = {topics: "topics", groups: "groups", messages: "records", clusters: "cluster-picker"};
const filterFields = {topics: "filter", groups: "group-filter", messages: "record-filter"};
const rowMovement = {
  ArrowUp: -1, k: -1, ArrowDown: 1, j: 1, PageUp: -10, PageDown: 10, Home: -Infinity, End: Infinity,
};

function action(key, label, run) {
  return {key, label, run};
}

function shortcutCommands() {
  const commands = [
    action("/", workspace === "messages" ? "Search records / payload" : "Filter", () => {
      if (workspace === "messages" && document.activeElement.closest(".inspector")) openPayloadSearch();
      else filterForWorkspace()?.focus();
    }),
  ];
  if (workspace === "topics") {
    commands.push(action("h", "Internal topics", () => $("internal-topics").click()),
      action("c", "Consume", openMessages));
    if (canProduce) commands.push(action("p", "Produce", openProduce));
    if (canAdmin) commands.push(
      action("n", "Create topic", () => $("topic-create").click()),
      action("a", "Manage topic", () => $("topic-manage").click()),
      action("d", "Delete topic", () => openAdmin(topicActions, selectedTopic, null, "topic-delete")),
    );
  } else if (workspace === "groups" && canAdmin) {
    commands.push(action("a", "Manage group", () => $("group-manage").click()));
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
      action("i", "Records / inspector", focusRecordPane),
      action("z", "Zoom pane", zoomRecordPane),
      action("m", "Change payload view", nextPayloadView),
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
      action("e", workspace === "scram" ? "Rotate password" : "Edit", () => inventoryAction(workspace, 1)),
      action("d", workspace === "scram" ? "Revoke credential" : "Delete", () => inventoryAction(workspace, 2)),
    );
  }
  if (workspace === "clusters") commands.push(action("c", "Connect to focused profile", () => {
    if (document.activeElement.matches("#cluster-picker button")) document.activeElement.click();
  }));
  return commands;
}

function keyName(key) {
  return key === "Escape" ? "Esc" : key;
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
  for (const sibling of rows) sibling.tabIndex = sibling === row ? 0 : -1;
  row.focus();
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
  consume: {c: "consume-submit"},
  "produce-dialog": {r: "produce-review", a: "produce-send", u: "produce-schema"},
  "admin-dialog": {r: "admin-review", a: "admin-apply"},
  "schema-dialog": {l: "schema-load"},
};

function handleWorkspaceKey(event) {
  if (nativeActive) return;
  if (event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey) return;
  const target = event.target;
  const modal = [...document.querySelectorAll("dialog[open]")].at(-1);
  if (modal) {
    if (event.key === "?" && modal.id === "shortcuts" && !event.altKey) {
      event.preventDefault();
      modal.close();
    } else if (event.altKey && !event.shiftKey) {
      const key = /^Key[A-Z]$/.test(event.code) ? event.code.slice(3).toLowerCase() : event.key.toLowerCase();
      const id = modalKeys[modal.id]?.[key];
      const button = id && $(id);
      if (button && !button.disabled && !button.closest("[hidden]")) {
        event.preventDefault();
        button.click();
      }
    }
    return;
  }

  const search = filterForWorkspace();
  const editing = target.closest("input:not([type=checkbox]), select, textarea, [contenteditable]");
  if (editing) {
    if (editing !== search || event.altKey || event.shiftKey) return;
    if (event.key === "Escape") {
      event.preventDefault();
      if (search.value) {
        search.value = "";
        search.dispatchEvent(new Event("input"));
      } else {
        $(workspace + "-tab").focus();
      }
    } else if (event.key === "ArrowDown") {
      const rows = rowsForWorkspace();
      if (rows.length) { event.preventDefault(); focusRow(rows[0], rows); }
    }
    return;
  }
  if (event.altKey) return;
  if (event.key === "?") {
    event.preventDefault();
    toggleShortcuts();
    return;
  }
  if (event.shiftKey && event.key !== "T") return;
  if (/^[1-6]$/.test(event.key)) {
    event.preventDefault();
    showWorkspace(workspaces[Number(event.key) - 1]);
    return;
  }
  const command = shortcutCommands().find(item => item.key === event.key);
  if (command) {
    event.preventDefault();
    command.run();
    return;
  }
  if (!Object.hasOwn(rowMovement, event.key)) return;
  if (!target.closest("button[data-row], [role=tab]") && target !== document.body) return;
  const rows = rowsForWorkspace();
  if (!rows.length) return;
  event.preventDefault();
  const current = rows.indexOf(document.activeElement);
  const index = current < 0 && Number.isFinite(rowMovement[event.key]) ? 0 :
    Math.max(0, Math.min(rows.length - 1, current + rowMovement[event.key]));
  focusRow(rows[index], rows);
}

function toggleShortcuts() {
  const dialog = $("shortcuts");
  if (dialog.open) {
    dialog.close();
    return;
  }
  const rows = [
    ["1–6", "Switch workspaces"], ["← / →", "Move between tabs"],
    ["↑ / ↓ · j / k", "Move through rows"], ["PgUp / PgDn", "Move ten rows"],
    ["Home / End", "First or last row"], ["Enter", "Open or select the focused row"],
    ["Tab / Shift+Tab", "Move focus"], ["?", "Open or close shortcut help"],
    ...shortcutCommands().map(({key, label}) => [keyName(key), label]),
  ];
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
  $("shortcut-content").replaceChildren(list);
  dialog.showModal();
}

function drawShortcutGuide() {
  const guide = $("key-guide");
  guide.hidden = nativeActive || document.documentElement.dataset.theme !== "tui";
  if (guide.hidden) return;
  const content = document.createDocumentFragment();
  for (const [key, label] of [["← / →", "Tabs"], ["↑ ↓ / j k", "Move"], ["PgUp / PgDn", "Page"],
    ["Home / End", "First / last"], ["Enter", "Open"], ["Tab / Shift+Tab", "Focus"]]) {
    content.append(keyHint(key, label));
  }
  for (const command of [...shortcutCommands(), action("?", "Help", toggleShortcuts)]) {
    const button = document.createElement("button");
    button.type = "button";
    button.append(keyHint(keyName(command.key), command.label));
    button.onclick = command.run;
    content.append(button);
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
  document.addEventListener("keydown", handleWorkspaceKey);
  for (const [id, shortcuts] of Object.entries(modalKeys)) {
    const guide = document.createElement("p");
    guide.className = "dialog-keys";
    const items = Object.entries(shortcuts).map(([key, target]) => "Alt+" + key.toUpperCase() + " " + $(target).textContent);
    guide.textContent = [...items, "Esc Close", "Tab Focus"].join("  ·  ");
    $(id).querySelector(".pane-head").after(guide);
  }
  $("help-button").onclick = () => {
    if (nativeActive) nativeSend({kind: "key", key: "p", ctrl: true});
    else toggleShortcuts();
  };
  const theme = $("theme");
  const readTheme = () => {
    try { return localStorage.getItem("katui-theme") || (localStorage.getItem("katui-layout") === "console" ? "tui" : "midnight"); }
    catch { return "midnight"; }
  };
  const stored = readTheme();
  if ([...theme.options].some(option => !option.disabled && option.value === stored)) theme.value = stored;
  const applyTheme = () => {
    document.documentElement.dataset.theme = theme.value;
    if (theme.value === "terminal") {
      showNativeTerminal();
      return;
    }
    if (nativeActive) returnToWeb();
    drawShortcutGuide();
    drawTopicDetails();
    drawGroupDetails();
  };
  theme.onchange = () => {
    try { localStorage.setItem("katui-theme", theme.value); } catch {}
    applyTheme();
    if (!nativeActive) $(workspace + "-tab").focus({preventScroll: true});
  };
  applyTheme();
}
