"use strict";

async function startPicker() {
  const {theme, shortcuts} = displayPreferences();
  document.documentElement.dataset.theme = theme;
  const picker = document.getElementById("cluster-picker");
  const help = document.getElementById("picker-help");
  await loadProfileLinks();
  const rows = [...picker.querySelectorAll("button[data-row]")];
  help.hidden = false;
  if (!rows.length) {
    const retry = document.createElement("button");
    retry.textContent = "Try again";
    retry.onclick = () => location.reload();
    help.append(retry);
    retry.focus();
    return;
  }
  help.append(keyHint(shortcuts ? "↑ ↓ / j k" : "↑ ↓", "Move"), keyHint(shortcuts ? "Enter / c" : "Enter", "Connect"));
  picker.onkeydown = event => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.isComposing) return;
    if (shortcuts && event.key === "c") {
      event.preventDefault();
      if (!event.repeat) event.target.closest("button")?.click();
      return;
    }
    if (!Object.hasOwn(rowMovement, event.key) || (!shortcuts && /^[jk]$/.test(event.key))) return;
    event.preventDefault();
    moveRow(rows, rowMovement[event.key]);
  };
  focusRow(rows.find(row => row.hasAttribute("data-last-used")) || rows[0], rows);
}

// Back can restore the old picker without fetching the updated preference.
window.addEventListener("pageshow", event => {
  if (event.persisted) location.reload();
});
startPicker();
