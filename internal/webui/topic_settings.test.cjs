// With Playwright and Chromium installed (set CHANNEL=chrome for Chrome):
// node --test internal/webui/topic_settings.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

const catalog = [
  {name: "cleanup.policy", help: "Choose how old records are removed.", examples: ["delete", "compact"]},
  {name: "retention.ms", help: "How long to keep records.", examples: ["1d", "1w", "1mo", "-1"]},
  {name: "retention.bytes", help: "Size limit per partition.", examples: ["1GiB", "-1"]},
];
const settings = [
  {...catalog[0], editable: true, value: "compact", display: '"compact"', source: "DYNAMIC_TOPIC_CONFIG"},
  {...catalog[1], editable: true, value: "2h", display: "2h (7200000 ms)", source: "DYNAMIC_TOPIC_CONFIG"},
  {name: "message.format.version", editable: false, value: "3.0", display: '"3.0"', source: "DEFAULT_CONFIG"},
];

async function topics(t, admin = true) {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [], reviews = [], applies = [];
  t.after(async () => {
    await browser.close();
    assert.deepEqual(errors, []);
  });
  page.on("pageerror", error => errors.push(error.message));
  await page.route("**/*", route => {
    const request = route.request();
    const {pathname, searchParams} = new URL(request.url());
    if (request.method() === "GET") {
      const file = pathname === "/" ? "index.html" : path.basename(pathname);
      if (/\.(html|js|css)$/.test(file)) return route.fulfill({path: path.join(__dirname, "assets", file)});
      if (pathname === "/events") return route.fulfill({status: 204});
      if (pathname === "/admin/fields/catalog" && admin) return route.fulfill({json: {settings: catalog}});
      if (searchParams.get("target") === "orders") {
        if (pathname === "/admin/fields/settings" && admin) return route.fulfill({json: {settings}});
        // Info has no edit values. Configure must fetch the latest override.
        if (pathname === "/admin/fields/topic-info") {
          const rows = settings.map(({name, source, editable, value}) => ({name, source, editable, value: "",
            raw: name === "retention.ms" ? "3600000" : value, display: name === "retention.ms" ? "1h" : value}));
          return route.fulfill({json: {settings: rows}});
        }
      }
    } else if (admin && request.method() === "POST") {
      const data = request.postDataJSON();
      if (pathname === "/admin/fields/preview") {
        const display = {
          "retention.ms=1h30m": "1.5h (5400000 ms)",
          "retention.bytes=1GiB": "1.0 GiB (1073741824 bytes)",
        }[data.name + "=" + data.value];
        return route.fulfill(display ? {json: {display}} : {status: 400, body: "Invalid unit"});
      }
      if (pathname === "/admin/review") {
        reviews.push(data.draft);
        return route.fulfill({json: {token: "review-" + reviews.length, confirm: data.draft.target, summary: "Review settings"}});
      }
      if (pathname === "/admin/apply") {
        applies.push({token: data.token, confirm: data.confirm});
        return route.fulfill({json: {accepted: true, message: "Settings applied"}});
      }
    }
    errors.push("Unexpected request: " + request.method() + " " + pathname);
    return route.abort();
  });
  await page.goto("https://katui.test/");
  await page.evaluate(admin => receiveMonitoring({can_admin: admin, topics: [{name: "orders", partitions: [0]}],
    groups: [], topic_state: "ready", group_state: "ready"}), admin);
  await page.check("#tui-shortcuts");
  await page.click("#topics button[data-row]");
  return {page, reviews, applies};
}

test("editing from topic info keeps both the changed override and a reset through review", async t => {
  const {page, reviews, applies} = await topics(t);
  await page.click("#topic-manage");
  await page.waitForSelector("#info-table tbody tr");
  assert.equal(await page.isVisible('[aria-label="Edit message.format.version"]'), false);
  await page.fill("#info-filter", "retention.ms");
  await page.getByRole("button", {name: "Edit retention.ms"}).click();
  const value = page.locator('.admin-setting-list input[type="text"]');
  await value.waitFor();
  assert.equal(await page.inputValue("#admin-action"), "topic-configure");
  assert.equal(await value.inputValue(), "2h");
  assert.equal(await value.evaluate(el => el === document.activeElement), true);
  assert.equal(await page.isDisabled("#admin-review"), true);
  assert.match(await page.innerText(".admin-setting-list"), /How long to keep records/);
  assert.doesNotMatch(await page.innerText("#setting-choices"), /message\.format\.version/);
  await value.fill("1h30m");
  await page.locator(".setting-preview").filter({hasText: "5400000 ms"}).waitFor();
  assert.equal(await page.isEnabled("#admin-review"), true);

  await page.click('#setting-choices [data-setting="retention.ms"]');
  assert.equal(await value.inputValue(), "1h30m"); // Reselecting focuses the existing draft.
  await page.fill("#setting-filter", "cleanup.policy");
  await page.press("#setting-filter", "Enter");
  await page.focus("#setting-filter");
  await page.keyboard.press("Alt+v");
  assert.equal(await page.inputValue(".admin-setting-list input:focus"), "compact");
  await page.keyboard.press("Alt+d");
  await page.keyboard.press("Space");
  const policy = page.locator(".admin-setting-list fieldset").filter({hasText: "cleanup.policy"});
  assert.equal(await policy.locator('input[type="text"]').isDisabled(), true);
  await page.keyboard.press("Alt+r");
  await page.waitForSelector("#admin-confirm");
  const draft = {action: "topic-configure", target: "orders", settings: {"retention.ms": "1h30m", "cleanup.policy": null}};
  assert.deepEqual(reviews, [draft]);
  await page.click("#admin-edit");
  await page.click("#admin-review");
  await page.fill("#admin-confirm", "orders");
  await page.press("#admin-confirm", "Enter");
  assert.deepEqual(reviews, [draft, draft]);
  assert.deepEqual(applies, []);
  await page.click("#admin-apply");
  await page.waitForSelector("#admin-outcome");
  assert.deepEqual(applies, [{token: "review-2", confirm: "orders"}]);
});

test("changing the draft during review invalidates the earlier response", async t => {
  const {page, reviews, applies} = await topics(t);
  await page.click("#topic-manage");
  await page.getByRole("button", {name: "Edit retention.ms"}).click();
  const value = page.locator('.admin-setting-list input[type="text"]');
  await value.fill("1d");
  let resume;
  const pause = new Promise(resolve => { resume = resolve; });
  await page.route("**/admin/review", async route => {
    await pause;
    await route.fallback();
  }, {times: 1});
  const sent = page.waitForRequest("**/admin/review");
  await page.click("#admin-review");
  await sent;
  await page.getByRole("button", {name: "1w", exact: true}).click();
  resume();
  await page.getByText(/draft changed/i).waitFor();
  assert.equal(await value.inputValue(), "1w");
  assert.equal(await page.isVisible("#admin-confirm-form"), false);
  await page.keyboard.press("Alt+a");
  assert.deepEqual(applies, []);
  await page.click("#admin-review");
  await page.waitForSelector("#admin-confirm");
  assert.deepEqual(reviews.map(draft => draft.settings["retention.ms"]), ["1d", "1w"]);
  await page.fill("#admin-confirm", "orders");
  await page.click("#admin-apply");
  await page.waitForSelector("#admin-outcome");
  assert.deepEqual(applies, [{token: "review-2", confirm: "orders"}]);
});

test("creation searches help, previews byte examples and retains custom settings", async t => {
  const {page, reviews} = await topics(t);
  await page.setViewportSize({width: 390, height: 850});
  await page.click("#topic-create");
  await page.fill('#admin-fields input[data-alt="n"]', "archive");
  await page.fill("#setting-filter", "partition");
  const bytes = page.locator('#setting-choices button[data-setting="retention.bytes"]');
  await bytes.waitFor();
  assert.equal(await page.isVisible('#setting-choices [data-setting="retention.ms"]'), false);
  await bytes.click();
  assert.match(await page.innerText(".admin-setting-list"), /Size limit per partition/);
  assert.equal(await page.isVisible('.admin-setting-list input[type="checkbox"]'), false);
  const value = page.locator('.admin-setting-list input[type="text"]');
  await value.fill("1bad");
  await page.getByText(/Invalid unit/).waitFor();
  await page.locator(".setting-examples button").filter({hasText: "1GiB"}).click();
  await page.getByText(/1073741824 bytes/).waitFor();
  assert.equal(await value.inputValue(), "1GiB");
  assert.equal(await page.getByText(/Invalid unit/).isVisible(), false);
  await page.fill("#setting-filter", "custom.key");
  await page.press("#setting-filter", "Enter");
  await page.locator('.admin-setting-list input[type="text"]:focus').fill("manual");
  assert.equal(await page.locator("#admin-dialog").evaluate(el => el.scrollWidth > el.clientWidth), false);
  await page.click("#admin-review");
  await page.waitForSelector("#admin-confirm");
  assert.deepEqual(reviews, [{action: "topic-create", target: "archive", partitions: 1, replicas: 1,
    settings: {"retention.bytes": "1GiB", "custom.key": "manual"}}]);
});

test("a stale Edit link cannot add a setting Kafka now marks read-only", async t => {
  const {page} = await topics(t);
  await page.route("**/admin/fields/settings?*", route => route.fulfill({json: {
    settings: settings.map(row => ({...row, editable: false})),
  }}));
  await page.click("#topic-manage");
  await page.getByRole("button", {name: "Edit retention.ms"}).click();
  await page.waitForSelector("#admin-error");
  assert.match(await page.innerText("#admin-error"), /retention\.ms.*no longer editable/);
  assert.equal(await page.isDisabled("#admin-review"), true);
  assert.equal(await page.locator("#setting-choices button, .admin-setting-list fieldset").count(), 0);
});

test("read-only topic info never exposes edit controls, even for editable settings", async t => {
  const {page} = await topics(t, false);
  assert.equal(await page.isVisible("#topic-create"), false);
  await page.keyboard.press("n");
  assert.equal(await page.isVisible("#admin-dialog"), false);
  await page.keyboard.press("a");
  await page.locator("#info-table").getByText("retention.ms").waitFor();
  assert.match(await page.innerText("#info-access"), /--enable-admin/);
  assert.equal(await page.isVisible("#admin-action"), false);
  assert.equal(await page.isVisible("#admin-review"), false);
  assert.equal(await page.locator('#info-table button[aria-label^="Edit "]:visible').count(), 0);
});
