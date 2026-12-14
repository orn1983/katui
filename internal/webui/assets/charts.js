"use strict";

const rateCharts = new Map();
const minChartWindow = 5 * 60 * 1000;
const tickFormat = new Intl.NumberFormat(undefined, {notation: "compact", maximumFractionDigits: 2});
const sampleTime = new Intl.DateTimeFormat(undefined, {hour: "numeric", minute: "2-digit", second: "2-digit"});

function initRateCharts() {
  const resize = new ResizeObserver(entries => {
    for (const {target} of entries) queueRateChart(rateCharts.get(target.dataset.rateChart));
  });
  for (const name of ["topic", "group"]) {
    // The table body survives sampling, even when its rows are replaced.
    const picker = $(name + "-chart-partition");
    $(name + "-rows").addEventListener("click", event => {
      const row = event.target.closest("tr[data-partition]");
      if (!row) return;
      picker.value = row.dataset.partition;
      picker.dispatchEvent(new Event("change"));
      $(name + "-metrics").focus({preventScroll: true});
    });
    const canvas = $(name + "-chart");
    const model = {canvas, caption: $(name + "-chart-caption"), series: [], epoch: "", scale: 1, selected: null};
    rateCharts.set(name, model);
    resize.observe(canvas);
    canvas.addEventListener("pointermove", event => {
      if (!model.series.length || !model.layout) return;
      const {left, width, from, to} = model.layout;
      const time = from + (event.offsetX - left) / width * (to - from);
      model.selected = model.series.reduce((closest, sample) =>
        Math.abs(sample.at - time) < Math.abs(closest.at - time) ? sample : closest).at;
      queueRateChart(model);
    });
    const clearSelection = () => {
      model.selected = null;
      queueRateChart(model);
    };
    canvas.addEventListener("pointerleave", clearSelection);
    canvas.addEventListener("blur", clearSelection);
    canvas.addEventListener("keydown", event => {
      if (!model.series.length || !["ArrowLeft", "ArrowRight", "Home", "End", "Escape"].includes(event.key)) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === "Escape") {
        clearSelection();
        return;
      }
      const current = model.series.findIndex(point => point.at === model.selected);
      const last = model.series.length - 1;
      const index = event.key === "Home" ? 0 : event.key === "End" || current < 0 ? last :
        current + (event.key === "ArrowLeft" ? -1 : 1);
      model.selected = model.series[Math.max(0, Math.min(index, last))].at;
      queueRateChart(model);
    });
  }
}

function updateRateChart(name, seriesKey, history, label, detail = "") {
  const model = rateCharts.get(name);
  $(name + "-history").hidden = !seriesKey;
  if (!seriesKey) {
    model.epoch = "";
    return;
  }
  if (model.epoch !== seriesKey) {
    model.epoch = seriesKey;
    model.selected = null;
    model.scale = 1;
  }
  const points = (history || []).map(point => ({at: Date.parse(point.at), value: point.value}))
    .filter(point => Number.isFinite(point.at));
  model.series = points;
  model.label = label;
  model.detail = detail;
  model.canvas.setAttribute("aria-label", label + ". Use left and right arrows to inspect samples.");
  const measured = model.series.map(point => point.value).filter(Number.isFinite);
  const peak = measured.length ? Math.max(...measured) : null;
  const desiredScale = niceRateScale(peak || 0);
  // Keep the same scale through bursts and small changes. Once the visible
  // history drops well below the old ceiling, return to a tighter scale.
  if (desiredScale > model.scale || desiredScale * 2 < model.scale) model.scale = desiredScale;
  model.peak = peak;
  queueRateChart(model);
}

function niceRateScale(peak) {
  if (peak <= 1) return 1;
  const unit = 10 ** Math.floor(Math.log10(peak));
  return ([1, 2, 5, 10].find(step => step * unit >= peak) || 10) * unit;
}

function queueRateChart(model) {
  if (model.pending) return;
  model.pending = true;
  requestAnimationFrame(() => {
    model.pending = false;
    drawRateChart(model);
  });
}

function drawRateChart(model) {
  const {canvas, caption, series, scale, peak} = model;
  const width = canvas.clientWidth;
  const height = canvas.clientHeight;
  if (!width || !height || !model.epoch) return;
  const dpr = window.devicePixelRatio || 1;
  const pixelWidth = Math.round(width * dpr);
  const pixelHeight = Math.round(height * dpr);
  if (canvas.width !== pixelWidth) canvas.width = pixelWidth;
  if (canvas.height !== pixelHeight) canvas.height = pixelHeight;
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, width, height);
  ctx.font = "11px ui-monospace, monospace";
  const styles = getComputedStyle(canvas);
  const grid = styles.getPropertyValue("--line").trim();
  const muted = styles.getPropertyValue("--muted").trim();
  const accent = styles.getPropertyValue("--accent").trim();

  const ticks = Array.from({length: 5}, (_, index) => tickFormat.format(index * scale / 4));
  const left = Math.max(44, ...ticks.map(label => ctx.measureText(label).width + 10));
  const right = width - 9;
  const top = 12;
  const bottom = height - 23;
  const to = series.at(-1)?.at || 0;
  // Keep all 90 samples even when slow polls stretch the time axis.
  const chartWindow = Math.max(minChartWindow, to - (series[0]?.at ?? to));
  const from = to - chartWindow;
  const x = time => left + (time - from) / chartWindow * (right - left);
  const y = value => bottom - value / scale * (bottom - top);
  model.layout = {left, width: right - left, from, to};
  ctx.lineWidth = 1;
  ctx.strokeStyle = grid;
  ctx.fillStyle = muted;
  ctx.textAlign = "right";
  ctx.textBaseline = "middle";
  for (const [index, label] of ticks.entries()) {
    const row = y(index * scale / 4);
    ctx.beginPath();
    ctx.moveTo(left, row);
    ctx.lineTo(right, row);
    ctx.stroke();
    ctx.fillText(label, left - 7, row);
  }
  const ago = ms => {
    const seconds = Math.round(ms / 1000);
    return Math.floor(seconds / 60) + " min " + (seconds % 60 ? seconds % 60 + " s " : "") + "ago";
  };
  const timeTicks = [[left, ago(chartWindow), "left"], [right, "Latest", "right"]];
  if (width >= 300) timeTicks.splice(1, 0, [(left + right) / 2, ago(chartWindow / 2), "center"]);
  for (const [position, text, align] of timeTicks) {
    ctx.textAlign = align;
    ctx.fillText(text, position, bottom + 14);
  }

  const selected = series.find(point => point.at === model.selected);
  const latest = series.at(-1);
  let heading = model.label;
  if (selected) heading += " · " + sampleTime.format(selected.at) + " · " +
    (selected.value == null ? "No sample" : rate(selected.value) + " records/s");
  else if (latest?.value != null) heading += " · " + rate(latest.value) + " records/s";
  else heading += " · Waiting for a rate sample";
  if (!selected && peak != null) heading += " · Peak " + rate(peak) + " records/s";
  if (model.detail) heading += " · " + model.detail;
  if (caption.textContent !== heading) caption.textContent = heading;

  const segments = [];
  let segment = [];
  for (const point of series) {
    if (point.value == null) {
      if (segment.length) segments.push(segment);
      segment = [];
    } else {
      segment.push(point);
    }
  }
  if (segment.length) segments.push(segment);
  ctx.strokeStyle = accent;
  ctx.fillStyle = accent;
  ctx.lineWidth = 2;
  ctx.lineJoin = "round";
  for (const points of segments) {
    const first = points[0];
    const last = points.at(-1);
    ctx.beginPath();
    ctx.moveTo(x(first.at), y(first.value));
    for (const point of points.slice(1)) ctx.lineTo(x(point.at), y(point.value));
    ctx.stroke();
    if (points.length > 1) {
      ctx.lineTo(x(last.at), bottom);
      ctx.lineTo(x(first.at), bottom);
      ctx.closePath();
      ctx.globalAlpha = .12;
      ctx.fill();
      ctx.globalAlpha = 1;
    }
    ctx.beginPath();
    ctx.arc(x(last.at), y(last.value), 2.5, 0, Math.PI * 2);
    ctx.fill();
  }
  if (selected) {
    const column = x(selected.at);
    ctx.beginPath();
    ctx.moveTo(column, top);
    ctx.lineTo(column, bottom);
    ctx.lineWidth = 1;
    ctx.setLineDash([3, 4]);
    ctx.stroke();
    ctx.setLineDash([]);
  }
}
