// Run with Playwright and Chromium using node --test internal/webui/large_payload.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

test("large records use the full value for JSON, with usable previews on failure", async t => {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [], lookups = [];
  page.on("pageerror", error => errors.push(error.message));
  const raw = JSON.stringify({rows: Array(465).fill("a".repeat(992)), tail: "last-row"});
  const pretty = JSON.stringify(JSON.parse(raw), null, 2);
  await page.route("**/*", route => {
    const req = route.request();
    const {pathname, searchParams} = new URL(req.url());
    if (pathname === "/events" || pathname === "/watch") return route.fulfill({status: 204});
    if (pathname === "/payload/inspect") {
      const {partition, offset, mode} = req.postDataJSON();
      lookups.push([partition, offset, mode]);
      if (offset === "54") return route.fulfill({json: {format: "json", text: pretty}});
      if (offset === "55") return route.fulfill({status: 404});
      return route.fulfill({status: 413, body: "Too large to inspect"});
    }
    if (pathname === "/payload" && searchParams.get("offset") === "54") return route.fulfill({body: raw});
    const file = pathname === "/" ? "index.html" : path.basename(pathname);
    if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
    errors.push(req.method() + " " + pathname);
    return route.abort();
  });
  await page.goto("https://katui.test/");
  await page.check("#tui-shortcuts");
  await page.click("#messages-tab");
  await page.selectOption("#payload-view", "json");
  await page.evaluate(({size, preview}) => {
    navigator.clipboard.writeText = async text => { window.copied = text; };
    receiveRecords({id: 0, state: "READING", matched: 4, scanned: 4,
      records: ["54", "55", "56", "57"].map(offset => ({
        partition: 0, offset, key_missing: true, value_bytes: size, can_download: offset !== "57",
        value: {encoding: "text", text: offset === "54" ? preview : "preview " + offset, truncated: true},
      }))});
  }, {size: raw.length, preview: raw.slice(0, 8192)});
  const select = offset => page.locator("#records button").filter({has: page.getByText(offset, {exact: true})}).click();
  await select("54");
  await page.waitForSelector("#structured-payload pre");
  assert.equal(await page.textContent("#structured-payload pre"), pretty);
  assert.doesNotMatch(await page.innerText("#record-meta"), /truncated/);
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
  assert.match(await page.innerText("#record-meta"), /truncated/);
  await page.click("#open-full-value");
  await page.waitForSelector("#structured-payload pre");
  assert.equal(await page.textContent("#structured-payload pre"), raw);
  assert.doesNotMatch(await page.innerText("#record-meta"), /truncated/);
  await page.click("#copy");
  assert.equal(await page.evaluate(() => window.copied), raw);
  await page.selectOption("#payload-view", "json");
  await page.waitForSelector("#structured-payload pre.json");

  for (const [offset, reason] of [["55", /no longer retained/], ["56", /Too large/], ["57", /unavailable/]]) {
    await select(offset);
    await page.locator("#payload").filter({hasText: "preview " + offset}).waitFor();
    const notice = await page.innerText("#inspection-state");
    assert.match(notice, /Showing preview/);
    assert.match(notice, reason);
    assert.equal(await page.isVisible("#structured-payload"), false);
    assert.equal(await page.isVisible("#download-payload"), offset !== "57");
    assert.equal(await page.isEnabled("#find-payload"), true);
    await page.click("#copy");
    assert.equal(await page.evaluate(() => window.copied), "preview " + offset);
  }
  assert.deepEqual(lookups, ["54", "54", "55", "56"].map(offset => [0, offset, "json"]));
  // Scrolling a zoomed list shouldn't read every large value from Kafka.
  const beforeZoom = lookups.length;
  await page.keyboard.press("b");
  await page.keyboard.press("z");
  await select("54");
  await page.waitForFunction(() => !drawPending);
  await page.evaluate(() => { window.copied = null; });
  await page.keyboard.press(".");
  assert.equal(await page.evaluate(() => window.copied === null), true);
  assert.equal(await page.isDisabled("#copy"), true);
  assert.equal(await page.isDisabled("#find-payload"), true);
  await page.keyboard.press("g");
  await page.waitForFunction(() => window.copied !== null);
  assert.equal(await page.evaluate(() => window.copied), raw);
  assert.equal(lookups.length, beforeZoom);
  await page.keyboard.press("z");
  await page.waitForSelector("#structured-payload pre.json");
  await page.keyboard.press(".");
  assert.equal(await page.evaluate(() => window.copied), pretty);
  assert.equal(await page.isEnabled("#find-payload"), true);
  assert.equal(lookups.length, beforeZoom + 1);
  await select("57");
  await page.locator("#payload").filter({hasText: "preview 57"}).waitFor();
  await page.selectOption("#payload-view", "tree");
  assert.equal(await page.innerText("#payload"), "preview 57");
  await select("55");
  await page.locator("#payload").filter({hasText: "preview 55"}).waitFor();
  assert.match(await page.innerText("#inspection-state"), /Showing preview/);
  await page.check('input[aria-label="Check Partition 0 · Offset 54"]');
  await page.check('input[aria-label="Check Partition 0 · Offset 57"]');
  await page.click("#compare-record");
  await page.waitForSelector("#compare-left:visible");
  assert.equal(await page.textContent("#compare-left"), pretty);
  assert.equal(await page.textContent("#compare-right"), "preview 57");
  assert.match(await page.innerText("#compare-right-title"), /Showing preview/);
  assert.deepEqual(errors, []);
});
