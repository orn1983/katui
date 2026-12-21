// With Playwright and Chromium installed (set CHANNEL=chrome for Chrome):
// node --test internal/webui/tree_wrap.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

async function inspector(t, customTree) {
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
      if (customTree) return route.fulfill({json: {format: mode, tree: customTree}});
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
  return {page, label, prefs, errors};
}

test("tree wrapping preserves expanded rows, search, focus and copied text", async t => {
  const {page, label, prefs, errors} = await inspector(t);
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
  const bytes = pane.locator("button.tree-leaf");
  await bytes.focus();
  await page.getByRole("button", {name: "Collapse all"}).focus();
  assert.notEqual(await bytes.evaluate(el => getComputedStyle(el).backgroundColor), "rgba(0, 0, 0, 0)");
  await page.getByRole("button", {name: "Collapse all"}).click();
  assert.equal(await pane.locator("[open]").count(), 0);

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
  assert.equal(await page.isVisible("#tree-actions"), false);
  await page.selectOption("#payload-view", "raw");
  assert.equal(await wrap.isVisible(), false);
  assert.equal(await page.isVisible("#tree-actions"), false);
  await page.selectOption("#payload-view", "auto");
  await wrap.waitFor();
  await page.getByRole("button", {name: "Expand all"}).click();
  assert.equal(await pane.locator("[open]").count(), 2);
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
  assert.equal(await page.isVisible("#tree-actions"), true);
  await page.getByRole("button", {name: "Expand children"}).click();
  assert.equal(await pane.locator("[open]").count(), 2);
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

test("tree controls distinguish children, subtree and all, and retain keyboard focus", async t => {
  const {page, errors} = await inspector(t, {label: "Root", children: [
    {label: "Left", children: [
      {label: "A", children: [{label: "B", children: [{label: "target 1"}]}]},
      {label: "C", children: [{label: "value"}]},
    ]},
    {label: "Right", children: [{label: "target 2"}]},
  ]});
  const pane = page.locator("#structured-payload");
  const open = () => pane.locator("details[open] > summary").allTextContents();
  const focus = () => pane.locator(":focus").textContent();
  const button = name => page.getByRole("button", {name, exact: true});
  await page.selectOption("#payload-view", "tree");
  await pane.getByText("Left").click();
  await page.keyboard.press("o");
  assert.deepEqual(await open(), ["Root", "Left", "A", "C"]);
  await button("Expand subtree").click();
  assert.deepEqual(await open(), ["Root", "Left", "A", "B", "C"]);
  assert.equal(await focus(), "Left");
  await button("Expand children").focus();
  await page.keyboard.press("Shift+O");
  assert.deepEqual(await open(), ["Root", "Left", "B"]); // Hidden B is untouched.
  await button("Expand children").click();
  assert.equal(await pane.getByText("target 1").isVisible(), true);
  await page.keyboard.press("Shift+R");
  assert.deepEqual(await open(), ["Root"]);
  await page.keyboard.press("r");
  assert.deepEqual(await open(), ["Root", "Left", "A", "B", "C"]);
  await page.keyboard.press("Shift+Equal");
  assert.deepEqual(await open(), ["Root", "Left", "A", "B", "C", "Right"]);
  assert.equal(await focus(), "Left");

  // A scalar acts on its parent. Search re-opens only the path to the next match.
  await page.click("#find-payload");
  await page.locator("#payload-search").pressSequentially("target");
  assert.equal(await page.inputValue("#payload-search"), "target");
  assert.equal(await page.locator("#payload-search:focus").count(), 1);
  await button("Collapse subtree").click();
  assert.equal(await focus(), "B");
  assert.deepEqual(await open(), ["Root", "Left", "A", "C", "Right"]);
  await page.keyboard.press("-");
  assert.deepEqual(await open(), []);
  assert.equal(await focus(), "Root");
  await page.keyboard.press("n");
  assert.deepEqual(await open(), ["Root", "Right"]);
  assert.equal(await focus(), "target 2");
  assert.equal(await page.innerText("#payload-search-result"), "2 / 2");

  // Returning from Find should also unhide a match after a manual collapse.
  await button("Collapse all").click();
  await page.locator("#payload-search").press("Enter");
  assert.deepEqual(await open(), ["Root", "Right"]);
  assert.equal(await focus(), "target 2");
  assert.equal(await page.innerText("#payload-search-result"), "2 / 2");

  await page.uncheck("#tui-shortcuts");
  await pane.getByText("Root").click();
  await page.keyboard.press("r");
  assert.deepEqual(await open(), ["Right"]);
  await button("Expand all").click();
  assert.equal((await open()).length, 6);
  await button("Collapse children").click();
  assert.deepEqual(await open(), ["Root", "A", "B", "C"]);
  assert.equal(await button("Expand children").getAttribute("aria-keyshortcuts"), null);

  // A live record without a tree must not strand focus on a hidden toolbar.
  await page.check("#follow-records");
  await button("Expand children").focus();
  await page.evaluate(() => receiveRecords({id: 0, state: "READING", records: [
    {partition: 0, offset: "2", key_missing: true, value_missing: true, value: {text: ""}},
  ]}));
  await page.waitForSelector("#tree-actions", {state: "hidden"});
  assert.equal(await pane.evaluate(el => el === document.activeElement), true);
  assert.deepEqual(errors, []);
});

test("only the visible inspector mode offers tree commands", async t => {
  const {page, errors} = await inspector(t);
  const openChildren = page.locator("#shortcut-content button[data-key=o]");
  await page.selectOption("#payload-view", "tree");
  await page.waitForSelector("#tree-actions");
  await page.focus("#records button");
  await page.keyboard.press("z");
  await page.keyboard.press("?");
  await page.waitForSelector("#shortcuts[open]");
  assert.equal(await openChildren.count(), 0);
  await page.keyboard.press("Escape");
  await page.keyboard.press("z");

  // A slow format change must never give o to both CSV and the old tree.
  let finish;
  const pending = new Promise(resolve => { finish = resolve; });
  await page.route("**/payload/inspect", async route => {
    await pending;
    return route.fulfill({json: {columns: ["id"], rows: [["1"]]}});
  }, {times: 1});
  try {
    await page.selectOption("#payload-view", "csv");
    await page.waitForSelector("#inspector[aria-busy]");
    await page.keyboard.press("?");
    await page.waitForSelector("#shortcuts[open]");
    assert.equal(await openChildren.count(), 1);
    assert.match(await openChildren.textContent(), /CSV columns/);
    assert.equal(await page.isVisible("#tree-actions"), false);
  } finally {
    finish();
  }
  await page.waitForSelector("#structured-payload table");
  assert.deepEqual(errors, []);
});
