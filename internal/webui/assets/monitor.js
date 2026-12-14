"use strict";

let groupCatalog = [];
let selectedGroup = "";
let topicDetail;
let groupDetail;
let watchPending = Promise.resolve();
const integerFormat = new Intl.NumberFormat();
const rateFormat = new Intl.NumberFormat(undefined, {maximumFractionDigits: 2});
const compactMetricFormat = new Intl.NumberFormat(undefined, {notation: "compact", maximumFractionDigits: 1});

function watchDetails() {
  const source = stream;
  const body = JSON.stringify({session, workspace, topic: selectedTopic, group: selectedGroup});
  watchPending = watchPending.then(async () => {
    if (source !== stream || source?.readyState !== EventSource.OPEN) return;
    const response = await fetch("./watch", {
      method: "PUT",
      headers: {"Content-Type": "application/json"},
      body,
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
  const items = groupCatalog.filter(group => group.name.toLowerCase().includes(filter));
  $("group-count").textContent = items.length + " / " + groupCatalog.length;
  drawCatalogRows("groups", "group-filter", items, selectedGroup, (button, item) => {
    button.append(span(item.name, "ellipsis"), span(""), span(""));
    updateGroupMetrics(button, item);
  }, name => {
    selectedGroup = name;
    drawGroupDetails();
    watchDetails();
  });
}

function updateGroupMetrics(row, group) {
  const lag = group.lag == null ? null : BigInt(group.lag);
  const formatLag = value => value >= 1000000n ? compactMetricFormat.format(value) : number(value);
  const formatRate = value => value >= 10000 ? compactMetricFormat.format(value) : rate(value);
  const metrics = [
    [row.children[1], lag, group.lag_partial, "Total lag", "records", formatLag, number],
    [row.children[2], group.rate, group.rate_partial, "Consumption rate", "records per second", formatRate, rate],
  ];
  const labels = [];
  for (const [cell, value, partial, label, unit, format, full] of metrics) {
    const text = value == null ? "—" : (partial ? "≥" : "") + format(value);
    const description = value == null ? label + " unavailable" :
      label + " " + (partial ? "at least " : "") + full(value) + " " + unit;
    if (cell.textContent !== text) cell.textContent = text;
    if (cell.title !== description) cell.title = description;
    cell.classList.toggle("unknown-metric", value == null);
    labels.push(description);
  }
  row.children[1].classList.toggle("positive-lag", lag != null && lag > 0n);
  const accessible = [group.name, ...labels].join(", ");
  if (row.getAttribute("aria-label") !== accessible) row.setAttribute("aria-label", accessible);
}

function drawGroupDetails() {
  const found = groupCatalog.some(group => group.name === selectedGroup);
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
  if (!detail) {
    // Keep the partition choice while the topic is off-screen between polls.
    updateRateChart(kind, "");
    return;
  }
  const select = $(kind + "-chart-partition");
  if (partitions.length !== select.length || partitions.some((p, i) => select.options[i].value !== partitionKey(p))) {
    const previous = select.value;
    const options = document.createDocumentFragment();
    for (const p of partitions) options.append(new Option(kind === "group" ? p.topic + " · " + p.id : p.id, partitionKey(p)));
    select.replaceChildren(options);
    if (partitions.some(p => partitionKey(p) === previous)) select.value = previous;
  }
  select.onchange = () => {
    const partition = partitions.find(p => partitionKey(p) === select.value);
    const label = (kind === "topic" ? "Incoming" : "Consumption") + " rate";
    const details = [
      partition?.lag != null && "Lag " + number(partition.lag),
      partition?.resets && "Offset discontinuities " + partition.resets,
    ].filter(Boolean).join(" · ");
    updateRateChart(kind, partition ? JSON.stringify([detail.name, select.value]) : "", partition?.history, label, details);
  };
  select.onchange();

  // Keep live table rows in place unless the partition list changes.
  const body = $(kind + "-rows");
  const existing = new Map([...body.rows].map(row => [row.dataset.partition, row]));
  for (const [index, p] of partitions.entries()) {
    const key = partitionKey(p);
    const row = existing.get(key) || document.createElement("tr");
    row.dataset.partition = key;
    existing.delete(key);
    if (body.rows[index] !== row) body.insertBefore(row, body.rows[index] || null);
    for (const [column, [value, text]] of detailFields[kind].entries()) {
      const cell = row.cells[column] || row.insertCell();
      const error = column === 0 && p.error;
      const content = error ? value(p) + " · " + error : value(p);
      if (cell.textContent !== content) cell.textContent = content;
      cell.classList.toggle("text-cell", !!text);
      cell.classList.toggle("error-cell", !!error);
    }
  }
  for (const stale of existing.values()) stale.remove();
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
  const groups = update.groups.map(name => ({name, ...update.group_metrics?.[name]}));
  if (JSON.stringify(groupCatalog) !== JSON.stringify(groups)) {
    const sameGroups = groupCatalog.length === groups.length &&
      groupCatalog.every((group, index) => group.name === groups[index].name);
    groupCatalog = groups;
    if (sameGroups) {
      // Samples change independently of the list. Keep the focused row and scroll position.
      const byName = new Map(groupCatalog.map(group => [group.name, group]));
      for (const row of $("groups").children) updateGroupMetrics(row, byName.get(row.title));
    } else {
      drawGroups();
    }
  }
  $("topic-state").textContent = catalogStatus(update.topic_state, catalog.length, "topics");
  $("group-state").textContent = catalogStatus(update.group_state, groupCatalog.length, "consumer groups");
  topicDetail = update.topic_detail;
  groupDetail = update.group_detail;
  drawTopicDetails();
  drawGroupDetails();
}
