// Run with Playwright and Chromium using node --test internal/webui/large_payload.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

async function messages(t) {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      static OPEN = 1;
      readyState = 1;
    };
  });
  await page.route("**/*", route => {
    const req = route.request();
    const {pathname} = new URL(req.url());
    if (pathname === "/watch") return route.fulfill({status: 204});
    const file = pathname === "/" ? "index.html" : path.basename(pathname);
    if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
    errors.push(req.method() + " " + pathname);
    return route.abort();
  });
  await page.goto("https://katui.test/");
  await page.check("#tui-shortcuts");
  await page.click("#messages-tab");
  return page;
}

test("large records stay in preview until explicitly opened in the inspector or comparison", async t => {
  const page = await messages(t);
  const lookups = [];
  let downloads = 0, resume;
  const delayed = new Promise(resolve => { resume = resolve; });
  const raw = JSON.stringify({rows: Array(465).fill("a".repeat(992)), tail: "last-row"});
  const pretty = JSON.stringify(JSON.parse(raw), null, 2);
  await page.route("**/payload/inspect", route => {
    const {partition, offset, mode} = route.request().postDataJSON();
    lookups.push([partition, offset, mode]);
    if (offset === "53") return delayed.then(() => route.fulfill({json: {format: "json", text: "stale"}}));
    if (offset === "54") return route.fulfill({json: {format: "json", text: pretty}});
    if (offset === "55") return route.fulfill({status: 404});
    return route.fulfill({status: 413, body: "Too large to inspect"});
  });
  await page.route(/\/payload\?/, route => {
    if (new URL(route.request().url()).searchParams.get("offset") !== "54") return route.fallback();
    downloads++;
    return route.fulfill({body: raw});
  });
  await page.evaluate(() => { navigator.clipboard.writeText = async text => { window.copied = text; }; });
  const append = (...offsets) => page.evaluate(({size, preview, offsets}) => {
    receiveRecords({id: 0, state: "READING", matched: offsets.length, scanned: offsets.length,
      records: offsets.map(offset => ({
        partition: 0, offset, key_missing: true, value_bytes: size, can_download: offset !== "57",
        value: {encoding: "text", text: Number(offset) <= 54 ? preview : "preview " + offset, truncated: true},
      }))});
  }, {size: raw.length, preview: raw.slice(0, 8192), offsets});
  const row = offset => page.locator("#records button").filter({has: page.getByText(offset, {exact: true})});
  const shown = offset => page.locator("#record-meta").filter({hasText: "Offset " + offset}).waitFor();

  // Both Auto and an explicit decoder must stay on the streamed prefix while following.
  await page.check("#follow-records");
  await append("53");
  await shown("53");
  await page.selectOption("#payload-view", "json");
  await append("54");
  await shown("54");
  await page.click("#topics-tab");
  await page.click("#messages-tab");
  assert.match(await page.innerText("#payload-preview"), /8 KiB of/);
  assert.equal(await page.textContent("#payload"), raw.slice(0, 8192));
  assert.deepEqual(lookups, []);
  assert.equal(downloads, 0);
  await page.click("#open-full-value");
  await page.waitForSelector("#structured-payload pre");
  assert.equal(await page.isChecked("#follow-records"), false);
  await append("55", "56", "57");
  await row("57").waitFor();
  assert.deepEqual(lookups, [[0, "54", "json"]]);
  assert.equal(await page.textContent("#structured-payload pre"), pretty);
  assert.equal(await page.isVisible("#payload-preview"), false);
  await page.click("#find-payload");
  await page.fill("#payload-search", "last-row");
  assert.equal(await page.innerText("#payload-search-result"), "1 / 1");
  await page.click("#payload-search-close");
  await page.click("#copy");
  assert.equal(await page.evaluate(() => window.copied), pretty);
  await page.keyboard.press("g");
  await page.waitForFunction(length => window.copied?.length === length, raw.length);
  assert.equal(await page.evaluate(() => window.copied), raw);
  assert.equal(await page.isVisible("#open-full-value"), false);
  await page.selectOption("#payload-view", "raw");
  assert.equal(await page.isVisible("#payload-preview"), true);
  assert.equal(downloads, 1);
  await page.click("#open-full-value");
  await page.waitForSelector("#structured-payload pre");
  assert.equal(downloads, 2);
  assert.equal(await page.textContent("#structured-payload pre"), raw);
  assert.equal(await page.isVisible("#payload-preview"), false);
  await page.click("#copy");
  assert.equal(await page.evaluate(() => window.copied), raw);

  // Moving to another record while the full value is in flight cancels that request.
  await page.selectOption("#payload-view", "json");
  await page.waitForSelector("#open-full-value");
  await row("53").click();
  await shown("53");
  const started = page.waitForRequest("**/payload/inspect");
  await page.keyboard.press("v");
  await started;
  const aborted = page.waitForEvent("requestfailed", req => req.url().endsWith("/payload/inspect"));
  await page.keyboard.press("k");
  await shown("54");
  resume();
  await aborted;
  assert.equal(await page.textContent("#payload"), raw.slice(0, 8192));
  assert.equal(await page.isVisible("#structured-payload"), false);

  for (const [offset, reason] of [["55", /no longer retained/], ["56", /Too large/], ["57", /unavailable/]]) {
    await row(offset).click();
    await page.locator("#payload").filter({hasText: "preview " + offset}).waitFor();
    assert.equal(await page.isVisible("#open-full-value"), offset !== "57");
    if (offset !== "57") await page.click("#open-full-value");
    await page.locator("#inspection-state").filter({hasText: reason}).waitFor();
    const notice = await page.innerText("#inspection-state");
    assert.match(notice, /Showing preview/);
    assert.equal(await page.isVisible("#structured-payload"), false);
    assert.equal(await page.isVisible("#download-payload"), offset !== "57");
    assert.equal(await page.isEnabled("#find-payload"), true);
    await page.click("#copy");
    assert.equal(await page.evaluate(() => window.copied), "preview " + offset);
  }
  assert.deepEqual(lookups, ["54", "53", "55", "56"].map(offset => [0, offset, "json"]));

  // Scrolling a zoomed list shouldn't read every large value from Kafka.
  lookups.length = 0;
  await page.keyboard.press("b");
  await page.keyboard.press("z");
  await row("54").click();
  await page.waitForFunction(() => !drawPending);
  await page.evaluate(() => { window.copied = null; });
  await page.keyboard.press(".");
  assert.equal(await page.evaluate(() => window.copied === null), true);
  assert.equal(await page.isDisabled("#copy"), true);
  assert.equal(await page.isDisabled("#find-payload"), true);
  await page.keyboard.press("g");
  await page.waitForFunction(() => window.copied !== null);
  assert.equal(await page.evaluate(() => window.copied), raw);
  assert.deepEqual(lookups, []);
  await page.keyboard.press("z");
  await page.waitForSelector("#open-full-value");
  assert.deepEqual(lookups, []);
  await page.keyboard.press("v");
  await page.waitForSelector("#structured-payload pre.json");
  await page.keyboard.press(".");
  assert.equal(await page.evaluate(() => window.copied), pretty);
  assert.equal(await page.isEnabled("#find-payload"), true);
  assert.deepEqual(lookups, [[0, "54", "json"]]);

  // Comparison should only decode the requested side, even for a tree view.
  lookups.length = 0;
  await row("57").click();
  await page.locator("#payload").filter({hasText: "preview 57"}).waitFor();
  await page.selectOption("#payload-view", "tree");
  assert.equal(await page.innerText("#payload"), "preview 57");
  await page.check('input[aria-label="Check Partition 0 · Offset 54"]');
  await page.check('input[aria-label="Check Partition 0 · Offset 55"]');
  await page.check('input[aria-label="Check Partition 0 · Offset 57"]');
  await page.click("#compare-record");
  await page.waitForSelector("#compare-left-load");
  assert.equal(await page.textContent("#compare-left"), raw.slice(0, 8192));
  assert.equal(await page.textContent("#compare-right"), "preview 55");
  assert.deepEqual(lookups, []);
  await page.click("#compare-left-load");
  await page.locator("#compare-left").filter({hasText: "last-row"}).waitFor();
  assert.equal(await page.textContent("#compare-left"), pretty);
  assert.deepEqual(lookups, [[0, "54", "json"]]);
  await page.waitForSelector("#compare-right-load");
  await page.keyboard.press("Shift+V");
  await page.locator("#compare-right-title").filter({hasText: "no longer retained"}).waitFor();
  await page.click("#compare-pin");
  await page.click("#compare-next");
  await page.locator("#compare-right").filter({hasText: "preview 57"}).waitFor();
  assert.deepEqual(lookups, [[0, "54", "json"], [0, "55", "json"]]);
  assert.equal(await page.textContent("#compare-left"), pretty);
  assert.match(await page.innerText("#compare-right-title"), /Showing preview/);
  assert.equal(downloads, 3);
});

test("autoload follows large messages, compares both sides and only persists for this topic", async t => {
  const page = await messages(t);
  const lookups = [];
  await page.route("**/payload/inspect", route => {
    const {offset, mode} = route.request().postDataJSON();
    lookups.push([offset, mode]);
    return route.fulfill({json: {format: "json", text: "complete " + offset}});
  });
  const selectTopic = name => page.evaluate(name => {
    clearRecords();
    overview.connection = "demo";
    topic = name;
    return restoreTopicSchema();
  }, name);
  const receive = offset => page.evaluate(offset => receiveRecords({id: 0, state: "READING", matched: 1, scanned: 1,
    records: [{partition: 0, offset, key_missing: true, value_bytes: 500000, can_download: true,
      value: {encoding: "text", text: "preview " + offset, truncated: true}}]}), offset);
  const full = offset => page.locator("#structured-payload pre").filter({hasText: "complete " + offset}).waitFor();
  const toggle = page.locator("#autoload-large");
  await selectTopic("orders");
  await page.selectOption("#payload-view", "json");
  await page.check("#follow-records");
  await receive("1");
  await page.waitForSelector("#open-full-value");
  assert.equal(await toggle.isChecked(), false);
  await page.focus("#records button");
  await page.keyboard.press("Shift+L");
  await full("1");
  assert.equal(await page.isChecked("#follow-records"), true);
  await receive("2");
  await full("2");
  assert.deepEqual(lookups, [["1", "json"], ["2", "json"]]);
  await page.click("#check-visible");
  await page.click("#compare-record");
  await page.locator("#compare-left").filter({hasText: "complete 2"}).waitFor();
  assert.equal(await page.textContent("#compare-right"), "complete 1");
  lookups.length = 0;
  await receive("10");
  await page.waitForFunction(() => !drawPending);
  await receive("11");
  await page.waitForFunction(() => !drawPending);
  assert.deepEqual(lookups, []);
  await page.keyboard.press("Escape");
  await full("11");
  assert.deepEqual(lookups, [["11", "json"]]);
  await page.keyboard.press("b");
  await page.keyboard.press("z");
  lookups.length = 0;
  await receive("3");
  await page.waitForFunction(() => !drawPending);
  assert.deepEqual(lookups, []);
  await page.keyboard.press("z");
  await full("3");
  assert.deepEqual(lookups, [["3", "json"]]);
  await selectTopic("payments");
  assert.equal(await toggle.isChecked(), false);
  await selectTopic("orders");
  assert.equal(await toggle.isChecked(), true);
  await receive("4");
  await full("4");
  await toggle.uncheck();
  await page.locator("#payload").filter({hasText: "preview 4"}).waitFor();
  assert.equal(await page.isVisible("#open-full-value"), true);

  // Shared profiles use the inspector API and ignore the browser's preference.
  const settings = new Map([["orders", true]]);
  await page.route("**/inspector", route => {
    const {topic, action, autoload_large} = route.request().postDataJSON();
    if (action === "autoload_large") settings.set(topic, autoload_large);
    return route.fulfill({json: {skip_schema_import: true, autoload_large: settings.get(topic)}});
  });
  await page.evaluate(() => { overview.shared_inspectors = true; });
  await selectTopic("payments");
  assert.equal(await toggle.isChecked(), false);
  await selectTopic("orders");
  assert.equal(await toggle.isChecked(), true);
  await toggle.uncheck();
  await page.evaluate(() => inspectorQueue);
  assert.equal(settings.get("orders"), false);
});
