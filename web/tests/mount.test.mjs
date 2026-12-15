import test from "node:test";
import assert from "node:assert/strict";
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
  const { isEmbedMode } = await import("../src/api.ts?embedded");
  assert.equal(isEmbedMode(), true);
  window.location.search = "";
  assert.equal(isEmbedMode(), true);
  assert.equal((await import("../src/api.ts?standalone")).isEmbedMode(), false);
});
