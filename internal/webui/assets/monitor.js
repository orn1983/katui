"use strict";

let groupCatalog = [];
let selectedGroup = "";
let topicDetail;
let groupDetail;
let watchPending = Promise.resolve();
const integerFormat = new Intl.NumberFormat();
const rateFormat = new Intl.NumberFormat(undefined, {maximumFractionDigits: 2});

function watchDetails() {
  const source = stream;
  watchPending = watchPending.then(async () => {
    if (source !== stream || source.readyState !== EventSource.OPEN) return;
    const response = await fetch("./watch", {
      method: "PUT",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({session, topic: selectedTopic, group: selectedGroup}),
    });
    if (!response.ok) throw new Error("Could not watch the selection.");
  }).catch(() => {
    if (source !== stream) return;
    if (selectedTopic && !topicDetail) $("topic-sample-state").textContent = "Topic sample unavailable.";
    if (selectedGroup && !groupDetail) $("group-sample-state").textContent = "Group sample unavailable.";
  });
}

function drawCatalogRows(id, filterId, items, selectedName, row, onSelect) {
  const filter = $(filterId);
  const list = $(id);
  const scrollTop = list.scrollTop;
  const focusedName = list.contains(document.activeElement) ? document.activeElement.title : "";
  let focus;
  const rows = document.createDocumentFragment();
  for (const item of items) {
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.row = "";
    button.title = item.name;
    if (item.name === selectedName) button.setAttribute("aria-current", "true");
    row(button, item);
    button.onclick = () => {
      list.querySelector('[aria-current="true"]')?.removeAttribute("aria-current");
      button.setAttribute("aria-current", "true");
      onSelect(item.name);
    };
    rows.append(button);
    if (item.name === focusedName) focus = button;
  }
  list.replaceChildren(rows);
  list.scrollTop = scrollTop;
  if (focusedName) (focus || filter).focus({preventScroll: true});
  updateRowStops(list);
}

function drawGroups() {
  const filter = $("group-filter").value.toLowerCase();
  const items = groupCatalog.filter(name => name.toLowerCase().includes(filter)).map(name => ({name}));
  $("group-count").textContent = items.length + " / " + groupCatalog.length;
  drawCatalogRows("groups", "group-filter", items, selectedGroup, (button, item) => {
    button.append(span(item.name, "ellipsis"));
  }, name => {
    selectedGroup = name;
    drawGroupDetails();
    watchDetails();
  });
}

function drawGroupDetails() {
  const found = groupCatalog.includes(selectedGroup);
  $("group-details").hidden = !found;
  $("group-details-empty").hidden = found;
  if (!found) return;
  $("selected-group").textContent = selectedGroup;
  drawPartitionSample("group", groupDetail?.name === selectedGroup ? groupDetail : null);
}

function number(value) {
  return value == null || value === "" ? "—" : integerFormat.format(BigInt(value));
}

function rate(value) {
  return value == null ? "—" : rateFormat.format(value);
}

const detailFields = {
  topic: [
    [p => number(p.id)], [p => number(p.leader)], [p => (p.in_sync?.length || 0) + " / " + (p.replicas?.length || 0)],
    [p => number(p.low)], [p => number(p.end)], [p => number(p.bytes)], [p => rate(p.rate)],
  ],
  group: [
    [p => p.topic, true], [p => number(p.id)], [p => number(p.commit)], [p => number(p.end)],
    [p => number(p.lag)], [p => rate(p.rate)], [p => p.eta || "—"], [p => p.owner || "—", true],
  ],
};

const partitionKey = p => p.topic + "/" + p.id;

function drawPartitionSample(kind, detail) {
  const partitions = detail?.partitions ?? [];
  $(kind + "-metrics").hidden = partitions.length === 0;
  $(kind + "-chart-picker").hidden = partitions.length === 0;
  const status = !detail ? "Waiting for a sample…" :
    [detail.state, detail.error, !partitions.length && "No partition data.",
      new Date(detail.sampled_at).toLocaleTimeString()].filter(Boolean).join(" · ");
  const statusBox = $(kind + "-sample-state");
  if (statusBox.textContent !== status) statusBox.textContent = status;
  const select = $(kind + "-chart-partition");
  if (partitions.length !== select.length || partitions.some((p, i) => select.options[i].value !== partitionKey(p))) {
    const previous = select.value;
    const options = document.createDocumentFragment();
    for (const p of partitions) options.append(new Option(kind === "group" ? p.topic + " · " + p.id : p.id, partitionKey(p)));
    select.replaceChildren(options);
    if (partitions.some(p => partitionKey(p) === previous)) select.value = previous;
  }
  select.onchange = () => drawRateHistory(kind, partitions.find(p => partitionKey(p) === select.value));
  select.onchange();
  const rows = document.createDocumentFragment();
  for (const p of partitions) {
    const row = document.createElement("tr");
    for (const [value, text] of detailFields[kind]) {
      const cell = row.insertCell();
      cell.textContent = value(p);
      if (text) cell.className = "text-cell";
    }
    if (p.error) {
      const cell = row.cells[0];
      cell.append(document.createTextNode(" · " + p.error));
      cell.classList.add("error-cell");
    }
    rows.append(row);
  }
  $(kind + "-rows").replaceChildren(rows);
}

function drawRateHistory(kind, partition) {
  const history = partition?.history ?? [];
  const canvas = $(kind + "-chart");
  $(kind + "-history").hidden = !partition;
  if (!partition) return;
  const known = history.filter(value => value != null);
  const peak = Math.max(1, ...known);
  const context = canvas.getContext("2d");
  const baseline = canvas.height - 1;
  context.clearRect(0, 0, canvas.width, canvas.height);
  const colors = getComputedStyle(canvas);
  context.fillStyle = colors.getPropertyValue("--line").trim();
  context.fillRect(0, baseline, canvas.width, 1);
  context.fillStyle = colors.getPropertyValue("--accent").trim();
  const slot = canvas.width / 90;
  for (const [i, value] of history.entries()) {
    if (value == null) continue;
    const height = Math.max(2, baseline * value / peak);
    context.fillRect((90 - history.length + i) * slot, baseline - height, slot - 1, height);
  }
  const caption = [partition.rate == null ? "Waiting for a rate sample" : rate(partition.rate) + " records/s",
    known.length && "Peak " + rate(Math.max(...known)) + " records/s",
    partition.resets && "Offset discontinuities: " + partition.resets].filter(Boolean).join(" · ");
  $(kind + "-chart-caption").textContent = caption;
  canvas.setAttribute("aria-label", caption);
}

function catalogStatus(state, hasItems, subject) {
  if (state === "ready") return hasItems ? "" : "No visible " + subject + ".";
  if (state === "connecting") return "Loading " + subject + "…";
  return "Could not refresh " + subject + ". Showing the last catalog.";
}

function receiveMonitoring(update) {
  updateNativeAvailability(update.native_tui);
  $("cluster-label").textContent = update.connection || "Kafka browser";
  showProduceCapability(update.can_produce);
  showAdminCapability(update.can_admin);
  describeAccessMode();
  if (JSON.stringify(catalog) !== JSON.stringify(update.topics)) {
    catalog = update.topics;
    drawTopics();
    updatePartitions();
  }
  if (JSON.stringify(groupCatalog) !== JSON.stringify(update.groups)) {
    groupCatalog = update.groups;
    drawGroups();
  }
  $("topic-state").textContent = catalogStatus(update.topic_state, catalog.length, "topics");
  $("group-state").textContent = catalogStatus(update.group_state, groupCatalog.length, "consumer groups");
  topicDetail = update.topic_detail;
  groupDetail = update.group_detail;
  drawTopicDetails();
  drawGroupDetails();
}
