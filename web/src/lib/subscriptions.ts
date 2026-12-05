import type { Subscription, SubscriptionCandidate, SubscriptionFormat, SubscriptionInput } from "../api";

export function subscriptionMemberDetails(members: Subscription["members"] | null | undefined, candidates: SubscriptionCandidate[]) {
  const byUserID = new Map(candidates.map((candidate) => [candidate.user_id, candidate]));
  return (members ?? []).map((member) => {
    const candidate = byUserID.get(member.user_id);
    return {
      user_id: member.user_id,
      name: candidate?.name || `节点 ID ${member.user_id}`,
      machine: candidate?.node_name || "—",
      protocol: member.protocol,
      port: member.port ?? candidate?.port ?? null,
    };
  });
}

export const subscriptionFormats: Array<[SubscriptionFormat, string]> = [
  ["clash", "Clash / Mihomo"], ["base64", "v2rayN"],
  ["shadowrocket", "Shadowrocket"], ["loon", "Loon"], ["qx", "Quantumult X"],
];

export function subscriptionURL(origin: string, token: string, format: SubscriptionFormat): string {
  return `${origin}/sub/${encodeURIComponent(token)}?format=${format}`;
}

/** The app's own import link for a subscription URL, or null where the client
 *  has none and the link has to be pasted by hand. */
export function subscriptionImportURL(format: SubscriptionFormat, url: string, name: string): string | null {
  const enc = encodeURIComponent;
  switch (format) {
    case "clash":
      return `clash://install-config?url=${enc(url)}&name=${enc(name)}`;
    case "shadowrocket":
      return `shadowrocket://add/sub://${btoa(url)}?remark=${enc(name)}`;
    case "loon":
      return `loon://import?nodelist=${enc(url)}`;
    case "qx":
      return `quantumult-x:///add-resource?remote-resource=${enc(JSON.stringify({ server_remote: [`${url}, tag=${name}`] }))}`;
    default:
      return null;
  }
}

export function subscriptionName(name: string): string {
  const trimmed = name.trim();
  if (!trimmed) throw new Error("请输入订阅名称");
  if (Array.from(trimmed).length > 64) throw new Error("订阅名称不能超过 64 个字符");
  return trimmed;
}

/** A node can be picked when it is free, or already in the subscription being edited. */
export function pickable(candidate: SubscriptionCandidate, ownID?: number): boolean {
  return candidate.subscription_id === null || candidate.subscription_id === ownID;
}

export function subscriptionInput(name: string, userIDs: number[], candidates: SubscriptionCandidate[], ownID?: number): SubscriptionInput {
  const trimmed = subscriptionName(name);
  if (userIDs.length < 1 || userIDs.length > 100) throw new Error("请选择 1–100 个已有节点");
  if (new Set(userIDs).size !== userIDs.length) throw new Error("不能重复选择节点");
  for (const id of userIDs) {
    const candidate = candidates.find((node) => node.user_id === id);
    if (!Number.isSafeInteger(id) || id < 1 || !candidate) throw new Error("所选节点已不可用，请刷新后重试");
    if (!pickable(candidate, ownID)) throw new Error(`「${candidate.name}」已属于「${candidate.subscription_name}」，请重新选择`);
  }
  return { name: trimmed, user_ids: [...userIDs] };
}
