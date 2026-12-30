// Run with Playwright and Chromium using node --test internal/webui/local_picker.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

test("the local picker focuses the last profile and remembers a new choice just once", async t => {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const writes = [], errors = [];
  page.on("pageerror", err => errors.push(err.message));
  await page.route("**/*", route => {
    const req = route.request();
    const {pathname} = new URL(req.url());
    if (pathname === "/connections") return route.fulfill({json: [
      {name: "Alpha", url: "/clusters/0/"},
      {name: "Beta", url: "/clusters/1/", last_used: true},
    ]});
    if (pathname === "/clusters/0/watch" && req.method() === "PUT") {
      if (req.postDataJSON().remember) writes.push(pathname);
      return route.fulfill({status: 204});
    }
    const file = pathname === "/" ? "picker.html" : pathname === "/clusters/0/" ? "index.html" : path.basename(pathname);
    if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
    errors.push(pathname);
    return route.abort();
  });
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      static OPEN = 1;
      readyState = 1;
      close() {}
    };
  });
  await page.goto("https://katui.test/");
  await page.waitForSelector("#cluster-picker button:focus");
  assert.match(await page.innerText("button:focus"), /Beta · Last used/);
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("Enter");
  await page.waitForURL("https://katui.test/clusters/0/");
  await page.evaluate(async () => {
    const update = {connection: "Alpha", topics: [], groups: [], topic_state: "ready", group_state: "ready"};
    receiveMonitoring(update);
    await watchPending;
  });
  assert.deepEqual(writes, []);
  await page.evaluate(async () => {
    const update = {connection: "Alpha", topics: [], groups: [], topic_state: "ready", group_state: "ready", remember_profile: true};
    receiveMonitoring(update);
    receiveMonitoring(update);
    watchDetails(true);
    await watchPending;
  });
  assert.deepEqual(errors, []);
  assert.deepEqual(writes, ["/clusters/0/watch"]);
});
