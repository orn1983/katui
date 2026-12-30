// Optional browser regression test. With Playwright and Chromium installed:
// node --test internal/webui/hosted_picker.test.cjs (set CHANNEL=chrome for Chrome)
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

async function openPicker(t, session = {}) {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  const context = await browser.newContext();
  context.setDefaultTimeout(5000);
  const errors = [];
  t.after(async () => {
    await browser.close();
    assert.deepEqual(errors, []);
  });
  context.on("weberror", error => errors.push(error.error().message));
  let user = session.kafkaOnly ? "" : "alice";
  await context.route("**/*", route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin === "https://katui.test" && request.method() === "GET") {
      if (url.pathname === "/session") {
        return route.fulfill({json: {user, name: user, session: "test", kafkaOnly: !user,
          allowPlaintext: session.allowPlaintext, connection: session.connection, connecting: session.connecting}});
      }
      const file = url.pathname === "/" ? "hosted.html" : path.basename(url.pathname);
      if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
    }
    errors.push("Unexpected request: " + request.method() + " " + url.pathname);
    return route.abort();
  });

  // Substitute the OS dialog. Real file handles survive IndexedDB and reloads.
  await context.addInitScript(() => {
    if (location.origin !== "https://katui.test") return;
    window.showOpenFilePicker = async () => {
      const root = await navigator.storage.getDirectory();
      return [await root.getFileHandle("connections.json")];
    };
    if (sessionStorage.manual) delete window.showOpenFilePicker;
    if (sessionStorage.prompt) {
      FileSystemHandle.prototype.queryPermission = async () => "prompt";
      FileSystemHandle.prototype.requestPermission = async ({mode}) => {
        window.requests = (window.requests || 0) + 1;
        if (!navigator.userActivation.isActive || mode !== "read") throw Error("Unexpected request");
        delete sessionStorage.prompt;
        return "granted";
      };
    }
  });
  const page = await context.newPage();
  await page.goto("https://katui.test/");
  const catalog = name => JSON.stringify({[name]: {brokers: ["broker.test:9093"],
    security: {tls: true, sasl: {mechanism: "SCRAM-SHA-512", username: "demo", password: "test-only"}}}});
  const write = json => page.evaluate(async json => {
    const root = await navigator.storage.getDirectory();
    const file = await root.getFileHandle("connections.json", {create: true});
    const writer = await file.createWritable();
    await writer.write(json);
    await writer.close();
  }, json);
  const manual = () => page.setInputFiles("#import-file", {
    name: "manual.json", mimeType: "application/json", buffer: Buffer.from(catalog("Manual")),
  });
  const profiles = page.locator("#import-profile");
  await write(catalog("Original"));
  return {page, profiles, write, manual, catalog, login: name => { user = name; return page.reload(); }};
}

test("the connection picker warns about plaintext only when selected", async t => {
  const {page} = await openPicker(t, {allowPlaintext: true});
  await page.waitForSelector("#connect-form");
  assert.doesNotMatch(await page.innerText("#connect-form"), /TLS required/i);
  assert.equal(await page.isVisible("#plaintext-warning"), false);
  await page.selectOption("#mechanism", "plaintext");
  assert.equal(await page.isVisible("#plaintext-warning"), true);
  assert.match(await page.innerText("#plaintext-warning"), /unencrypted/i);
  assert.doesNotMatch(await page.innerText("#plaintext-warning"), /read.only/i);
  assert.equal(await page.isVisible("#credentials"), false);
  await page.selectOption("#mechanism", "SCRAM-SHA-512");
  assert.equal(await page.isVisible("#plaintext-warning"), false);
  assert.equal(await page.isVisible("#credentials"), true);
});

test("plaintext workspaces show authorized actions and keep password changes TLS-only", async t => {
  const connection = {name: "Internal", url: "/workspace/test/"};
  const {page} = await openPicker(t, {allowPlaintext: true, connection});
  await page.route("https://katui.test/workspace/test/**", route => {
    const pathName = new URL(route.request().url()).pathname;
    if (pathName.endsWith("/events")) return route.fulfill({status: 204});
    if (pathName.endsWith("/admin/fields/catalog")) return route.fulfill({json: {settings: []}});
    if (pathName.includes("/inventory/")) return route.fulfill({json: {columns: ["Name"], rows: [["demo"]]}});
    const file = pathName.endsWith("/") ? "index.html" : path.basename(pathName);
    return route.fulfill({path: path.join(__dirname, "assets", file)});
  });
  await page.click("#resume");
  await page.waitForSelector("#switch-cluster");
  const update = (anonymous, admin, produce) => page.evaluate(([anonymous, admin, produce]) => {
    receiveMonitoring({connection: "Internal", anonymous, can_admin: admin, can_produce: produce,
      topics: [{name: "orders", partitions: [0]}], groups: [], topic_state: "ready", group_state: "ready"});
  }, [anonymous, admin, produce]);
  await update(true, false, false);
  await page.click("#topics button[data-row]");
  assert.equal(await page.isVisible("#produce-button"), false);
  assert.equal(await page.isVisible("#topic-create"), false);
  await update(true, false, true);
  assert.equal(await page.isVisible("#produce-button"), true);
  assert.equal(await page.innerText("#topic-manage"), "Show info");
  assert.equal(await page.isVisible("#topic-create"), false);
  assert.equal(await page.isVisible("#group-manage"), false);
  await page.check("#tui-shortcuts");
  await page.focus("#topics button[data-row]");
  for (const key of ["d", "n"]) {
    await page.keyboard.press(key);
    assert.equal(await page.isVisible("#admin-dialog"), false);
  }
  await page.keyboard.press("p");
  assert.equal(await page.isVisible("#produce-dialog"), true);
  await page.keyboard.press("Escape");
  await update(true, true, true);
  assert.match(await page.innerText("#access-mode"), /Admin .* produce .* Anonymous plaintext/);
  await page.click("#produce-button");
  assert.equal(await page.isVisible("#produce-dialog"), true);
  await page.keyboard.press("Escape");
  await page.click("#topic-create");
  assert.equal(await page.isVisible("#admin-dialog"), true);
  await page.keyboard.press("Escape");
  await page.click("#acls-tab");
  assert.equal(await page.isVisible("#acls-panel .inventory-create"), true);
  await page.click("#scram-tab");
  await page.click("#scram-panel button[data-row]");
  assert.equal(await page.isVisible("#scram-panel .inventory-create"), false);
  assert.equal(await page.isVisible("#scram-panel .inventory-edit"), false);
  assert.equal(await page.isEnabled("#scram-panel .inventory-delete"), true);
  for (const key of ["n", "e", "Enter"]) {
    await page.keyboard.press(key);
    assert.equal(await page.isVisible("#admin-dialog"), false);
  }
  await update(false, true, true);
  assert.equal(await page.isVisible("#scram-panel .inventory-create"), true);
  assert.equal(await page.isVisible("#scram-panel .inventory-edit"), true);
});

test("a failed switch keeps the current cluster resumable and the imported profile ready to retry", async t => {
  const session = {kafkaOnly: true, connection: {name: "Original", url: "/workspace/old/"}};
  const {page, manual, profiles} = await openPicker(t, session);
  const attempts = [];
  await page.route("https://katui.test/connect", route => {
    const {name, brokers, replace} = route.request().postDataJSON();
    attempts.push({name, brokers, replace});
    if (attempts.length === 1) return route.fulfill({status: 502, body: "Broker unavailable"});
    session.connection = {name, url: "/workspace/new/"};
    return route.fulfill({json: session.connection});
  });
  await page.route("https://katui.test/workspace/new/", route => route.fulfill({contentType: "text/html", body: "New workspace"}));
  await page.waitForSelector("#connect-form");
  assert.equal(await page.innerText("#connect-title"), "Switch cluster");
  await manual();
  await profiles.selectOption("Manual");
  await page.click("#connect-submit");
  await page.getByText("Broker unavailable").waitFor();
  assert.match(await page.innerText("#current-name"), /Original/);
  await page.click("#resume", {trial: true});
  await page.click("#disconnect", {trial: true});
  assert.equal(await profiles.inputValue(), "Manual");
  // A switch reuses the login cookie. The response already identifies the new workspace.
  let sessionReads = 0;
  page.on("request", request => { if (request.url() === "https://katui.test/session") sessionReads++; });
  await page.click("#connect-submit");
  await page.waitForURL("https://katui.test/workspace/new/");
  assert.equal(sessionReads, 0);
  const expected = {name: "Manual", brokers: "broker.test:9093", replace: "/workspace/old/"};
  assert.deepEqual(attempts, [expected, expected]);
});

for (const offline of [false, true]) {
  const recovery = offline ? "after the network returns" : "immediately";
  test(`a lost switch response recovers the actual workspace ${recovery} without resubmitting`, async t => {
    const session = {kafkaOnly: true, connection: {name: "Original", url: "/workspace/old/"}};
    const {page, manual, profiles} = await openPicker(t, session);
    const attempts = [];
    await page.route("https://katui.test/connect", route => {
      attempts.push(route.request().postDataJSON().replace);
      session.connection = {name: "Manual", url: "/workspace/new/"};
      return route.abort();
    });
    await page.route("https://katui.test/workspace/new/", route => route.fulfill({contentType: "text/html", body: "New workspace"}));
    await page.waitForSelector("#connect-form");
    await manual();
    await profiles.selectOption("Manual");
    if (offline) await page.route("https://katui.test/session", route => route.abort());
    await page.click("#connect-submit");
    if (offline) {
      const check = page.getByRole("button", {name: "Check connection"});
      await check.waitFor();
      for (const id of ["resume", "disconnect", "connect-submit"]) {
        assert.equal(await page.locator(`#${id}:visible:enabled:not([inert] *)`).count(), 0, id);
      }
      await page.unroute("https://katui.test/session");
      await check.click();
    }
    await page.locator("#current-name").filter({hasText: "Manual"}).waitFor();
    await page.click("#resume");
    await page.waitForURL("https://katui.test/workspace/new/");
    assert.deepEqual(attempts, ["/workspace/old/"]);
  });
}

test("a pending switch keeps stale actions locked until the original cluster is confirmed", async t => {
  const session = {connection: {name: "Original", url: "/workspace/old/"}};
  const {page, manual, profiles} = await openPicker(t, session);
  let attempts = 0;
  await page.route("https://katui.test/connect", route => {
    attempts++;
    session.connecting = true;
    return route.abort();
  });
  await manual();
  await profiles.selectOption("Manual");
  await page.click("#connect-submit");
  await page.getByText(/Still connecting/).waitFor();
  assert.equal(await page.isVisible("#current-profile"), false);
  session.connecting = false;
  await page.getByRole("button", {name: "Check connection"}).click();
  await page.getByText("Connected to Original").waitFor();
  await page.click("#resume", {trial: true});
  await page.click("#connect-submit", {trial: true});
  assert.equal(await profiles.inputValue(), "Manual");
  assert.equal(attempts, 1);
});

test("a stale switch reloads the other tab's cluster without retrying", async t => {
  const session = {connection: {name: "Original", url: "/workspace/old/"}};
  const {page, manual, profiles} = await openPicker(t, session);
  const attempts = [];
  await page.route("https://katui.test/connect", route => {
    attempts.push(route.request().postDataJSON().replace);
    session.connection = {name: "Other cluster", url: "/workspace/other/"};
    return route.fulfill({status: 409, body: "Connection changed"});
  });
  await page.waitForSelector("#connect-form");
  await manual();
  await profiles.selectOption("Manual");
  await page.click("#connect-submit");
  await page.locator("#current-name").filter({hasText: "Other cluster"}).waitFor();
  assert.deepEqual(attempts, ["/workspace/old/"]);
  assert.equal(await page.inputValue("#password"), "");
});

test("linking is scoped by account, refreshes the file and only prompts on click", async t => {
  const {page, profiles, login, write, catalog} = await openPicker(t);
  await page.click("#link-config");
  await profiles.selectOption("Original");
  assert.equal(await page.inputValue("#password"), "test-only");
  await write(catalog("Updated"));
  await page.reload();
  await profiles.waitFor();
  assert.equal(await page.inputValue("#password"), "");
  await profiles.selectOption("Updated");

  for (const other of ["bob", ""]) {
    await login(other);
    await page.waitForSelector("#link-config");
    assert.equal(await profiles.isVisible(), false);
  }
  await page.evaluate(() => sessionStorage.prompt = "1");
  await login("alice");
  await page.getByRole("button", {name: "Reconnect", exact: true}).click();
  await profiles.selectOption("Updated");
  assert.equal(await page.evaluate(() => window.requests), 1);
  await page.check("#remember");
  const other = await page.context().newPage();
  await other.goto(page.url());
  await other.selectOption("#import-profile", "Updated");
  await page.click("#unlink-config");
  await profiles.waitFor({state: "hidden"});
  assert.equal(await page.inputValue("#password"), "");
  assert.equal(await page.isChecked("#remember"), false);
  await other.waitForSelector("#import-profile", {state: "hidden"});
  assert.equal(await other.inputValue("#password"), "");
  await page.reload();
  await page.waitForSelector("#link-config");
  assert.equal(await profiles.isVisible(), false);
});

test("failed links and unsupported browsers keep one-time import usable", async t => {
  const {page, profiles, manual, write, catalog} = await openPicker(t);
  await write('{"password":"sensitive text"');
  await page.click("#link-config");
  await page.getByText(/up to 1 MiB/).waitFor();
  assert.doesNotMatch(await page.innerText("body"), /sensitive text/);
  assert.equal(await profiles.isVisible(), false);

  await write(catalog("Unsaved"));
  await page.evaluate(() => { IDBObjectStore.prototype.put = () => { throw Error("blocked"); }; });
  await page.click("#link-config");
  await profiles.selectOption("Unsaved");
  assert.equal(await page.isVisible("#unlink-config"), false);
  await page.evaluate(() => { window.showOpenFilePicker = async () => { throw new DOMException("", "AbortError"); }; });
  await page.click("#link-config");
  assert.equal(await page.inputValue("#password"), "test-only");

  await page.evaluate(() => sessionStorage.manual = "1");
  await page.reload();
  await page.waitForSelector("#remember:enabled");
  assert.equal(await page.isVisible("#link-config"), false);
  await manual();
  await profiles.selectOption("Manual");
  assert.equal(await page.inputValue("#brokers"), "broker.test:9093");
});

test("a delayed linked reload cannot overwrite a one-time import", async t => {
  const {page, profiles, manual} = await openPicker(t);
  await page.click("#link-config");
  await profiles.selectOption("Original");
  await page.evaluate(() => {
    const read = FileSystemFileHandle.prototype.getFile;
    FileSystemFileHandle.prototype.getFile = async function () {
      await new Promise(resolve => { window.resumeRead = resolve; });
      return read.call(this);
    };
  });
  await page.click("#reload-config");
  await page.waitForFunction(() => !!window.resumeRead);
  await manual();
  await profiles.selectOption("Manual");
  await page.evaluate(() => window.resumeRead());
  await page.waitForSelector("#unlink-config:enabled");
  await page.click("#unlink-config");
  await page.waitForSelector("#link-config");
  assert.equal(await profiles.inputValue(), "Manual");
  assert.equal(await page.inputValue("#password"), "test-only");
});

async function recentPicker(t, session = {}) {
  const picker = await openPicker(t, session);
  const {page} = picker;
  const attempts = [];
  const url = "/workspace/connected/";
  await page.route("https://katui.test/connect", route => {
    const {name} = route.request().postDataJSON();
    attempts.push(name);
    if (session.reject) return route.fulfill({status: 502, body: "Broker unavailable"});
    session.connection = {name, url};
    return route.fulfill({json: session.connection});
  });
  await page.route("https://katui.test" + url, route => route.fulfill({contentType: "text/html", body: "Connected"}));
  const reopen = async () => {
    await page.waitForURL("https://katui.test" + url);
    session.connection = null;
    await page.goto("https://katui.test/");
    await page.waitForSelector("#remember:enabled");
  };
  return {...picker, attempts, reopen};
}

test("the last successful saved profile comes first and stays scoped to the signed-in account", async t => {
  const session = {};
  const {page, login, attempts, reopen} = await recentPicker(t, session);
  for (const name of ["Alpha", "Bravo"]) {
    await page.fill("#profile-name", name);
    await page.fill("#brokers", "broker.test:9093");
    await page.fill("#username", "demo");
    await page.fill("#password", "test-only");
    await page.check("#remember");
    await page.click("#connect-submit");
    await reopen();
  }
  const first = page.locator("#saved-profiles button[data-row]").first();
  assert.match(await first.innerText(), /^Bravo/);
  assert.equal(await first.evaluate(el => el === document.activeElement), true);
  await page.getByRole("button", {name: /Connect to Alpha/}).click();
  await reopen();
  assert.match(await first.innerText(), /^Alpha/);
  await page.fill("#profile-name", "One-off");
  await page.fill("#brokers", "manual.test:9093");
  await page.fill("#username", "demo");
  await page.fill("#password", "not-persisted");
  await page.click("#connect-submit");
  await page.waitForURL("https://katui.test/workspace/connected/");
  await page.goto("https://katui.test/");
  await page.waitForSelector("#remember:enabled");
  assert.equal(await page.innerText("#current-name"), "One-off");
  assert.match(await first.innerText(), /^Alpha/);
  assert.equal(await first.evaluate(el => el === document.activeElement), true);
  await page.route("https://katui.test/disconnect", route => {
    session.connection = null;
    return route.fulfill({status: 204});
  });
  await page.click("#disconnect");
  await page.waitForSelector("#current-profile", {state: "hidden"});
  await page.waitForSelector("#remember:enabled");
  assert.equal(await first.evaluate(el => el === document.activeElement), true);
  session.reject = true;
  await page.getByRole("button", {name: /Connect to Bravo/}).click();
  await page.getByText("Broker unavailable").waitFor();
  await login("bob");
  await page.waitForSelector("#remember:enabled");
  assert.equal(await page.isVisible("#saved"), false);
  await login("alice");
  await page.waitForSelector("#remember:enabled");
  assert.match(await first.innerText(), /^Alpha/);
  assert.equal(await first.evaluate(el => el === document.activeElement), true);
  page.once("dialog", dialog => dialog.accept());
  await page.getByRole("button", {name: /Forget Alpha/}).click();
  await page.getByText("Last used").waitFor({state: "hidden"});
  assert.match(await first.innerText(), /^Bravo/);
  assert.deepEqual(attempts, ["Alpha", "Bravo", "Alpha", "One-off", "Bravo"]);
});

test("Kafka-only preselects the linked profile after a successful connection without resubmitting", async t => {
  const {page, profiles, write, catalog, attempts, reopen} = await recentPicker(t, {kafkaOnly: true});
  const entries = {...JSON.parse(catalog("First")), ...JSON.parse(catalog("Last"))};
  await write(JSON.stringify(entries));
  await page.click("#link-config");
  await profiles.selectOption("Last");
  await page.click("#connect-submit");
  await reopen();
  await page.waitForFunction(() => document.getElementById("import-profile").value === "Last");
  assert.equal(await page.inputValue("#username"), "demo");
  assert.equal(await page.isChecked("#remember"), false);
  assert.equal(await page.isVisible("#saved"), false);
  assert.doesNotMatch(await page.evaluate(() => JSON.stringify(localStorage)), /broker\.test|test-only|demo|workspace|Last/);
  entries.Last.brokers = ["changed.test:9093"];
  await write(JSON.stringify(entries));
  await page.reload();
  await page.waitForSelector("#reload-config:enabled");
  assert.equal(await profiles.inputValue(), "");
  assert.equal(await page.inputValue("#password"), "");
  assert.deepEqual(attempts, ["Last"]);
});

test("one-time imports preselect only when reimported by the same user and tolerate blocked storage", async t => {
  const {page, profiles, manual, login, reopen, attempts} = await recentPicker(t);
  await manual();
  await profiles.selectOption("Manual");
  await page.click("#connect-submit");
  await reopen();
  assert.equal(await profiles.isVisible(), false);
  assert.equal(await page.inputValue("#password"), "");
  await manual();
  await page.waitForFunction(() => document.getElementById("import-profile").value === "Manual");
  await login("bob");
  await page.waitForSelector("#remember:enabled");
  await manual();
  await profiles.waitFor();
  assert.equal(await profiles.inputValue(), "");
  await page.addInitScript(() => Object.defineProperty(window, "localStorage", {
    get() { throw new Error("Storage disabled"); },
  }));
  await login("alice");
  await page.waitForSelector("#remember:enabled");
  await manual();
  await profiles.waitFor();
  assert.equal(await profiles.inputValue(), "");
  await profiles.selectOption("Manual");
  await page.click("#connect-submit");
  await reopen();
  assert.deepEqual(attempts, ["Manual", "Manual"]);
});
