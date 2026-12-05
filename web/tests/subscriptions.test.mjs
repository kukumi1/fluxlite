import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { api } from "../src/api.ts";
import { subscriptionFormats, subscriptionInput, subscriptionMemberDetails, subscriptionName, subscriptionURL } from "../src/lib/subscriptions.ts";
import { telegramTab } from "../src/lib/telegram.ts";

const candidates = [
  { user_id: 1, node_id: 4, name: "A", node_name: "server", protocol: "trojan", port: 24443, subscription_id: null, subscription_name: "" },
  { user_id: 2, node_id: 4, name: "B", node_name: "server", protocol: "trojan", port: 24444, subscription_id: 7, subscription_name: "朋友" },
];

test("member details resolve a single node by user ID without adding unrelated candidates", () => {
  assert.deepEqual(subscriptionMemberDetails([{ user_id: 2, node_id: 4, protocol: "trojan" }], candidates), [
    { user_id: 2, name: "B", machine: "server", protocol: "trojan", port: 24444 },
  ]);
});

test("member details preserve membership order and authoritative protocol and port", () => {
  const members = [{ user_id: 2, node_id: 4, protocol: "vmess", port: 12345 }, { user_id: 1, node_id: 4, protocol: "trojan" }];
  const details = subscriptionMemberDetails(members, candidates);
  assert.deepEqual(details.map(({ user_id, name, protocol, port }) => ({ user_id, name, protocol, port })), [
    { user_id: 2, name: "B", protocol: "vmess", port: 12345 },
    { user_id: 1, name: "A", protocol: "trojan", port: 24443 },
  ]);
  assert.equal(members[1].port, undefined);
});

test("missing candidate metadata retains member with node ID and no invented machine or port", () => {
  assert.deepEqual(subscriptionMemberDetails([{ user_id: 99, node_id: 4, protocol: "tuic" }], candidates), [
    { user_id: 99, name: "节点 ID 99", machine: "—", protocol: "tuic", port: null },
  ]);
});

test("empty or absent membership does not infer membership from candidates", () => {
  for (const members of [[], null, undefined]) assert.deepEqual(subscriptionMemberDetails(members, candidates), []);
});

test("member dialog lists every node, removes one at a time, and uses shared dismiss controls", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  const dialog = source.slice(source.indexOf("function SubscriptionMembers("), source.indexOf("function SubscriptionEditor("));
  const modal = readFileSync(new URL("../src/components/Modal.tsx", import.meta.url), "utf8");
  assert.match(source, /aria-label=\{`查看「\$\{subscription.name\}」/);
  assert.match(source, /onClick=\{\(\) => setViewingMembers\(subscription\)\}/);
  assert.match(source, /onClose=\{\(\) => setViewingMembers\(null\)\}/);
  assert.match(dialog, /<Modal title=\{subscription.name\} subtitle=\{`收录了 \$\{members.length\} 个节点`\} onClose=\{onClose\}/);
  assert.match(dialog, /此订阅暂无节点/);
  // Every member keeps its name, machine, protocol and port: the row component receives the full detail.
  assert.match(dialog, /members\.map\(\(member\) => <MemberRow key=\{member\.user_id\} \{\.\.\.member\}/);
  // The last node cannot be taken out: a subscription holds at least one.
  assert.match(dialog, /onRemove=\{last \|\| busy \? undefined/);
  const row = source.slice(source.indexOf("function MemberRow("), source.indexOf("function SummaryFigure("));
  for (const field of ["{name}", "{machine}", "meta.short", ":{port}"]) assert.ok(row.includes(field), field);
  assert.doesNotMatch(dialog, /api\.|token|onSave|<input|<form/);
  assert.match(modal, /e.key === "Escape"/);
  assert.match(modal, /onClick=\{onClose\}/);
});

test("collection selection accepts only existing unoccupied nodes and trimmed names", () => {
  assert.deepEqual(subscriptionInput("  自用  ", [1], candidates), { name: "自用", user_ids: [1] });
  assert.throws(() => subscriptionInput(" ", [1], candidates));
  assert.throws(() => subscriptionInput("a".repeat(65), [1], candidates));
  assert.equal(subscriptionInput("中".repeat(64), [1], candidates).name.length, 64);
  assert.equal(Array.from(subscriptionInput("😀".repeat(64), [1], candidates).name).length, 64);
  assert.throws(() => subscriptionInput("自用", [], candidates));
  assert.throws(() => subscriptionInput("自用", [1, 1], candidates));
  assert.throws(() => subscriptionInput("自用", [99], candidates));
  assert.throws(() => subscriptionInput("自用", [2], candidates), /朋友/);
  assert.deepEqual(subscriptionInput("朋友", [1, 2], candidates, 7).user_ids, [1, 2], "editing keeps the subscription's own nodes");
  assert.throws(() => subscriptionInput("自用", [NaN], candidates));
  const many = Array.from({ length: 101 }, (_, i) => ({ ...candidates[0], user_id: i + 1 }));
  assert.equal(subscriptionInput("自用", many.slice(0, 100).map(n => n.user_id), many).user_ids.length, 100);
  assert.throws(() => subscriptionInput("自用", many.map(n => n.user_id), many));
  assert.equal(subscriptionFormats.find(([format]) => format === "shadowrocket")[1], "Shadowrocket");
});
test("client URLs use individually encoded bearer token and explicit format", () => {
  assert.equal(subscriptionFormats.length, 5);
  for (const [format] of subscriptionFormats) assert.equal(subscriptionURL("https://panel.example", "a/b?", format), `https://panel.example/sub/a%2Fb%3F?format=${format}`);
  assert.equal(telegramTab("subscriptions"), "dashboard");
});

test("collection APIs send existing user IDs and retain authenticated node exports", async () => {
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  const calls = [];
  globalThis.window = { location: { pathname: "/" } };
  globalThis.fetch = async (url, init) => { calls.push({ url, init }); return new Response("{}", { status: 200 }); };
  try {
    await api.listSubscriptionCandidates();
    await api.resetSubscriptionToken(7);
    await api.previewSubscription(7, "qx");
    await api.createSubscription({ name: "existing", user_ids: [1] });
    await api.exportSingBoxUser(19, "ipv6");
    assert.equal(calls[0].url, "/api/subscriptions/candidates");
    assert.equal(calls[0].init.method ?? "GET", "GET");
    assert.equal(calls[0].init.body, undefined);
    assert.equal(calls[0].init.credentials, "same-origin");
    assert.equal(calls[1].url, "/api/subscriptions/7/reset-token");
    assert.equal(calls[2].url, "/api/subscriptions/7/preview?format=qx");
    assert.deepEqual(JSON.parse(calls[3].init.body), { name: "existing", user_ids: [1] });
    assert.equal(calls[4].url, "/api/singbox/users/19/export?address_family=ipv6");
    assert.equal(calls[4].init.credentials, "same-origin");
  } finally { globalThis.fetch = originalFetch; globalThis.window = originalWindow; }
});

test("subscription page has no persistent bearer-token storage", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  assert.doesNotMatch(source, /localStorage|sessionStorage|writePreference|document\.cookie|indexedDB/);
  assert.match(source, /不轮换节点凭据/);
  assert.match(source, /不删除机器/);
});

test("viewing subscription links always retrieves the saved token with authenticated GET, never reset", async () => {
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  const calls = [];
  globalThis.window = { location: { pathname: "/" } };
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(JSON.stringify({ token: "saved-token" }), { status: 200 });
  };
  try {
    for (let index = 0; index < 2; index++) assert.deepEqual(await api.getSubscriptionLink(7), { token: "saved-token" });
    assert.equal(calls.length, 2);
    for (const { url, init } of calls) {
      assert.equal(url, "/api/subscriptions/7/link");
      assert.equal(init.method, "GET");
      assert.equal(init.credentials, "same-origin");
      assert.equal(init.cache, "no-store");
      assert.equal(init.body, undefined);
    }
  } finally { globalThis.fetch = originalFetch; globalThis.window = originalWindow; }
});

test("legacy subscription link failure preserves the server warning and never resets automatically", async () => {
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  const calls = [];
  const warning = "旧订阅需手动重置一次以启用查看；现有地址仍有效";
  globalThis.window = { location: { pathname: "/" } };
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(JSON.stringify({ error: warning, code: "subscription_link_unavailable" }), { status: 409 });
  };
  try {
    await assert.rejects(api.getSubscriptionLink(7), (error) => error.status === 409 && error.message === warning);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].init.method, "GET");
  } finally { globalThis.fetch = originalFetch; globalThis.window = originalWindow; }
});

test("view and reset have separate controls and failed views cannot leave a stale token modal", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  const view = source.slice(source.indexOf("async function viewLink("), source.indexOf("async function resetToken("));
  assert.match(view, /setIssued\(null\)[\s\S]*await api\.getSubscriptionLink/);
  assert.doesNotMatch(view, /resetSubscriptionToken|resetToken\(/);
  assert.match(view, /catch \(cause\)[\s\S]*setError\(message\(cause\)\)/);
  assert.match(source, /viewLink\(subscription\)\}><Link2 size=\{14\} \/>订阅链接/);
  assert.match(source, /aria-label="重置订阅链接"[^>]*onClick=\{\(\) => void resetToken\(subscription\)\}/);
  assert.match(source, /subscription\.link_available === false/);
  assert.match(source, /旧订阅需手动重置一次以启用查看；现有地址仍有效/);
  assert.match(source, /链接含访问凭据，请勿公开/);
  assert.match(source, /各客户端仅导出兼容节点/);
  assert.doesNotMatch(source, /仅本次显示|找回时必须重置|重置并获取链接/);
});


test("subscription UI exposes member details and four collection actions with occupied-node selection", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  const cards = source.slice(source.indexOf("{subscriptions.map"), source.indexOf("{editor &&"));
  // Two ways into the member list (count chip, "还有 N 个") plus the four collection actions.
  assert.equal((cards.match(/<button /g) ?? []).length, 6);
  assert.equal((cards.match(/setViewingMembers\(subscription\)/g) ?? []).length, 2);
  for (const action of ["setEditor(subscription)", "viewLink(subscription)", "resetToken(subscription)", "remove(subscription)"]) assert.ok(cards.includes(action), action);
  assert.doesNotMatch(source, /quota_bytes|expires_at|subscriptionPort|subscriptionSNI|exportSingBoxUser|previewSubscription/);
  assert.match(source, /useState<number\[\]>\(\(\) => subscription\?\.members\.map\(\(m\) => m\.user_id\) \?\? \[\]\)/);
  assert.match(source, /aria-checked=\{checked\}/);
  assert.match(source, /disabled=\{occupied/);
  assert.match(source, /已属于/);
  assert.match(source, /cause\.status === 409[\s\S]*await load\(\)/);
  assert.match(source, /旧独立额度订阅需要先迁移/);
  assert.match(source, /subscription\.mode !== "collection"/);
  assert.match(source, /节点、服务和密钥均保留/);
});

test("subscription rename validates trimmed Unicode names independently of membership", () => {
  assert.equal(subscriptionName("  新名称  "), "新名称");
  assert.throws(() => subscriptionName(" \n\t "), /请输入订阅名称/);
  assert.equal(subscriptionName("a"), "a");
  assert.equal(subscriptionName("中".repeat(64)), "中".repeat(64));
  assert.equal(subscriptionName("😀".repeat(64)), "😀".repeat(64));
  assert.throws(() => subscriptionName("😀".repeat(65)), /64/);
});

test("subscription PATCH sends only the name and nodes and preserves server errors", async () => {
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  const calls = [];
  globalThis.window = { location: { pathname: "/" } };
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(calls.length === 1 ? { id: 7, name: "新名称" } : { error: "更新失败" }), { status: calls.length === 1 ? 200 : 400 });
  };
  try {
    assert.deepEqual(await api.updateSubscription(7, { name: "新名称", user_ids: [99], enabled: false }), { id: 7, name: "新名称" });
    await assert.rejects(api.updateSubscription(7, { name: "重试" }), /更新失败/);
    assert.equal(calls.length, 2);
    for (const { url, init } of calls) {
      assert.equal(url, "/api/subscriptions/7");
      assert.equal(init.method, "PATCH");
      assert.equal(init.credentials, "same-origin");
    }
    assert.deepEqual(JSON.parse(calls[0].init.body), { name: "新名称", user_ids: [99] }, "policy fields never go out");
    assert.deepEqual(Object.keys(JSON.parse(calls[1].init.body)), ["name"]);
  } finally { globalThis.fetch = originalFetch; globalThis.window = originalWindow; }
});

test("the editor is prefilled from the subscription, blocks duplicate saves, and keeps the link", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  const save = source.slice(source.indexOf("async function save("), source.indexOf("async function setInfoNodes("));
  const editor = source.slice(source.indexOf("function SubscriptionEditor("));
  assert.match(source, /onClick=\{\(\) => setEditor\(subscription\)\}/);
  assert.match(editor, /useState\(subscription\?\.name \?\? ""\)/);
  assert.match(editor, /if \(pending\.current\) return/);
  assert.match(editor, /fieldset disabled=\{busy\}/);
  assert.match(editor, /subscriptionInput\(name, availableSelection, candidates, ownID\)/);
  assert.match(editor, /catch \(cause\) \{ setError\(message\(cause\)\); \}/);
  assert.match(editor, /if \(!busy\) onClose\(\)/);
  assert.match(save, /await api\.updateSubscription\(existing\.id, input\)/);
  assert.match(save, /await load\(\)/);
  // Editing never issues a new link.
  assert.doesNotMatch(save.slice(0, save.indexOf("} else {")), /resetSubscriptionToken|createSubscription|token/);
});

test("subscription node choices are labelled checkboxes with readable touch-target styles", () => {
  const source = readFileSync(new URL("../src/pages/Subscriptions.tsx", import.meta.url), "utf8");
  const css = readFileSync(new URL("../src/pages/management-redesign.css", import.meta.url), "utf8");
  assert.match(source, /maxLength=\{64\}/);
  assert.match(source, /role="checkbox"\s+aria-checked=\{checked\}/);
  assert.match(source, /className=\{`sub-pick-item/);
  assert.match(css, /\.sub-pick-item \{[^}]*display: flex;[^}]*min-height: 46px;/);
  assert.match(css, /\.sub-pick-text strong \{[^}]*text-overflow: ellipsis;/);
});
