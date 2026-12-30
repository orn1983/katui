"use strict";

const inventories = new Map();
let profilesLoaded = false;

function initInventory() {
  const titles = {clusters: "Connected cluster", acls: "Kafka ACLs", scram: "SCRAM credentials"};
  for (const [name, title] of Object.entries(titles)) {
    const pane = $(name + "-panel");
    pane.append($("inventory-template").content.cloneNode(true));
    if (name === "clusters") {
      const picker = document.createElement("nav");
      picker.id = "cluster-picker";
      picker.setAttribute("aria-label", "Kafka connections");
      picker.className = "cluster-picker";
      pane.querySelector("header").after(picker);
    }
    pane.querySelector("h2").textContent = title;
    const view = {
      data: null,
      busy: false,
      status: pane.querySelector("[role=status]"),
      table: pane.querySelector(".metrics-scroll"),
      head: pane.querySelector("thead"),
      body: pane.querySelector("tbody"),
      filter: pane.querySelector("input"),
      reload: pane.querySelector(".inventory-reload"),
      add: pane.querySelector(".inventory-create"),
      edit: pane.querySelector(".inventory-edit"),
      remove: pane.querySelector(".inventory-delete"),
      selected: null,
      name,
    };
    view.table.setAttribute("aria-label", title);
    view.filter.oninput = () => drawInventory(view);
    view.reload.onclick = () => loadInventory(name, true);
    view.add.onclick = () => inventoryAction(name, 0);
    view.edit.onclick = () => inventoryAction(name, 1);
    view.remove.onclick = () => inventoryAction(name, 2);
    if (name === "scram") {
      view.edit.textContent = "Rotate password";
      view.remove.textContent = "Revoke credential";
    }
    inventories.set(name, view);
  }
}

async function loadProfileLinks() {
  if (profilesLoaded) return;
  profilesLoaded = true;
  const picker = document.getElementById("cluster-picker");
  try {
    const response = await fetch("./connections");
    if (!response.ok) throw new Error("Could not load Kafka connections.");
    const links = await response.json();
    const rows = document.createDocumentFragment();
    for (const link of links || []) {
      if (link.url !== "/" && !/^\/clusters\/[0-9]+\/$/.test(link.url) &&
          !(link.active && link.url === location.pathname)) continue;
      const button = document.createElement("button");
      button.type = "button";
      button.dataset.row = "";
      button.textContent = link.name;
      if (link.active) {
        button.setAttribute("aria-current", "true");
        button.append(" · Connected");
      } else if (link.last_used) {
        button.dataset.lastUsed = "";
        button.append(" · Last used");
      }
      if (link.active && link.url.startsWith("/workspace/")) {
        button.append(" · Switch cluster…");
        button.onclick = () => document.getElementById("switch-cluster").click();
      } else if (!link.active) {
        button.onclick = () => window.location.assign(link.url);
      }
      rows.append(button);
    }
    if (!rows.childElementCount) throw new Error("No Kafka connections available.");
    picker.replaceChildren(rows);
    updateRowStops(picker);
  } catch (error) {
    profilesLoaded = false;
    picker.textContent = error.message;
  }
}

function drawInventory(view) {
  if (!view.data) return;
  const query = view.filter.value.trim().toLowerCase();
  const rows = view.data.rows.map((row, index) => ({row, index}))
    .filter(({row}) => !query || row.some(value => value.toLowerCase().includes(query)));
  if (!rows.some(({row}) => row === view.selected)) view.selected = null;
  const elements = document.createDocumentFragment();
  for (const {row, index} of rows) {
    const tr = document.createElement("tr");
    const first = tr.insertCell();
    if (view.name === "clusters") {
      first.textContent = row[0];
    } else {
      const button = document.createElement("button");
      button.type = "button";
      button.dataset.row = "";
      button.dataset.rowIndex = index;
      button.textContent = row[0];
      button.setAttribute("aria-label", row.join(" · "));
      if (row === view.selected) button.setAttribute("aria-current", "true");
      button.onclick = () => {
        view.body.querySelector('[aria-current="true"]')?.removeAttribute("aria-current");
        view.selected = row;
        button.setAttribute("aria-current", "true");
        updateRowStops(view.body);
        updateInventoryActions(view.name);
      };
      first.append(button);
    }
    for (const value of row.slice(1)) tr.insertCell().textContent = value;
    elements.append(tr);
  }
  view.body.replaceChildren(elements);
  updateRowStops(view.body);
  updateInventoryActions(view.name);
  view.table.hidden = !rows.length;
  view.status.textContent = rows.length ? rows.length + " / " + view.data.rows.length : "No matching entries.";
}

function updateInventoryActions(name) {
  const view = inventories.get(name);
  if (!view || name === "clusters") return;
  view.add.hidden = view.edit.hidden = !canEditInventory(name);
  view.remove.hidden = !canAdmin;
  view.edit.disabled = !view.selected;
  view.remove.disabled = !view.selected;
}

async function loadInventory(name, force = false) {
  const view = inventories.get(name);
  if (!view || view.busy || (view.data && !force)) return;
  view.busy = true;
  view.reload.disabled = true;
  view.status.textContent = "Loading…";
  try {
    const response = await fetch("./inventory/" + name);
    if (!response.ok) throw new Error((await response.text()).trim());
    view.data = await response.json();
    const header = document.createElement("tr");
    for (const title of view.data.columns) {
      const cell = document.createElement("th");
      cell.scope = "col";
      cell.textContent = title;
      header.append(cell);
    }
    view.head.replaceChildren(header);
    drawInventory(view);
  } catch (error) {
    view.status.textContent = "Could not load " + name + ". " + error.message;
  } finally {
    view.busy = false;
    view.reload.disabled = false;
  }
}
