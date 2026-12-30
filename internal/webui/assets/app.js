"use strict";

const $ = id => document.getElementById(id);
const workspaces = ["topics", "groups", "messages", "clusters", "acls", "scram"];
function makeSessionID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}
const session = makeSessionID();
let workspace = "topics";
const backTo = {clusters: "topics", messages: "topics"};
let catalog = [];
let selectedTopic = "";
let topic = "";
let stream;
let hostedSession;

function messagesEmpty() {
  return !records.size && !readerBusy && !pendingRead && !activeReaderStates.has(readerState);
}

function showWorkspace(name, consumerTopic = "") {
  if (name === "messages" && workspace !== name && messagesEmpty()) {
    const target = (workspace === "topics" && selectedTopic) || topic || selectedTopic;
    if (target && catalog.some(item => item.name === target)) return openMessages(target);
  }
  activateWorkspace(name, consumerTopic);
}

function activateWorkspace(name, consumerTopic = "") {
  if (name === "groups" && groupTopic !== consumerTopic) {
    groupTopic = consumerTopic;
    selectedGroup = "";
    $("group-filter").value = "";
    if (workspace === name) {
      watchDetails();
      drawGroups();
      drawGroupDetails();
    }
  }
  if (workspace !== name) {
    if (Object.hasOwn(backTo, name)) backTo[name] = workspace;
    if (workspace === "topics" || workspace === "groups") delete $(workspace + "-panel").dataset.zoom;
    workspace = name;
    watchDetails();
    for (const workspaceName of workspaces) {
      const active = workspaceName === name;
      $(workspaceName + "-panel").hidden = !active;
      const tab = $(workspaceName + "-tab");
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
    }
    drawOverview();
    if (name === "messages") drawInspector(records.get(selectedRecord));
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

// Keep the full Kafka name on hover when a narrow toolbar shortens it.
function showName(id, name) {
  const heading = $(id);
  if (heading.textContent !== name) heading.textContent = name;
  if (heading.title !== name) heading.title = name;
}

function drawTopicDetails() {
  const item = catalog.find(item => item.name === selectedTopic);
  $("topic-details").hidden = !item;
  $("topic-details-empty").hidden = !!item;
  if (!item) {
    delete $("topics-panel").dataset.zoom;
    topicDetail = null;
    return;
  }
  showName("selected-topic", item.name);
  $("selected-partition-count").textContent = item.partitions.length;
  // Partition IDs are ready with the catalog. Navigation and Consume can use
  // them immediately, even before the selected snapshot reaches this tab.
  topicDetail = overview.topic_detail?.name === item.name ? overview.topic_detail : {
    name: item.name, partitions: item.partitions.map(id => ({topic: item.name, id})),
  };
  drawPartitionSample("topic", topicDetail);
}

async function openMessages(chosenTopic = selectedTopic, {consume = false, partition = null} = {}) {
  if (!catalog.some(item => item.name === chosenTopic) || readerBusy) return false;
  if (topic !== chosenTopic) {
    if (activeReaderStates.has(readerState) && !await readerCommand("stop")) return false;
    readerID = 0;
    setReaderState("IDLE");
    topic = chosenTopic;
    $("consume-partitions").replaceChildren();
    showName("topic-name", topic);
    $("browse-topics").hidden = true;
    updatePartitions(false);
    clearRecords();
    restoreTopicSchema();
  }
  activateWorkspace("messages");
  if (partition !== null) {
    if (![...$("partition").options].some(option => option.value === String(partition))) return false;
    $("partition").value = String(partition);
  }
  if (consume || partition !== null || messagesEmpty()) {
    $("consume-options").focus();
    openConsume(partition);
  } else if (!$("tail").disabled) $("tail").focus();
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
    watchDetails();
  };
  source.onerror = () => {
    if (stream !== source) return;
    hostedSession?.checkSession();
    $("connection").textContent = source.readyState === EventSource.CLOSED ? "Disconnected" : "Reconnecting…";
    $("reconnect").hidden = source.readyState !== EventSource.CLOSED;
    resetStreamSchema();
    if (pendingRead || activeReaderStates.has(readerState)) {
      pendingRead = null;
      setReaderState("INTERRUPTED", "The event stream disconnected. Start a new reader to continue.");
      updatePartitions();
    }
  };
  source.addEventListener("monitor", event => {
    if (stream !== source) return;
    receiveMonitoring(JSON.parse(event.data));
    if (!schemaKey) restoreTopicSchema();
  });
  source.addEventListener("records", event => {
    if (stream !== source) return;
    receiveRecords(JSON.parse(event.data));
  });
}

$("filter").oninput = drawTopics;
$("group-filter").oninput = drawGroups;
$("internal-topics").onchange = () => { drawTopics(); drawShortcutGuide(); };
$("topic-sort").onchange = drawTopics;
$("group-sort").onchange = drawGroups;
setInterval(refreshSampleAges, 1000);
$("reconnect").onclick = () => {
  $("connection").textContent = "Connecting…";
  $("reconnect").hidden = true;
  connect();
};
$("browse-topics").onclick = () => showWorkspace("topics");
$("open-messages").onclick = () => openMessages();
$("topic-consumers").onclick = () => showWorkspace("groups", selectedTopic);
$("all-groups").onclick = () => showWorkspace("groups");
$("back-to-topic").onclick = () => { showWorkspace("topics"); focusWorkspaceRows(); };
initRecords();
initInventory();
initProduce();
initPayload();
initAdmin();
initSchema();
initRateCharts();
initKeyboard();
drawTopics();
drawGroups();
if (location.pathname.startsWith("/workspace/")) {
  import("/hosted.js").then(module => module.startWorkspace()).then(current => {
    if (!current) return;
    hostedSession = current;
    connect();
  }).catch(() => {
    $("connection").textContent = "Could not verify session";
    $("reconnect").hidden = false;
    $("reconnect").onclick = () => location.replace("/");
  });
} else {
  connect();
}
