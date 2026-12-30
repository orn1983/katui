import {setupProfileImport} from "./import-profile.js";

// Hosted mode starts with a connection picker and no Kafka client.
// Keep the session binding and the profile secret in this module, never in a URL.
const el = id => document.getElementById(id);
const encoder = new TextEncoder();
const form = el("connect-form");
const updates = typeof BroadcastChannel === "function" ? new BroadcastChannel("katui-session") : null;
let login;
let leaving = false;

function leave(path) {
  // SSE closure and a cross-tab invalidation can arrive together. Replacing
  // the page a second time can cancel the first navigation mid-flight.
  if (leaving) return;
  leaving = true;
  document.body.hidden = true;
  form?.reset();
  location.replace(path);
}

async function request(path, data) {
  const options = {redirect: "error", cache: "no-store"};
  if (data) {
    options.method = "POST";
    options.headers = {"Content-Type": "application/json", "X-Katui-Session": login.session};
    options.body = JSON.stringify(data);
  }
  const response = await fetch(path, options);
  if (response.status === 401) {
    leave("/signed-out");
    throw new Error("Session expired.");
  }
  if (response.status === 409 && path === "/disconnect") await checkSession(true);
  if (!response.ok) throw new Error((await response.text()).trim() || "Request failed.");
  if (response.status !== 204) return response.json();
}

function workspaceURL(url) {
  if (!/^\/workspace\/[A-Za-z0-9_-]+\/$/.test(url)) throw new Error("Invalid workspace address.");
  return url;
}

async function checkSession(force = false) {
  if (leaving || (form?.inert && !force)) return;
  const previous = login.connection?.url;
  try {
    const current = await request("/session");
    if (login.session !== current.session || (previous === login.connection?.url && previous !== current.connection?.url)) return leave("/");
    return current;
  } catch {
    // Let the event stream retry a transient network failure.
  }
}

async function startSession() {
  login = await request("/session");
  if (!form && login.connection?.url !== location.pathname) {
    leave("/");
    return;
  }
  el("account").textContent = el("account").title = login.kafkaOnly ? "Kafka only" : login.name;
  for (const id of ["disconnect", "logout"]) {
    const button = el(id);
    button.hidden = id === "disconnect" ? !login.connection : !!login.kafkaOnly;
    button.onclick = async () => {
      button.disabled = true;
      try {
        await request("/" + id, id === "disconnect" ? {url: login.connection.url} : {});
        updates?.postMessage(null);
        leave(id === "logout" ? "/signed-out" : "/");
      } catch (error) {
        el("session-status").textContent = error.message;
        button.disabled = false;
      }
    };
  }
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) checkSession();
  });
  // Another tab may have changed accounts, disconnected, or signed out.
  // Broadcast only an invalidation. Recheck ownership against the server.
  if (updates) {
    updates.onmessage = event => { if (event.data === null) checkSession(); };
    updates.postMessage(null);
  }
  // A restored page must never expose a previous user's records or form.
  window.addEventListener("pagehide", () => {
    leaving = true;
    updates?.close();
    document.body.hidden = true;
    form?.reset();
  });
  window.addEventListener("pageshow", event => {
    if (event.persisted) location.reload();
  });
  // The server owns the deadline. Local wall clocks may differ.
  if (login.expiresInMS > 0) setTimeout(() => leave("/signed-out"), login.expiresInMS);
  return true;
}

export async function startWorkspace() {
  const current = await startSession();
  if (!current) return;
  el("switch-cluster").onclick = () => {
    if ((readerBusy || activeReaderStates.has(readerState) || records.size) &&
        !confirm("Opening the cluster picker stops this tab’s reader and clears its buffered records. Continue?")) return;
    leave("/");
  };
  el("account-actions").hidden = false;
  return {scope: login.connection.schemaScope, checkSession};
}

// OIDC binds saved profiles to the signed-in account. Kafka-only mode has
// no external identity and uses a distinct browser-only storage scope.
function profileScope() {
  return encoder.encode(login.kafkaOnly ? "katui/kafka-only/v1" : login.user);
}

function profileStore() {
  return new Promise((resolve, reject) => {
    const open = indexedDB.open("katui-connections", 1);
    open.onerror = () => reject(open.error);
    open.onupgradeneeded = () => {
      open.result.createObjectStore("profiles", {keyPath: ["scope", "id"]}).createIndex("scope", "scope");
    };
    open.onsuccess = () => {
      const db = open.result;
      db.onversionchange = () => db.close();
      window.addEventListener("pagehide", () => db.close());
      resolve((mode, action) => new Promise((done, fail) => {
        const tx = db.transaction("profiles", mode);
        const result = action(tx.objectStore("profiles"));
        tx.onabort = () => fail(tx.error);
        tx.oncomplete = () => done(result.result);
      }));
    };
  });
}

// Keep file handles outside the encrypted profile index for this account.
// The prefix cannot collide with the base64 scopes used for saved profiles.
function configLink(scope, store) {
  const key = ["link:" + scope, "connections"];
  async function change(action) {
    await store("readwrite", action);
    updates?.postMessage(key[0]);
  }
  return {
    read: async () => (await store("readonly", profiles => profiles.get(key)))?.handle,
    save: handle => change(profiles => profiles.put({scope: key[0], id: key[1], handle})),
    remove: () => change(profiles => profiles.delete(key)),
    onChange: notify => updates?.addEventListener("message", event => {
      if (event.data === key[0]) notify();
    }),
  };
}

async function profileKey({key, id}) {
  return crypto.subtle.deriveKey({
    name: "HKDF", hash: "SHA-256", salt: profileScope(), info: encoder.encode("katui-profile/" + id)
  }, key, {name: "AES-GCM", length: 256}, false, ["encrypt", "decrypt"]);
}

async function saveProfile(data, scope, store) {
  const key = await crypto.subtle.importKey("raw", crypto.getRandomValues(new Uint8Array(32)), "HKDF", false, ["deriveKey"]);
  const entry = {scope, id: crypto.randomUUID(), key, iv: crypto.getRandomValues(new Uint8Array(12))};
  entry.ciphertext = await crypto.subtle.encrypt({name: "AES-GCM", iv: entry.iv},
    await profileKey(entry), encoder.encode(JSON.stringify(data)));
  await store("readwrite", profiles => profiles.add(entry));
  return entry.id;
}

// Remember only a saved profile ID or a fingerprint of a file entry. Never
// copy imported credentials, form fields or workspace URLs into preferences.
function profilePreference(scope) {
  const key = "katui-last-profile/" + scope;
  function read() {
    try { return localStorage.getItem(key); } catch { return null; }
  }
  function save(id) {
    try {
      if (id) localStorage.setItem(key, id);
      else localStorage.removeItem(key);
    } catch {} // A blocked preference store must not interrupt a connection.
  }
  async function fileID(name, brokers) {
    try {
      const hash = await crypto.subtle.digest("SHA-256", encoder.encode(JSON.stringify([scope, name, brokers])));
      return "file:" + btoa(String.fromCharCode(...new Uint8Array(hash)));
    } catch { return null; }
  }
  return {read, save, fileID};
}

async function readProfile(entry) {
  const bytes = await crypto.subtle.decrypt({name: "AES-GCM", iv: entry.iv}, await profileKey(entry), entry.ciphertext);
  return JSON.parse(new TextDecoder().decode(bytes));
}

function connectionFields() {
  const mechanism = el("mechanism").value;
  const plaintext = mechanism === "plaintext";
  const sasl = !plaintext && !!mechanism;
  el("remember-label").textContent = plaintext ? "Save connection on this device" : "Save credentials on this device";
  el("plaintext-warning").hidden = !plaintext;
  el("broker-hint").textContent = plaintext
    ? "Enter one approved plaintext bootstrap address. The default port is 9092."
    : "Separate approved brokers with commas. The default port is 9092.";
  el("certificates").hidden = plaintext;
  for (const id of ["ca", "cert", "key"]) el(id).disabled = plaintext;
  el("credentials").hidden = !sasl;
  el("username").disabled = el("password").disabled = !sasl;
  const required = !sasl || el("ca").required || el("cert").required;
  el("cert-hint").textContent = required ? "· required" : "· optional";
  if (!mechanism) el("certificates").open = true;
}

function anonymousConnection({name, brokers}) {
  if (!login.allowPlaintext) throw new Error("Anonymous plaintext is disabled on this server.");
  return {name, brokers, plaintext: true};
}

async function formData() {
  const mechanism = el("mechanism").value;
  const name = el("profile-name").value.trim();
  const brokers = el("brokers").value.trim();
  if (mechanism === "plaintext") return anonymousConnection({name, brokers});
  const data = {
    name, brokers, mechanism,
    username: mechanism ? el("username").value : "", password: mechanism ? el("password").value : "",
  };
  if (!mechanism || el("cert").files.length || el("key").files.length) {
    if (!el("cert").files.length || !el("key").files.length) {
      el("certificates").open = true;
      throw new Error("Choose both a client certificate and a private key.");
    }
  }
  for (const name of ["ca", "cert", "key"]) {
    const file = el(name).files[0];
    if (file && (!file.size || file.size > 1024 * 1024)) throw new Error("Use nonempty PEM files totaling less than 1 MiB.");
    data[name] = file ? await file.text() : "";
  }
  return data;
}

function showCurrent({name, url}) {
  el("current-profile").hidden = el("disconnect").hidden = false;
  el("current-name").textContent = name;
  el("resume").onclick = () => leave(workspaceURL(url));
  el("connect-title").textContent = "Switch cluster";
  el("session-status").textContent = "Switching replaces the current connection in all tabs.";
}

function setPickerBusy(busy) {
  form.inert = el("saved").inert = el("current-profile").inert = busy;
}

// A lost response can hide a successful switch. Check the session without
// replaying credentials. A changed login or workspace reloads the picker.
async function reconcileConnection(message) {
  const retry = el("check-connection");
  const status = el("session-status");
  retry.disabled = true;
  el("current-profile").hidden = true;
  status.textContent = "Checking the active connection…";
  const current = await checkSession(true);
  if (leaving) return;
  if (!current || current.connecting) {
    status.textContent = current ? "Still connecting. Check again shortly." : "Unable to confirm the active cluster. Check again when online.";
    retry.hidden = retry.disabled = false;
    retry.onclick = () => reconcileConnection(message);
    retry.focus();
    return;
  }
  retry.hidden = true;
  status.textContent = "";
  if (login.connection) showCurrent(login.connection);
  setPickerBusy(false);
  el("connect-status").textContent = message;
  el("connect-status").scrollIntoView({block: "nearest"});
}

async function connect(load, save) {
  if (form.inert) return;
  const status = el("connect-status");
  setPickerBusy(true);
  status.textContent = "Connecting…";
  let submitted = false;
  try {
    const data = await load();
    // Scope replacement to the workspace we saw. Never save its URL with a profile.
    submitted = true;
    const connection = await request("/connect", {...data, replace: login.connection?.url});
    const url = workspaceURL(connection.url);
    if (login.kafkaOnly && !login.connection) {
      // The first Kafka-only login issues a private workspace cookie.
      login = await request("/session");
      if (login.connection?.url !== url) return leave("/");
    } else {
      login.connection = connection;
    }
    if (save) {
      try {
        await save(data);
      } catch {
        form.reset();
        connectionFields();
        status.textContent = "";
        setPickerBusy(false);
        showCurrent(login.connection);
        updates?.postMessage(null);
        el("session-status").textContent = "Connected, but this browser could not save the profile.";
        return;
      }
    }
    // Starting the workspace notifies any other open tabs after saving.
    leave(url);
  } catch (error) {
    if (leaving) return;
    if (submitted) {
      status.textContent = "";
      return reconcileConnection(error.message);
    }
    setPickerBusy(false);
    status.textContent = error.message;
    status.scrollIntoView({block: "nearest"});
  }
}

async function savedProfiles(scope, store, preference) {
  const rows = el("saved-profiles");
  const last = preference.read();
  let preferred;
  for (const entry of await store("readonly", profiles => profiles.index("scope").getAll(scope))) {
    const row = document.createElement("div");
    row.className = "profile-row";
    const open = document.createElement("button");
    const forget = document.createElement("button");
    const index = [scope, entry.id];
    try {
      const {name, brokers, username, plaintext} = await readProfile(entry);
      const identity = plaintext ? "Anonymous plaintext" : username || "mTLS";
      open.textContent = [name, brokers, identity].join(" · ");
      if (plaintext && !login.allowPlaintext) {
        open.textContent += " (disabled on this server)";
        open.disabled = true;
      }
      open.setAttribute("aria-label", "Connect to " + open.textContent);
      open.dataset.row = "";
      open.onclick = () => connect(async () => {
        const current = await store("readonly", profiles => profiles.get(index));
        if (!current) throw new Error("This profile has been removed. Reload to refresh the list.");
        const profile = await readProfile(current);
        return profile.plaintext ? anonymousConnection(profile) : profile;
      }, () => preference.save(entry.id));
    } catch {
      open.textContent = "Unable to unlock this profile";
      open.disabled = true;
    }
    forget.textContent = "Forget";
    forget.setAttribute("aria-label", "Forget " + open.textContent);
    forget.onclick = async () => {
      if (!confirm("Remove " + open.textContent + " from this browser?")) return;
      try {
        await store("readwrite", profiles => profiles.delete(index));
        if (preference.read() === entry.id) preference.save(null);
        row.remove();
        el("saved").hidden = !rows.childElementCount;
      } catch {
        el("session-status").textContent = "Could not remove this profile from browser storage.";
      }
    };
    row.append(open, forget);
    if (!open.disabled && entry.id === last) {
      preferred = open;
      row.insertBefore(document.createTextNode("Last used"), forget);
      rows.prepend(row);
    } else rows.append(row);
  }
  el("saved").hidden = !rows.childElementCount;
  if (document.activeElement === document.body) preferred?.focus();
}

async function startPicker() {
  const preferences = displayPreferences();
  document.documentElement.dataset.theme = preferences.theme;
  if (!await startSession()) return;
  el("session-status").textContent = "";
  if (login.connection) showCurrent(login.connection);
  let store;
  let scope;
  let preference;
  const imported = setupProfileImport(() => preference);
  form.onsubmit = event => {
    event.preventDefault();
    const remember = el("remember").checked;
    const selected = imported.selected();
    connect(formData, async data => {
      if (remember) preference.save(await saveProfile(data, scope, store));
      else if (preference && selected && selected.name === data.name && selected.brokers === data.brokers) {
        const id = await preference.fileID(selected.name, selected.brokers);
        if (id) preference.save(id);
      }
    });
  };
  if (login.allowPlaintext) el("mechanism").add(new Option("Anonymous plaintext (no TLS)", "plaintext"));
  el("mechanism").onchange = connectionFields;
  if (login.kafkaOnly) {
    el("storage-hint").textContent = "Anyone using this browser profile can reuse saved logins. Leave unchecked on shared devices.";
  }
  connectionFields();
  form.hidden = false;
  try {
    const hash = await crypto.subtle.digest("SHA-256", profileScope());
    scope = btoa(String.fromCharCode(...new Uint8Array(hash)));
    preference = profilePreference(scope);
    store = await profileStore();
    if (!leaving && typeof window.showOpenFilePicker === "function") {
      imported.enableLinking(configLink(scope, store));
    }
    await savedProfiles(scope, store, preference);
    el("remember").disabled = false;
  } catch {
    el("storage-hint").textContent = "Device storage unavailable. Credentials will last for this session only.";
  }
}

if (form) startPicker().catch(() => {
  el("session-status").textContent = "Could not open your session. Reload to try again.";
});
