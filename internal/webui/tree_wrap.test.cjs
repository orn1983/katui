// With Playwright and Chromium installed (set CHANNEL=chrome for Chrome):
// node --test internal/webui/tree_wrap.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

test("tree wrapping preserves expanded rows, search, focus and copied text", async t => {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const label = "words    ".repeat(40) + "x".repeat(500) + " target";
  const prefs = {mode: "tree", skip_schema_import: true};
  await page.route("**/*", route => {
    const request = route.request();
    const {pathname} = new URL(request.url());
    if (pathname === "/events") return route.fulfill({status: 204});
    if (pathname === "/inspector") {
      const cmd = request.postDataJSON();
      if (cmd.action === "tree_wrap") prefs.tree_wrap = cmd.tree_wrap;
      return route.fulfill({json: prefs});
    }
    if (pathname === "/payload/inspect") {
      const {mode: requested} = request.postDataJSON();
      const mode = requested === "auto" ? "proto-tree" : requested;
      if (!mode.endsWith("tree")) return route.fulfill({json: {text: label}});
      const leaf = mode === "proto-tree" ? {format: {key: "data", options: [{id: "base64", text: label}]}} : {label};
      let tree = {label: "branch", children: [leaf]};
      if (mode === "xml-tree") {
        for (let i = 0; i < 20; i++) tree = {label: "nested", children: [tree]};
      }
      return route.fulfill({json: {format: mode, tree: {label: "Root", children: [tree]}}});
    }
    const file = pathname === "/" ? "index.html" : path.basename(pathname);
    return route.fulfill({path: path.join(__dirname, "assets", file)});
  });
  await page.goto("https://katui.test/");
  await page.click("#messages-tab");
  await page.evaluate(() => {
    navigator.clipboard.writeText = async text => { window.copied = text; };
    receiveRecords({id: 0, state: "COMPLETE", records: [{partition: 0, offset: "1", key_missing: true,
      value: {encoding: "text", text: "preview"}, value_bytes: 800, can_download: true}]});
  });
  await page.click("#records button");
  const wrap = page.locator("#toggle-tree-wrap");
  const pane = page.locator("#structured-payload");
  const overflows = () => pane.evaluate(el => el.scrollWidth > el.clientWidth);

  // A hit at the end of a long token stays visible without rebuilding the tree.
  assert.equal(await wrap.isVisible(), false);
  await page.selectOption("#payload-view", "tree");
  await page.click("#find-payload:enabled");
  await page.fill("#payload-search", "target");
  await page.press("#payload-search", "Enter");
  assert.equal(await wrap.getAttribute("aria-pressed"), "true");
  assert.equal(await overflows(), false);
  const text = await pane.innerText();
  assert.ok(text.includes(label));
  await page.keyboard.press("Shift+W");
  assert.equal(await wrap.getAttribute("aria-pressed"), "false");
  assert.equal(await overflows(), true);
  assert.ok(await pane.evaluate(el => el.scrollLeft > 0));
  assert.equal(await pane.locator(".tree-leaf:focus").count(), 1);
  assert.equal(await pane.innerText(), text);
  assert.equal(await page.innerText("#payload-search-result"), "1 / 1");
  assert.equal(await page.evaluate(() => localStorage.getItem("katui-tree-wrap")), "off");
  await page.click("#copy");
  assert.equal(await page.evaluate(() => window.copied), text);
  await page.click("#check-visible");
  await page.keyboard.press("w");
  await page.waitForSelector("#comparison[open]");
  await page.keyboard.press("Escape");
  await page.click("#payload-search-close");

  // Byte fields use buttons, which have their own text wrapping defaults.
  await page.evaluate(() => setInspectorSchema({id: "test", types: ["Message"]}, {mode: "proto-tree"}));
  await pane.locator("button.tree-leaf").waitFor({state: "attached"});
  await pane.locator("details details summary").click();
  assert.equal(await overflows(), true);
  await wrap.click();
  assert.equal(await overflows(), false);
  assert.equal(await pane.locator("details details summary:focus").count(), 1);
  assert.equal(await pane.locator("button.tree-leaf").innerText(), label);

  // The control follows the actual Auto result, including failed decodes.
  let finish;
  const pending = new Promise(resolve => { finish = resolve; });
  await page.route("**/payload/inspect", async route => {
    await pending;
    return route.fulfill({status: 422, body: "Cannot decode"});
  }, {times: 1});
  await page.selectOption("#payload-view", "auto");
  await page.waitForSelector("#inspector[aria-busy]");
  assert.equal(await wrap.isVisible(), false);
  finish();
  await page.getByText(/Showing preview/).waitFor();
  assert.equal(await wrap.isVisible(), false);
  await page.selectOption("#payload-view", "raw");
  assert.equal(await wrap.isVisible(), false);
  await page.selectOption("#payload-view", "auto");
  await wrap.waitFor();
  await pane.locator("details details summary").click();
  await page.keyboard.press("Shift+W");
  assert.equal(await overflows(), true);
  assert.equal(await pane.locator("button.tree-leaf").innerText(), label);
  await wrap.click();
  assert.equal(await overflows(), false);

  // On narrow screens the indentation must leave space for the deepest values.
  await page.selectOption("#payload-view", "xml-tree");
  await pane.locator("span.tree-leaf").waitFor({state: "attached"});
  assert.equal(await wrap.isVisible(), true);
  await page.setViewportSize({width: 390, height: 850});
  await page.click("#find-payload");
  await page.fill("#payload-search", "target");
  await pane.locator(".tree-leaf").waitFor();
  assert.equal(await overflows(), false);

  // Local mode restores the saved preference even when browser storage differs.
  await page.evaluate(() => { overview.shared_inspectors = true; });
  await wrap.click();
  await page.evaluate(() => inspectorQueue);
  assert.equal(prefs.tree_wrap, false);
  await page.reload();
  await page.click("#messages-tab");
  await page.evaluate(() => {
    overview.shared_inspectors = true;
    return restoreSharedInspector(["cluster", "orders"], new AbortController().signal);
  });
  assert.equal(await wrap.getAttribute("aria-pressed"), "false");
  assert.deepEqual(errors, []);
});
