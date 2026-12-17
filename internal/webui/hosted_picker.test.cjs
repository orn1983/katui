// Optional browser regression test. With Playwright and Chromium installed:
// node --test internal/webui/hosted_picker.test.cjs (set CHANNEL=chrome for Chrome)
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

async function openPicker(t) {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  const context = await browser.newContext();
  context.setDefaultTimeout(5000);
  const errors = [];
  t.after(async () => {
    await browser.close();
    assert.deepEqual(errors, []);
  });
  context.on("weberror", error => errors.push(error.error().message));
  let user = "alice";
  await context.route("**/*", route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin === "https://katui.test" && request.method() === "GET") {
      if (url.pathname === "/session") return route.fulfill({json: {user, name: user, session: "test", kafkaOnly: !user}});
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
