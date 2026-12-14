"use strict";

let overview = {};
const observedClock = new Intl.DateTimeFormat(undefined, {timeStyle: "medium", hourCycle: "h23"});
const sampleDate = new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "medium"});

function drawOverview() {
  if (workspace === "topics") drawTopics();
  if (workspace === "groups") drawGroups();
}

// Offset sums can exceed Number.MAX_SAFE_INTEGER. Keep them exact for sorting
// and tooltips, even when the visible column uses a compact representation.
function overviewRank(item, sort) {
  if (sort === "max") {
    const active = BigInt(item.active_max ?? -1);
    const idle = BigInt(item.idle_max ?? -1);
    return active > idle ? active : idle;
  }
  if (sort === "rate") return item.rate ?? -1;
  return BigInt(item[sort] ?? -1);
}

function drawCatalogRows(kind, items, selected, cells, select) {
  const list = $(kind + "s");
  const labels = [...list.previousElementSibling.children].map(el => el.textContent);
  const sort = $(kind + "-sort").value;
  if (sort !== "name") {
    for (const item of items) item.rank = overviewRank(item, sort);
    items.sort((a, b) => a.rank > b.rank ? -1 : a.rank < b.rank ? 1 : 0);
  }

  // Reuse the buttons by name. A new sample can reorder rows without changing
  // the target of keyboard navigation, management or deletion.
  const focused = list.contains(document.activeElement) ? document.activeElement : null;
  const existing = new Map([...list.children].map(row => [row.title, row]));
  let cursor = list.firstElementChild;
  let reordered = false;
  for (const item of items) {
    let row = existing.get(item.name);
    if (!row) {
      row = document.createElement("button");
      row.type = "button";
      row.dataset.row = "";
      row.title = item.name;
      row.append(span(item.name, "ellipsis"));
      for (const label of labels.slice(1)) {
        const cell = span("");
        cell.dataset.label = label;
        row.append(cell);
      }
      row.onclick = () => {
        list.querySelector('[aria-current="true"]')?.removeAttribute("aria-current");
        row.setAttribute("aria-current", "true");
        select(row.title);
        // Selecting the first detail pane reduces the available list height.
        keepRowVisible(list, row);
        watchDetails();
      };
    }
    existing.delete(item.name);
    if (row === cursor) cursor = row.nextElementSibling;
    else {
      list.insertBefore(row, cursor);
      reordered = true;
    }
    if (item.name === selected) {
      if (!row.hasAttribute("aria-current")) row.setAttribute("aria-current", "true");
    } else row.removeAttribute("aria-current");
    cells(row.children, item);
    const label = [item.name, ...[...row.children].slice(1).map(cell => cell.title)].join(", ");
    if (row.getAttribute("aria-label") !== label) row.setAttribute("aria-label", label);
  }
  for (const row of existing.values()) row.remove();
  if (focused && document.activeElement !== focused) {
    // Returning from Messages can briefly leave a scoped group list empty
    // until the topic membership arrives. Keep Esc and j/k in navigation.
    const fallback = $(kind === "topic" ? "filter" : groupTopic ? "groups-tab" : "group-filter");
    (focused.isConnected ? focused : fallback).focus({preventScroll: true});
  }
  if (reordered || existing.size) {
    updateRowStops(list);
    if (focused?.isConnected) keepRowVisible(list, focused);
  }
}

function keepRowVisible(list, row) {
  const area = list.getBoundingClientRect();
  const bounds = row.getBoundingClientRect();
  if (bounds.top < area.top) list.scrollTop += bounds.top - area.top;
  else if (bounds.bottom > area.bottom) list.scrollTop += bounds.bottom - area.bottom;
}

function showMetric(cell, value, css = "", description = value) {
  const text = String(value ?? "—");
  const title = cell.dataset.label + " · " + (description ?? "Unavailable");
  if (value == null) css = "unknown-metric";
  if (cell.textContent !== text) cell.textContent = text;
  if (cell.className !== css) cell.className = css;
  if (cell.title !== title) cell.title = title;
}

function showCount(cell, count, partial, range = false) {
  if (count == null) return showMetric(cell, null, "", partial ? "Incomplete" : "Unavailable");
  const value = BigInt(count);
  const text = value >= 1000000n ? compactMetricFormat.format(value) : number(value);
  const full = number(value);
  const highlight = value > 0n && cell.closest("#groups");
  if (range && partial) showMetric(cell, text + "*", "degraded", full + " (partial range)");
  else showMetric(cell, (partial ? "≥" : "") + text, highlight ? "positive-lag" : "", (partial ? "At least " : "") + full);
}

function showRate(cell, item) {
  if (item.rate == null) return showMetric(cell, null);
  const text = item.rate >= 10000 ? compactMetricFormat.format(item.rate) : rate(item.rate);
  showMetric(cell, (item.rate_partial ? "≥" : "") + text, "",
    (item.rate_partial ? "At least " : "") + rate(item.rate) + " records per second");
}

function replicaDisk(bytes) {
  if (bytes == null) return null;
  let size = Number(bytes);
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
  let unit = 0;
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++; }
  return rateFormat.format(size) + " " + units[unit];
}

function showSample(cell, item, unavailable) {
  const at = Date.parse(item.sampled_at);
  cell.sampleTime = at;
  cell.sampleState = unavailable ? "Stale" : item.incomplete ? "Partial" : "Fresh";
  if (!Number.isFinite(at)) {
    showMetric(cell, unavailable || item.incomplete ? "Error" : "Loading", unavailable || item.incomplete ? "critical" : "unknown-metric");
    return;
  }
  const title = "Sampled " + sampleDate.format(at) + (item.incomplete ? " (incomplete)" : "");
  if (cell.title !== title) cell.title = title;
  updateAge(cell, Date.now());
}

function updateAge(cell, now) {
  if (!Number.isFinite(cell.sampleTime)) return;
  const seconds = Math.max(0, Math.floor((now - cell.sampleTime) / 1000));
  const age = seconds < 60 ? seconds + "s" : seconds < 3600 ? Math.floor(seconds / 60) + "m" : Math.floor(seconds / 3600) + "h";
  const state = seconds > 15 ? "Stale" : cell.sampleState;
  const text = state + " " + age;
  if (cell.textContent !== text) {
    cell.textContent = text;
    cell.className = state === "Fresh" ? "fresh" : "degraded";
  }
}

function refreshSampleAges() {
  if (document.hidden || (workspace !== "topics" && workspace !== "groups")) return;
  if (workspace === "topics" && displayedCoverage !== coverageState()) drawTopics();
  const now = Date.now();
  for (const row of $(workspace).children) updateAge(row.lastElementChild, now);
}

function coverageState() {
  if (overview.group_state === "unavailable" || overview.consumers_partial) return "Unknown";
  if (!overview.groups_at) return "Checking";
  return Date.now() - Date.parse(overview.groups_at) > 45000 ? "Stale" : "";
}

function showConsumers(cell, name, state) {
  const stats = overview.consumers?.[name];
  const known = stats?.groups ? stats.groups + (stats.groups === 1 ? " group / " : " groups / ") + stats.assigned + " assigned" :
    stats?.stored ? "Offsets only" : "";
  const value = known || state || "None";
  showMetric(cell, known && state ? known + "*" : value, state ? "degraded" : known ? "" : "unknown-metric",
    known && state ? known + " (" + state + " group coverage)" : value);
}

function replicaHealth(critical, affected) {
  return critical ? "critical" : affected ? "degraded" : "healthy";
}

function topicCells(cells, item, coverage) {
  const health = replicaHealth(item.critical, item.affected);
  showMetric(cells[1], item.partitions.length);
  showMetric(cells[2], item.complete ? item.in_sync + "/" + item.replicas : null, health);
  showMetric(cells[3], item.complete ? item.affected : item.affected ? "≥" + item.affected : null, item.affected ? health : "");
  showCount(cells[4], item.messages);
  showMetric(cells[5], replicaDisk(item.bytes), "", item.bytes == null ? null : number(item.bytes) + " bytes");
  showRate(cells[6], item);
  const observed = item.last_advance && new Date(item.last_advance);
  showMetric(cells[7], observed && observedClock.format(observed), "", observed ? sampleDate.format(observed) : "No increase observed");
  showConsumers(cells[8], item.name, coverage);
  showSample(cells[9], item, overview.topic_state === "unavailable");
}

let displayedCoverage;
function drawTopics() {
  const filter = $("filter").value.toLowerCase();
  const visible = $("internal-topics").checked ? catalog : catalog.filter(item => !item.internal);
  const items = visible.filter(item => item.name.toLowerCase().includes(filter))
    .map(item => ({...item, ...overview.topic_metrics?.[item.name]}));
  $("topic-count").textContent = items.length + " / " + visible.length;
  const coverage = coverageState();
  displayedCoverage = coverage;
  $("coverage-note").hidden = coverage !== "Unknown" && coverage !== "Stale";
  drawCatalogRows("topic", items, selectedTopic, (cells, item) => topicCells(cells, item, coverage), name => {
    if (selectedTopic !== name) $("produce-outcome").hidden = true;
    selectedTopic = name;
    drawTopicDetails();
  });
}

function groupCells(cells, item) {
  showCount(cells[1], item.lag, item.lag_partial);
  showRate(cells[2], item);
  showCount(cells[3], item.active_min, item.active_partial, true);
  showCount(cells[4], item.active_max, item.active_partial, true);
  showCount(cells[5], item.idle_min, item.idle_partial, true);
  showCount(cells[6], item.idle_max, item.idle_partial, true);
  showSample(cells[7], item, overview.group_state === "unavailable");
}

function drawGroups() {
  const filter = $("group-filter").value.toLowerCase();
  $("group-scope").hidden = !groupTopic;
  let visible = groupCatalog;
  if (groupTopic) {
    const matches = overview.topic_consumers?.topic === groupTopic ? overview.topic_consumers.groups : null;
    const names = new Set(matches);
    visible = groupCatalog.filter(group => names.has(group.name));
    const note = !matches ? " · Checking…" : overview.consumers_partial || overview.group_state === "unavailable"
      ? " · Partial results" : !visible.length ? " · No matching groups" : "";
    $("group-scope-label").textContent = "Consumers of " + groupTopic + note;
    if (matches && selectedGroup && !names.has(selectedGroup)) selectedGroup = "";
  }
  const items = visible.filter(group => group.name.toLowerCase().includes(filter));
  $("group-count").textContent = items.length + " / " + visible.length;
  $("partial-note").hidden = !items.some(item => item.incomplete || item.rate_partial);
  drawCatalogRows("group", items, selectedGroup, groupCells, name => {
    selectedGroup = name;
    drawGroupDetails();
  });
}
