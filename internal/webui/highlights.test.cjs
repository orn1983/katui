// Run with Playwright and Chromium using node --test internal/webui/highlights.test.cjs
const {test} = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const {chromium} = require("playwright");

test("formatted colors track scrolling, search jumps and each side of a comparison", async t => {
  const browser = await chromium.launch({channel: process.env.CHANNEL});
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.setContent(`
    <style>
      #structured-payload, dialog pre { overflow: auto; height: 130px; width: 400px; }
      pre { font: 14px/20px monospace; white-space: pre-wrap; overflow-wrap: anywhere; margin: 0; }
    </style>
    <section class="inspector"><div id="structured-payload"><pre class="json" id="value"></pre></div></section>
    <dialog id="comparison"><pre id="left" class="xml"></pre><pre id="right" class="json"></pre></dialog>`);
  await page.addScriptTag({path: path.join(__dirname, "assets", "highlights.js")});
  await page.evaluate(() => {
    window.$ = id => document.getElementById(id);
    window.marked = (id, kind, token) => {
      const node = $(id).firstChild;
      return [...CSS.highlights.get("json-" + kind) || []].some(range =>
        range.startContainer === node && node.data.slice(range.startOffset, range.endOffset) === token);
    };
    document.documentElement.classList.add("json-colors");
    $("value").textContent = JSON.stringify({
      first: true, items: Array(7000).fill({count: 9, sku: "A435"}), last: "final value",
    }, null, 2);
    refreshPayloadColors();
  });
  await page.waitForFunction(() => marked("value", "boolean", "true"));
  assert.ok(await page.evaluate(() => [...CSS.highlights.values()].reduce((n, h) => n + h.size, 0) < 500));
  const beforeResize = await page.evaluate(() => CSS.highlights.get("json-number").size);
  await page.evaluate(() => { $("structured-payload").style.height = "500px"; });
  await page.waitForFunction(before => CSS.highlights.get("json-number").size > before, beforeResize);
  await page.evaluate(() => {
    const node = $("value").firstChild;
    const match = new Range();
    match.setStart(node, node.data.indexOf("final value"));
    match.setEnd(node, match.startOffset + 11);
    CSS.highlights.set("payload-match", new Highlight(match));
    $("structured-payload").scrollTop = $("structured-payload").scrollHeight;
  });
  await page.waitForFunction(() => marked("value", "string", '"final value"'));
  assert.equal(await page.evaluate(() => marked("value", "boolean", "true")), false);
  assert.equal(await page.evaluate(() => [...CSS.highlights.get("payload-match")][0].toString()), "final value");
  assert.equal(await page.evaluate(() => $("value").childNodes.length), 1);

  await page.evaluate(() => {
    window.cdata = "<![CDATA[" + "very long\n".repeat(1000) + "]]>";
    $("left").textContent = "<doc>\n" + cdata + "\n</doc>";
    $("right").textContent = $("value").textContent;
    // On a narrow screen the dialog clips the lower pane until it scrolls.
    $("comparison").style.cssText = "height:190px; overflow:auto; padding:0";
    $("comparison").showModal();
    $("left").scrollTop = $("left").scrollHeight / 2;
    refreshPayloadColors();
  });
  await page.waitForFunction(() => marked("right", "boolean", "true") && marked("left", "string", cdata));
  await page.evaluate(() => {
    $("comparison").style.height = "auto";
    $("right").scrollTop = $("right").scrollHeight;
  });
  await page.waitForFunction(() => marked("right", "string", '"final value"'));
  await page.evaluate(() => { $("left").scrollTop = 0; });
  await page.waitForFunction(() => marked("left", "object", "<doc>"));
  assert.equal(await page.evaluate(() => marked("right", "string", '"final value"')), true);
  await page.evaluate(() => {
    $("comparison").close();
    refreshPayloadColors();
    document.documentElement.classList.remove("json-colors");
    refreshPayloadColors();
  });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)));
  assert.deepEqual(await page.evaluate(() => [...CSS.highlights.keys()]), ["payload-match"]);
  assert.deepEqual(errors, []);
});
