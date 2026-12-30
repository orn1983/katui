// Run with Playwright and Chromium using node --test internal/webui/messages.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

test("Messages offers Consume for an empty topic without starting or replacing a reader", async t => {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [], reader = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.route("**/*", route => {
    const req = route.request();
    const {pathname} = new URL(req.url());
    if (pathname === "/watch") return route.fulfill({status: 204});
    if (pathname === "/reader") {
      reader.push(req.postDataJSON());
      return route.fulfill({status: 204});
    }
    const file = pathname === "/" ? "index.html" : path.basename(pathname);
    if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
    errors.push(req.method() + " " + pathname);
    return route.abort();
  });
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      static OPEN = 1;
      readyState = 1;
    };
  });
  await page.goto("https://katui.test/");
  await page.evaluate(() => receiveMonitoring({topics: [{name: "orders", partitions: [0, 1]}],
    groups: [], topic_state: "ready", group_state: "ready"}));
  await page.check("#tui-shortcuts");
  await page.click("#topics button[data-row]");
  await page.click("#open-messages");
  const consume = page.locator("#consume");
  const selected = () => page.locator("#consume-partitions input:checked").evaluateAll(rows => rows.map(row => row.value));
  await consume.waitFor();
  assert.equal(await page.innerText("#consume-topic"), "orders");
  assert.deepEqual(await selected(), ["0", "1"]);
  await page.keyboard.press("Escape");
  await consume.waitFor({state: "hidden"});
  assert.equal(await page.isVisible("#messages-panel"), true);
  await page.click("#topics-tab");
  await page.keyboard.press("3");
  await consume.waitFor();
  await page.click("#consume-cancel");
  await page.click("#topics-tab");
  await page.locator("#topic-rows tr").nth(1).click();
  await page.keyboard.press("c");
  await consume.waitFor();
  assert.deepEqual(await selected(), ["1"]);
  assert.deepEqual(reader, []);
  await page.click("#consume-submit");
  await consume.waitFor({state: "hidden"});
  assert.equal(reader[0].action, "start");
  assert.deepEqual(reader[0].options.partitions, [1]);

  const revisit = async () => {
    await page.click("#topics-tab");
    await page.click("#messages-tab");
    assert.equal(await page.isVisible("#messages-panel"), true);
    assert.equal(await consume.isVisible(), false);
  };
  await page.evaluate(id => receiveRecords({id, state: "READING", scanned: 0, matched: 0}), reader[0].id);
  await revisit();
  await page.evaluate(id => receiveRecords({id, state: "COMPLETE", matched: 1, scanned: 1,
    records: [{partition: 1, offset: "2", key_missing: true, value: {text: "OK", encoding: "text"}, value_bytes: 2}]}), reader[0].id);
  await page.waitForSelector("#records button");
  await revisit();
  assert.equal(await page.isVisible("#records button"), true);
  assert.equal(reader.length, 1);
  assert.deepEqual(errors, []);
});
