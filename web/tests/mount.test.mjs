import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { api, apiPrefix, consoleSocketURL, getPublicOrigin, isSubpathMount } from "../src/api.ts";
import { subscriptionURL } from "../src/lib/subscriptions.ts";

function browser(t, href) {
  const originalWindow = globalThis.window;
  globalThis.window = { location: new URL(href) };
  t.after(() => {
    if (originalWindow === undefined) delete globalThis.window;
    else globalThis.window = originalWindow;
  });
}

test("only /fl and its descendants use the mounted API and console", (t) => {
  assert.equal(apiPrefix(), "/api");
  browser(t, "https://panel.example:8443/");
  for (const path of ["/", "/fluxlite", "/fluent/", "/telegram/"]) {
    window.location.pathname = path;
    assert.equal(isSubpathMount(), false);
    assert.equal(apiPrefix(), "/api");
    assert.equal(consoleSocketURL(64), "wss://panel.example:8443/api/nodes/64/console");
  }
  for (const path of ["/fl", "/fl/", "/fl/nodes"]) {
    window.location.pathname = path;
    assert.equal(isSubpathMount(), true);
    assert.equal(apiPrefix(), "/fl/api");
    assert.equal(consoleSocketURL(64), "wss://panel.example:8443/fl/api/nodes/64/console");
  }
  window.location.protocol = "http:";
  assert.equal(consoleSocketURL(1), "ws://panel.example:8443/fl/api/nodes/1/console");
});

test("a successful /me publishes the public origin only for external links", async (t) => {
  browser(t, "https://panel.example/fl/?embed=1");
  let response = {};
  const calls = t.mock.method(globalThis, "fetch", async () => Response.json(response));
  assert.equal(getPublicOrigin(), "https://panel.example");
  await api.me();
  assert.equal(getPublicOrigin(), "https://panel.example");
  response = { public_url: "https://public.example/" };
  await api.me();
  assert.equal(getPublicOrigin(), "https://public.example");
  assert.equal(subscriptionURL(getPublicOrigin(), "token", "clash"), "https://public.example/sub/token?format=clash");
  assert.equal(consoleSocketURL(2), "wss://panel.example/fl/api/nodes/2/console");
  response = { public_url: " " };
  await api.me();
  calls.mock.mockImplementationOnce(async () => Response.json({ public_url: "https://other.example" }, { status: 401 }));
  await assert.rejects(api.me(), { status: 401 });
  assert.equal(getPublicOrigin(), "https://public.example");
  for (const { arguments: [path, options] } of calls.mock.calls) {
    assert.equal(path, "/fl/api/me");
    assert.equal(options.credentials, "same-origin");
  }
});

test("embed mode remains fixed when the parent edits query parameters", async (t) => {
  browser(t, "https://panel.example/fl/?embed=1&tab=console&node=64");
  const { embedBrand, isEmbedMode } = await import("../src/api.ts?embedded");
  assert.equal(isEmbedMode(), true);
  assert.equal(embedBrand(), "CONTROL PANEL");
  window.location.search = "";
  assert.equal(isEmbedMode(), true);
  assert.equal((await import("../src/api.ts?standalone")).isEmbedMode(), false);
  browser(t, "https://panel.example/fl/?embed=1&brand=Custom%20Console");
  assert.equal((await import("../src/api.ts?custom-brand")).embedBrand(), "Custom Console");
});

test("the Mini App keeps its own machine tab even with the embed query flag", async (t) => {
  browser(t, "https://panel.example/telegram/?embed=1");
  const { isEmbedMode, isTelegramMode } = await import("../src/api.ts?mini-app");
  assert.equal(isTelegramMode(), true);
  assert.equal(isEmbedMode(), false);
});

test("Pulse owns machine management in embedded navigation and empty states", async (t) => {
  browser(t, "https://panel.example:8443/fl/?embed=1&tab=nodes");
  window.parent = { postMessage: t.mock.fn() };
  const { openPulseNodes } = await import("../src/api.ts?open-nodes");
  openPulseNodes();
  assert.deepEqual(window.parent.postMessage.mock.calls[0].arguments, [
    { type: "pulse:open-nodes" }, "https://panel.example:8443",
  ]);

  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  assert.match(app, /if \(isEmbedMode\(\)\) return isTab\(wanted\) && EMBED_TABS\.has\(wanted\) \? wanted : "routes"/);
  assert.match(app, /if \(next === "nodes"\) return openPulseNodes\(\)/);
  assert.match(app, /if \(!EMBED_TABS\.has\(next\)\) return/);
  assert.match(app, /!isEmbedMode\(\) && tab === "nodes" && <Nodes/);
  const allowed = app.match(/const EMBED_TABS = new Set<Tab>\((\[.*\])\)/);
  assert.deepEqual(JSON.parse(allowed[1]), ["routes", "singbox", "subscriptions", "traffic-audit", "console"]);
  for (const page of ["Routes", "SingBox"]) {
    const source = readFileSync(new URL(`../src/pages/${page}.tsx`, import.meta.url), "utf8");
    assert.match(source, /isEmbedMode\(\) && nodes\.length === 0/);
    assert.match(source, /<PulseNodesButton \/>/);
  }
});

test("the first theme paint applies the Pulse palette only on embedded pages", () => {
  const theme = readFileSync(new URL("../src/theme.ts", import.meta.url), "utf8");
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  assert.match(theme, /if \(isEmbedMode\(\)\) root\.dataset\.pulseEmbed = "1"/);
  assert.match(theme, /else delete root\.dataset\.pulseEmbed/);
  assert.match(css, /html\[data-pulse-embed="1"\] \{[^}]*--background: #f6f7f6;/);
  assert.match(css, /html\[data-pulse-embed="1"\]\.dark \{[^}]*--background: #0c100f;/);
});
