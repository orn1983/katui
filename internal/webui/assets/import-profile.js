// The catalog and any referenced files stay in this browser. Only fill the
// normal connection form, so Connect remains the sole path to the server.
const el = id => document.getElementById(id);
const object = value => value && typeof value === "object" && !Array.isArray(value);
const text = value => typeof value === "string" && !/[\r\n\0]/.test(value);
const filename = path => text(path) && path.split(/[\\/]/).pop();

async function readConfig(input, apply) {
  const file = input.files[0];
  if (!file) return;
  let config;
  if (file.size <= 1024 * 1024) {
    try {
      config = JSON.parse(await file.text());
    } catch {
      // Parser diagnostics can quote passwords from malformed JSON.
    }
  }
  // A different profile or file may have been chosen during the read.
  if (input.files[0] !== file) return;
  if (!object(config)) {
    input.value = "";
    el("import-status").textContent = "Choose a Katui JSON configuration file up to 1 MiB.";
    return;
  }
  apply(config);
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

export function setupProfileImport() {
  const catalog = el("import-file");
  const picker = el("import-profile");
  const client = el("import-client-file");
  const status = el("import-status");
  const hint = status.textContent;
  const profiles = new Map();

  function selectProfile() {
    clearSecurity();
    const profile = profiles.get(picker.value);
    client.value = "";
    client.parentElement.hidden = !profile?.client_config;
    el("profile-name").value = picker.value;
    el("brokers").value = profile?.brokers.join(", ") ?? "";
    if (!profile) {
      status.textContent = hint;
      return;
    }
    if (profile.prompt_password) el("remember").checked = false;
    if (profile.client_config) {
      const name = filename(profile.client_config);
      el("import-client-label").textContent = name ? "Client config file · " + name : "Client config file";
      status.textContent = "Choose the client config JSON referenced by this profile or enter your login below.";
      return;
    }
    fillSecurity(profile.security ?? {}, profile);
  }

  el("connect-form").addEventListener("reset", () => profiles.clear());
  el("import-config").onclick = () => catalog.click();
  catalog.onchange = () => {
    profiles.clear();
    picker.parentElement.hidden = true;
    picker.replaceChildren(new Option("Enter manually", ""));
    selectProfile();
    readConfig(catalog, config => {
      catalog.value = "";
      for (const [name, profile] of Object.entries(config)) {
        if (!text(name) || !name.trim() || !Array.isArray(profile?.brokers) ||
            !profile.brokers.length || !profile.brokers.every(b => text(b) && b.trim())) continue;
        profiles.set(name, profile);
        picker.add(new Option(name, name));
      }
      if (!profiles.size) {
        status.textContent = "No Kafka profiles found. Choose Katui’s connections.json or enter a connection below.";
        return;
      }
      status.textContent = "Choose a profile to fill the form. The file stays in this browser.";
      picker.parentElement.hidden = false;
      picker.focus();
    });
  };
  picker.onchange = selectProfile;
  client.onchange = () => {
    clearSecurity();
    readConfig(client, config => fillSecurity(config, profiles.get(picker.value)));
  };
}
