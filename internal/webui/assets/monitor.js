"use strict";

let groupCatalog = [];
let selectedGroup = "";
let groupTopic = "";
let topicDetail;
let groupDetail;
let watchPending = Promise.resolve();
let profileRemembered = false;
const integerFormat = new Intl.NumberFormat();
const rateFormat = new Intl.NumberFormat(undefined, {maximumFractionDigits: 2});
const compactMetricFormat = new Intl.NumberFormat(undefined, {notation: "compact", maximumFractionDigits: 1});

function watchDetails(refresh = false, remember) {
  const source = stream;
  const topic = workspace === "groups" ? groupTopic : workspace === "topics" ? selectedTopic : "";
  const body = JSON.stringify({session, workspace, topic, group: selectedGroup, refresh, remember});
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
    if (selectedTopic && selectedTopic === topic && !topicDetail?.sampled_at) $("topic-sample-state").textContent = "Topic sample unavailable.";
    if (selectedGroup && !groupDetail) $("group-sample-state").textContent = "Group sample unavailable.";
  });
}

function drawGroupDetails() {
  const found = groupCatalog.some(group => group.name === selectedGroup);
  const couldConsume = !$("group-details").hidden && !$("group-metrics").hidden;
  $("group-details").hidden = !found;
  $("group-details-empty").hidden = found;
  if (!found) delete $("groups-panel").dataset.zoom;
  if (found) {
    showName("selected-group", selectedGroup);
    drawPartitionSample("group", groupDetail?.name === selectedGroup ? groupDetail : null);
  }
  if (workspace === "groups" && couldConsume !== (found && !$("group-metrics").hidden)) drawShortcutGuide();
}

function number(value) {
  return value == null || value === "" ? "—" : integerFormat.format(BigInt(value));
}

function rate(value) {
  return value == null ? "—" : rateFormat.format(value);
}

const perMinute = p => p.average_rate == null ? null : p.average_rate * 60;
const caughtUp = p => p.progress == null ? "—" : p.progress.toFixed(1) + "%";

function drawCatchup(p) {
  $("group-catchup").hidden = !p;
  if (!p) return;
  const withUnit = (value, unit) => value == null ? "—" : rate(value) + unit;
  const fields = {
    "consume-rate": withUnit(p.rate, "/s"), "avg-rate": withUnit(perMinute(p), "/min"),
    "incoming-rate": withUnit(p.incoming_rate, "/s"), eta: p.eta || "—", percent: caughtUp(p),
    committed: number(p.commit), end: number(p.end), lag: number(p.lag), "initial-lag": number(p.initial_lag),
    owner: p.owner || "Unassigned", client: p.client || "—", host: p.host || "—", changes: number(p.owner_changes || 0),
  };
  for (const [field, text] of Object.entries(fields)) showName("group-" + field, text);
  const bar = $("group-progress");
  bar.hidden = p.progress == null;
  bar.value = Math.max(0, Math.min(100, p.progress ?? 0));
  $("group-percent").classList.toggle("critical", p.progress < 0);
}

const detailFields = {
  topic: [
    [p => number(p.id)], [p => p.low && p.end ? number(BigInt(p.end) - BigInt(p.low)) : "—"],
    [p => rate(p.rate)], [p => rate(p.average_rate)], [p => number(p.leader)],
    [p => p.replicas?.length ? (p.in_sync?.length || 0) + " / " + p.replicas.length : "—", false,
      p => !p.replicas?.length ? "" : replicaHealth(p.critical, p.in_sync?.length !== p.replicas.length)],
    [p => number(p.low)], [p => number(p.end)], [p => number(p.bytes)],
  ],
  group: [
    [p => p.topic, true], [p => number(p.id)], [p => number(p.commit)],
    [p => number(p.lag), false, p => p.lag && p.lag !== "0" ? "positive-lag" : ""],
    [p => rate(p.rate)], [p => rate(perMinute(p))], [p => rate(p.incoming_rate)],
    [p => p.eta_compact || p.eta || "—"], [caughtUp, false, p => p.progress < 0 ? "critical" : ""],
    [p => number(p.end)], [p => number(p.owner_changes || 0)], [p => p.owner || "—", true],
  ],
};

const partitionKey = p => p.topic + "/" + p.id;

function drawPartitionSample(kind, detail) {
  const partitions = detail?.partitions ?? [];
  const table = $(kind + "-metrics");
  const waitingForRows = table.hidden && document.activeElement === $(kind + "-zoom");
  table.hidden = partitions.length === 0;
  $(kind + "-chart-picker").hidden = partitions.length === 0;
  const status = !detail ? "Loading group offsets…" :
    [detail.state, detail.error, !partitions.length && "No partition data.",
      detail.sampled_at && new Date(detail.sampled_at).toLocaleTimeString()].filter(Boolean).join(" · ");
  const statusBox = $(kind + "-sample-state");
  if (statusBox.textContent !== status) statusBox.textContent = status;
  if (!detail) {
    // Keep the partition choice while the topic is off-screen between polls.
    if (kind === "group") drawCatchup(null);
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
    for (const row of $(kind + "-rows").rows) row.toggleAttribute("data-current", row.dataset.partition === select.value);
    const partition = partitions.find(p => partitionKey(p) === select.value);
    if (kind === "group") drawCatchup(partition);
    const label = (kind === "topic" ? "Incoming" : "Consumption") + " rate";
    const details = [
      partition?.lag != null && "Lag " + number(partition.lag),
      partition?.resets && "Offset discontinuities " + partition.resets,
    ].filter(Boolean).join(" · ");
    updateRateChart(kind, partition ? JSON.stringify([detail.name, select.value]) : "", partition?.history, label, details);
  };

  // Keep live table rows in place unless the partition list changes.
  const body = $(kind + "-rows");
  const existing = new Map([...body.rows].map(row => [row.dataset.partition, row]));
  for (const [index, p] of partitions.entries()) {
    const key = partitionKey(p);
    const row = existing.get(key) || document.createElement("tr");
    row.dataset.partition = key;
    existing.delete(key);
    if (body.rows[index] !== row) body.insertBefore(row, body.rows[index] || null);
    for (const [column, [value, text, style]] of detailFields[kind].entries()) {
      const cell = row.cells[column] || row.insertCell();
      const error = column === 0 && p.error;
      const content = error ? value(p) + " · " + error : value(p);
      if (cell.textContent !== content) cell.textContent = content;
      if (text && cell.title !== content) cell.title = content;
      const css = error ? "error-cell" : text ? "text-cell" : style?.(p) || "";
      if (cell.className !== css) cell.className = css;
    }
  }
  for (const stale of existing.values()) stale.remove();
  select.onchange();
  if (waitingForRows && !table.hidden && table.closest("[data-zoom]")) table.focus({preventScroll: true});
}

function catalogStatus(state, hasItems, subject) {
  if (state === "ready") return hasItems ? "" : "No visible " + subject + ".";
  if (state === "connecting") return "Loading " + subject + "…";
  if (subject === "consumer groups") return "Group list incomplete. Showing known consumer groups.";
  return "Could not refresh " + subject + ". Showing the last catalog.";
}

function rememberActiveProfile() {
  // Background polls and SSE reconnects must not reclaim the default from
  // a newer tab. Only remember the first successful observation on this page.
  if (overview.remember_profile && !profileRemembered && !document.hidden && stream?.readyState === EventSource.OPEN) {
    profileRemembered = true;
    watchDetails(false, true);
  }
}
document.addEventListener("visibilitychange", rememberActiveProfile);

function receiveMonitoring(update) {
  $("cluster-label").textContent = update.connection || "Kafka browser";
  showProduceCapability(update.can_produce);
  showAdminCapability(update.can_admin, update.anonymous);
  describeAccessMode();
  if (JSON.stringify(catalog) !== JSON.stringify(update.topics)) {
    catalog = update.topics;
    if (update.topic_state === "ready" && consumeSelections.size) {
      const names = new Set(catalog.map(item => item.name));
      for (const name of consumeSelections.keys()) if (!names.has(name)) consumeSelections.delete(name);
    }
    updatePartitions();
  }
  groupCatalog = update.groups.map(name => ({name, ...update.group_metrics?.[name]}));
  overview = update;
  rememberActiveProfile();
  drawOverview();
  $("topic-state").textContent = catalogStatus(update.topic_state, catalog.length, "topics");
  $("group-state").textContent = catalogStatus(update.group_state, groupCatalog.length, "consumer groups");
  groupDetail = update.group_detail;
  drawTopicDetails();
  drawGroupDetails();
}
