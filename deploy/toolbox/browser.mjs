import { chromium } from "playwright-core";
import { writeFile } from "node:fs/promises";

function downloadPath(suggested) {
  const name = suggested.replace(/[^a-zA-Z0-9._\-\u4e00-\u9fff]/g, "_").slice(-72);
  return "output/download-" + (name || "file");
}

async function applyAction(page, action, fetchFromHost) {
  const locator = page.locator("css=" + action.selector);
  switch (action.op) {
    case "click": return locator.click();
    case "fill":
      if (await locator.evaluate(el => el.type === "password" || el.type === "file")) throw new Error("不支持口令或文件输入");
      return locator.fill(action.value);
    case "select": return locator.selectOption({ value: action.value });
    case "check": return locator.check();
    case "uncheck": return locator.uncheck();
    case "press": return locator.press(action.value);
    case "wait": return locator.waitFor({ state: "visible" });
    case "scroll": return locator.scrollIntoViewIfNeeded();
    case "download": {
      // Chromium sends <a download> to a separate download service that
      // cannot reach the network. Resolve the real link through the same
      // broker, including each redirect, without replaying a click.
      const link = await locator.evaluate(el => el.localName === "a" && /^https?:/.test(el.href)
        ? { url: el.href, name: el.download } : null);
      if (link) {
        let url = link.url;
        for (let i = 0; i < 5; i++) {
          const reply = await fetchFromHost({ method: "GET", url });
          if (reply.status === 200) {
            const name = link.name || new URL(url).pathname.split("/").pop();
            await writeFile(downloadPath(name), Buffer.from(reply.body || "", "base64"), { flag: "wx" });
            return;
          }
          if (![301, 302, 303, 307, 308].includes(reply.status) || !reply.headers?.location) break;
          url = new URL(reply.headers.location, url).href;
        }
        throw new Error("下载未能完成");
      }
      const [file] = await Promise.all([page.waitForEvent("download", {timeout: 12000}), locator.click()]);
      await file.saveAs(downloadPath(file.suggestedFilename()));
      return;
    }
    default: throw new Error("不支持的浏览器操作");
  }
}

function snapshot({ offset, controlOffset }) {
  const text = Array.from((document.body?.innerText || "").replace(/\n{3,}/g, "\n\n").slice(0, 256000));
  const controls = [];
  let seen = 0;
  let next = 0;
  for (const element of document.querySelectorAll("a[href], button, input, select, textarea, [role=button], [contenteditable=true]")) {
    if (seen >= 2000) break;
    if (!element.getClientRects().length || element.type === "password" || element.type === "file") continue;
    let selector = "";
    for (let el = element; el && el.nodeType === 1; el = el.parentElement) {
      const name = el.localName;
      const siblings = el.parentElement ? Array.from(el.parentElement.children).filter(e => e.localName === name) : [el];
      const part = el.id ? "#" + CSS.escape(el.id) : name + (siblings.length > 1 ? ":nth-of-type(" + (siblings.indexOf(el) + 1) + ")" : "");
      selector = part + (selector ? " > " + selector : "");
      if (selector.length > 200 || document.querySelectorAll(selector).length === 1) break;
    }
    if (selector.length > 200 || document.querySelectorAll(selector).length !== 1) continue;
    if (seen++ < controlOffset) continue;
    if (controls.length >= 18) { next = seen - 1; break; }
    const label = (element.getAttribute("aria-label") || element.labels?.[0]?.innerText || element.innerText || element.placeholder || element.name || element.title || element.type || "").trim().slice(0, 72);
    const href = element.localName === "a" && /^https?:/.test(element.href) && element.href.length <= 320 ? element.href : undefined;
    const item = { tag: element.localName, selector, label, href };
    if (element.localName !== "a") {
      if (element.name?.length <= 96) item.name = element.name;
      if (element.type) item.type = element.type;
      if (element.form) {
        const action = element.hasAttribute("formaction") ? element.formAction : element.form.action;
        const method = element.hasAttribute("formmethod") ? element.formMethod : element.form.method;
        if (typeof action === "string" && /^https?:/.test(action) && action.length <= 480) item.form_action = action;
        if (method === "get" || method === "post") item.form_method = method.toUpperCase();
      }
      if (element.localName === "select") {
        item.options = Array.from(element.options).filter(o => !o.disabled && o.value.length <= 96)
          .slice(0, 12).map(o => ({ label: o.label.slice(0, 72), value: o.value }));
      }
    }
    controls.push(item);
  }
  const end = offset + 4800;
  return { title: document.title.slice(0, 180), url: location.href, text: text.slice(offset, end).join(""),
    next_offset: text.length > end ? end : 0, controls, next_control_offset: next };
}

export async function runBrowser(plan, fetchFromHost) {
  const browser = await chromium.launch({ headless: true, timeout: 10000 });
  try {
    const context = await browser.newContext({ serviceWorkers: "block", acceptDownloads: true, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    context.on("page", other => { if (other !== page) void other.close().catch(() => {}); });
    page.setDefaultTimeout(5500);
    page.setDefaultNavigationTimeout(15000);
    let blocked = 0;
    let status = 0;
    page.on("response", response => {
      if (response.request().isNavigationRequest() && response.frame() === page.mainFrame()) status = response.status();
    });
    // Playwright's route handler only sees the first URL in a redirect chain.
    // Pause each hop at the Chromium request stage instead. No browser cookies
    // or other headers are passed to the host, and there is no direct network.
    const cdp = await context.newCDPSession(page);
    cdp.on("Fetch.requestPaused", async ({ requestId, request: req, resourceType }) => {
      try {
        if (resourceType === "Media" || !/^https?:/.test(req.url)) throw new Error("blocked");
        const contentType = Object.entries(req.headers).find(([name]) => name.toLowerCase() === "content-type")?.[1] || "";
        if (req.hasPostData && req.postData === undefined) throw new Error("incomplete request");
        const reply = await fetchFromHost({
          url: req.url, method: req.method, content_type: contentType.slice(0, 128),
          body: req.postData === undefined ? undefined : Buffer.from(req.postData).toString("base64"),
        });
        if (!reply.status) throw new Error("blocked");
        const responseHeaders = Object.entries(reply.headers || {}).map(([name, value]) => ({ name, value }));
        await cdp.send("Fetch.fulfillRequest", { requestId, responseCode: reply.status, responseHeaders, body: reply.body || "" });
      } catch {
        blocked++;
        await cdp.send("Fetch.failRequest", { requestId, errorReason: "BlockedByClient" }).catch(() => {});
      }
    });
    await cdp.send("Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] });
    await page.goto(plan.url, { waitUntil: "domcontentloaded" });
    for (const [index, action] of (plan.actions || []).entries()) {
      try {
        await applyAction(page, action, fetchFromHost);
      } catch {
        throw new Error("第 " + (index + 1) + " 步 " + action.op + " 未完成，请核对选择器、网站限制和提交范围。");
      }
    }
    if (plan.wait_for) await page.locator("css=" + plan.wait_for).waitFor({ state: "visible" });
    await page.waitForLoadState("networkidle", { timeout: 2200 }).catch(() => {});
    if (plan.screenshot) await page.screenshot({ path: "output/page.png", timeout: 4000 });
    const state = await page.evaluate(snapshot, { offset: plan.offset || 0, controlOffset: plan.control_offset || 0 });
    return { exit_code: 0, page: { ...state, status, blocked } };
  } finally {
    await browser.close();
  }
}
