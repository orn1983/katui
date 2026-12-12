"use strict";

const $ = id => document.getElementById(id);
const workspaces = ["topics", "groups", "messages", "clusters", "acls", "scram"];
function makeSessionID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}
const session = makeSessionID();
let workspace = "topics";
let catalog = [];
let selectedTopic = "";
let topic = "";
let stream;
function showWorkspace(name) {
  if (workspace !== name) {
    workspace = name;
    for (const workspaceName of workspaces) {
      const active = workspaceName === name;
      $(workspaceName + "-panel").hidden = !active;
      const tab = $(workspaceName + "-tab");
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
    }
    window.scrollTo(0, 0);
  }
  const tab = $(name + "-tab");
  tab.focus({preventScroll: true});
  tab.scrollIntoView({block: "nearest", inline: "nearest"});
  loadInventory(name);
  if (name === "clusters") loadProfileLinks();
  drawShortcutGuide();
}

function span(text, css = "") {
  const el = document.createElement("span");
  el.textContent = text;
  el.className = css;
  return el;
}

function drawTopics() {
  const filter = $("filter").value.toLowerCase();
  const visible = $("internal-topics").checked ? catalog : catalog.filter(item => !item.internal);
  const items = visible.filter(item => item.name.toLowerCase().includes(filter));
  $("topic-count").textContent = items.length + " / " + visible.length;
  drawCatalogRows("topics", "filter", items, selectedTopic, (button, item) => {
    const health = item.critical ? "critical" : item.affected ? "degraded" : "";
    const isr = item.complete ? item.in_sync + "/" + item.replicas : "?";
    button.append(span(item.name, "ellipsis"), span(item.partitions.length), span(isr, health),
      span(item.complete ? item.affected : item.affected ? "≥" + item.affected : "?", health));
  }, name => {
    if (selectedTopic !== name) $("produce-outcome").hidden = true;
    selectedTopic = name;
    drawTopicDetails();
    watchDetails();
  });
}

function drawTopicDetails() {
  const item = catalog.find(item => item.name === selectedTopic);
  $("topic-details").hidden = !item;
  $("topic-details-empty").hidden = !!item;
  if (!item) return;
  $("selected-topic").textContent = item.name;
  $("selected-partition-count").textContent = item.partitions.length;
  drawPartitionSample("topic", topicDetail?.name === selectedTopic ? topicDetail : null);
}

async function openMessages() {
  if ($("topic-details").hidden || readerBusy) return false;
  const chosenTopic = selectedTopic;
  if (topic !== chosenTopic) {
    if (activeReaderStates.has(readerState) && !await readerCommand("stop")) return false;
    readerID = 0;
    setReaderState("IDLE");
    topic = chosenTopic;
    $("topic-name").textContent = topic;
    $("browse-topics").hidden = true;
    updatePartitions(false);
    clearRecords();
  }
  showWorkspace("messages");
  if (!$("tail").disabled) $("tail").focus();
  return true;
}

function updatePartitions(preserve = true) {
  const select = $("partition");
  if (activeReaderStates.has(readerState)) return;
  const partitions = catalog.find(item => item.name === topic)?.partitions.map(String) || [];
  if (partitions.length !== select.length || partitions.some((id, i) => select.options[i].value !== id)) {
    const previous = select.value;
    const options = document.createDocumentFragment();
    for (const id of partitions) options.append(new Option(id, id));
    select.replaceChildren(options);
    if (preserve && partitions.includes(previous)) select.value = previous;
  }
  if (!preserve && select.length) select.selectedIndex = 0;
  updateReaderControls();
}

function connect() {
  if (stream) {
    stream.close();
    resetStreamSchema();
  }
  const source = new EventSource("./events?" + new URLSearchParams({session}));
  stream = source;
  source.onopen = () => {
    if (stream !== source) return;
    $("connection").textContent = "Connected";
    $("reconnect").hidden = true;
    if (selectedTopic || selectedGroup) watchDetails();
  };
  source.onerror = () => {
    if (stream !== source) return;
    $("connection").textContent = source.readyState === EventSource.CLOSED ? "Disconnected" : "Reconnecting…";
    $("reconnect").hidden = source.readyState !== EventSource.CLOSED;
    resetStreamSchema();
    if (activeReaderStates.has(readerState)) {
      setReaderState("INTERRUPTED", "The event stream disconnected. Start a new reader to continue.");
      updatePartitions();
    }
  };
  source.addEventListener("monitor", event => {
    if (stream !== source) return;
    receiveMonitoring(JSON.parse(event.data));
  });
  source.addEventListener("records", event => {
    if (stream !== source) return;
    receiveRecords(JSON.parse(event.data));
  });
}

$("filter").oninput = drawTopics;
$("group-filter").oninput = drawGroups;
$("internal-topics").onchange = drawTopics;
$("reconnect").onclick = () => {
  $("connection").textContent = "Connecting…";
  $("reconnect").hidden = true;
  connect();
};
$("browse-topics").onclick = () => showWorkspace("topics");
$("open-messages").onclick = openMessages;
initRecords();
initInventory();
initProduce();
initPayload();
initAdmin();
initSchema();
initRateCharts();
initNativeTerminal();
initKeyboard();
drawTopics();
drawGroups();
connect();
