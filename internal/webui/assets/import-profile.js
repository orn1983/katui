// The catalog and any referenced files stay in this browser. Only fill the
// normal connection form, so Connect remains the sole path to the server.
const el = id => document.getElementById(id);
const object = value => value && typeof value === "object" && !Array.isArray(value);
const text = value => typeof value === "string" && !/[\r\n\0]/.test(value);
const filename = path => text(path) && path.split(/[\\/]/).pop();

const invalidFile = "Choose a Katui JSON configuration file up to 1 MiB.";

async function readConfig(file) {
  if (file.size > 1024 * 1024) return;
  try {
    const config = JSON.parse(await file.text());
    if (object(config)) return config;
  } catch {
    // Parser diagnostics can quote passwords from malformed JSON.
  }
}

async function readProfiles(file) {
  const config = await readConfig(file);
  if (!config) return {error: invalidFile};
  const profiles = new Map();
  for (const [name, profile] of Object.entries(config)) {
    if (!text(name) || !name.trim() || !Array.isArray(profile?.brokers) ||
        !profile.brokers.length || !profile.brokers.every(b => text(b) && b.trim())) continue;
    profiles.set(name, profile);
  }
  if (!profiles.size) return {error: "No Kafka profiles found. Choose Katui’s connections.json or enter a connection below."};
  return {profiles};
}

function clearSecurity() {
  el("connect-status").textContent = "";
  el("username").value = el("password").value = "";
  el("certificates").open = false;
  el("ca-label").textContent = "Custom CA bundle (optional)";
  for (const id of ["ca", "cert", "key"]) {
    el(id).value = "";
    el(id).required = false;
  }
  el("mechanism").selectedIndex = 0;
  el("mechanism").dispatchEvent(new Event("change"));
}

function fillSecurity(config, profile) {
  const promptPassword = profile.prompt_password;
  const status = el("import-status");
  const sasl = config?.sasl ?? {};
  const {mechanism = "", username = "", password = ""} = sasl;
  const select = el("mechanism");
  if (!object(config) || !object(sasl) || ![mechanism, username, password].every(text) ||
      !Array.from(select.options).some(option => option.value === mechanism.toUpperCase())) {
    status.textContent = "Unsupported security settings. Enter your Kafka login below.";
    return;
  }
  // Katui saves anonymous profiles without a security block. Never infer
  // this mode from a port, unknown config fields or SASL PLAIN.
  const profileKeys = ["brokers", "security", "client_config", "prompt_password"];
  if (!promptPassword && Object.keys(profile).every(key => profileKeys.includes(key)) &&
      Object.keys(config).every(key => key === "tls" && config.tls === false)) {
    if (select.querySelector('option[value="plaintext"]')) {
      select.value = "plaintext";
      select.dispatchEvent(new Event("change"));
      status.textContent = "This profile uses anonymous plaintext. Review the brokers before connecting.";
    } else {
      status.textContent = "This profile uses anonymous plaintext. This server requires a TLS listener and a Kafka login.";
    }
    return;
  }
  const hints = [];
  if (config.insecure_skip_verify || config.server_name) {
    hints.push("Katui Web always verifies the broker hostname and certificate.");
  } else if (!config.tls && !config.ca_file && !config.cert_file) {
    hints.push("Use a broker port that supports TLS.");
  }
  if (config.ca_file || config.ca_file_only || config.cert_file || config.key_file) {
    el("certificates").open = true;
    el("ca").required = !!(config.ca_file || config.ca_file_only);
    if (el("ca").required) el("ca-label").textContent = "Custom CA bundle (required by profile)";
    el("cert").required = el("key").required = !!(config.cert_file || config.key_file);
    const files = [config.ca_file, config.cert_file, config.key_file].map(filename).filter(Boolean);
    hints.push("Under TLS certificates, select " + (files.join(", ") || "the referenced PEM files") + ".");
  }
  if (mechanism || config.cert_file || config.key_file) {
    select.value = mechanism.toUpperCase();
    select.dispatchEvent(new Event("change"));
    if (mechanism) {
      el("username").value = username;
      el("password").value = promptPassword ? "" : password;
      if (!el("password").value) hints.push("Enter your Kafka password.");
    }
  } else {
    hints.push("Choose SASL or a client certificate below.");
  }
  status.textContent = hints.join(" ") || "Review your connection, then press Connect.";
}

export function setupProfileImport(preference) {
  const input = el("import-file");
  const picker = el("import-profile");
  const client = el("import-client-file");
  const status = el("import-status");
  const hint = status.textContent;
  let profiles = new Map();
  let edited = false;
  // Catalog reads share a revision so the latest user action wins.
  const catalog = {revision: 0, linked: false, clear: clearCatalog, show: showCatalog};

  function selectProfile() {
    clearSecurity();
    const profile = profiles.get(picker.value);
    client.value = "";
    client.parentElement.hidden = !profile?.client_config;
    el("profile-name").value = picker.value;
    el("brokers").value = profile?.brokers.join(", ") ?? "";
    el("remember").checked = false;
    if (!profile) {
      status.textContent = hint;
      return;
    }
    if (profile.client_config) {
      const name = filename(profile.client_config);
      el("import-client-label").textContent = name ? "Client config file · " + name : "Client config file";
      status.textContent = "Choose the client config JSON referenced by this profile or enter your login below.";
      return;
    }
    fillSecurity(profile.security ?? {}, profile);
  }

  function clearCatalog() {
    const selected = !!picker.value;
    profiles.clear();
    catalog.linked = false;
    picker.parentElement.hidden = true;
    picker.replaceChildren(new Option("Enter manually", ""));
    if (selected) selectProfile();
    status.textContent = hint;
  }

  async function showCatalog(entries, {linked = false, focus = true} = {}) {
    clearCatalog();
    profiles = entries;
    catalog.linked = linked;
    el("import-source").textContent = linked ? "Linked profile" : "Imported profile (this visit)";
    for (const name of profiles.keys()) picker.add(new Option(name, name));
    status.textContent = "Choose a profile to fill the form. Only the selected connection is sent when you press Connect.";
    picker.parentElement.hidden = false;
    if (focus) picker.focus();
    const recent = preference();
    const last = recent?.read();
    if (!last?.startsWith("file:")) return;
    const revision = catalog.revision;
    for (const [name, profile] of profiles) {
      const id = await recent.fileID(name, profile.brokers.join(", "));
      // A delayed file read must never replace edits or a later selection.
      if (revision !== catalog.revision || edited || picker.value || el("connect-form").inert) return;
      if (last === id) {
        picker.value = name;
        selectProfile();
        return;
      }
    }
  }

  el("connect-form").addEventListener("input", event => {
    if (event.target !== input) edited = true;
  });
  el("connect-form").addEventListener("reset", () => {
    catalog.revision++;
    clearCatalog();
  });
  el("import-config").onclick = () => input.click();
  input.onchange = async () => {
    const file = input.files[0];
    if (!file) return;
    const current = ++catalog.revision;
    input.value = "";
    clearCatalog();
    const result = await readProfiles(file);
    if (current !== catalog.revision) return;
    if (result.error) status.textContent = result.error;
    else showCatalog(result.profiles);
  };
  picker.onchange = selectProfile;
  client.onchange = async () => {
    clearSecurity();
    const file = client.files[0];
    if (!file) return;
    const config = await readConfig(file);
    if (client.files[0] !== file) return;
    if (config) fillSecurity(config, profiles.get(picker.value));
    else {
      client.value = "";
      status.textContent = invalidFile;
    }
  };

  return {
    enableLinking: store => setupLink(store, catalog),
    selected() {
      const name = picker.value;
      if (profiles.has(name)) return {name, brokers: profiles.get(name).brokers.join(", ")};
    },
  };
}

async function setupLink(store, catalog) {
  const link = el("link-config");
  const reload = el("reload-config");
  const unlink = el("unlink-config");
  const status = el("link-status");
  const hint = "Link only on a private device. Katui can read this file again on future visits.";
  let handle;
  let stale = false;

  function controls(busy) {
    status.hidden = false;
    if (stale) {
      link.hidden = reload.hidden = unlink.hidden = true;
      status.textContent = "The file link changed in another tab. Refresh this page to use the latest link.";
      return;
    }
    link.disabled = reload.disabled = unlink.disabled = busy;
    link.hidden = !!handle;
    reload.hidden = unlink.hidden = !handle;
  }

  async function load(automatic) {
    const current = ++catalog.revision;
    const cancelled = () => stale || current !== catalog.revision;
    controls(true);
    if (catalog.linked) catalog.clear();
    try {
      let file = handle;
      if (!file) {
        [file] = await window.showOpenFilePicker({
          id: "katui-config",
          types: [{description: "Katui connections", accept: {"application/json": [".json"]}}],
        });
      } else {
        // Only a click may prompt. Never request write or directory access.
        const permission = automatic ? await file.queryPermission({mode: "read"})
          : await file.requestPermission({mode: "read"});
        if (permission !== "granted") {
          reload.textContent = "Reconnect";
          status.textContent = permission === "denied"
            ? "File access blocked. Allow access in your browser settings and reconnect, or unlink the file."
            : "Reconnect to allow read access to " + file.name + " or unlink it.";
          return;
        }
      }
      reload.textContent = "Reload";
      if (cancelled()) return;
      const result = await readProfiles(await file.getFile());
      if (cancelled()) return;
      if (result.error) {
        status.textContent = result.error;
        return;
      }
      if (!handle) {
        try {
          await store.save(file);
          handle = file;
        } catch {
          status.textContent = "This browser could not remember the file. Import is available for this visit.";
        }
      }
      if (handle) status.textContent = "Linked to " + file.name + ". Reload to read changes.";
      if (!cancelled()) await catalog.show(result.profiles, {linked: !!handle, focus: !automatic});
    } catch (error) {
      if (cancelled() || error.name === "AbortError") return;
      status.textContent = handle ? "Cannot read the linked file. Retry or unlink it and choose it again."
        : "Cannot link this file. Try Import Katui config instead.";
    } finally {
      controls(false);
    }
  }

  // A link removed or replaced in another tab is no longer ours to use.
  store.onChange(() => {
    stale = true;
    handle = null;
    if (catalog.linked) catalog.clear();
    controls(false);
  });
  try {
    handle = await store.read();
  } catch {
    status.hidden = false;
    status.textContent = "File linking unavailable. Use Import Katui config instead.";
    return;
  }
  status.textContent = handle ? "Linked to " + handle.name + ". Reload to use this file." : hint;
  link.onclick = reload.onclick = () => load(false);
  unlink.onclick = async () => {
    controls(true);
    try {
      await store.remove();
      handle = null;
      if (catalog.linked) catalog.clear();
      status.textContent = hint;
    } catch {
      status.textContent = "Could not unlink the file. Try again or clear site data in your browser.";
    } finally {
      controls(false);
    }
  };
  // A one-time import takes precedence even if the device store opens late.
  if (!stale && handle && catalog.revision === 0) await load(true);
  else controls(false);
}
