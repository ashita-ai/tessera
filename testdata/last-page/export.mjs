// During rollout either server version can answer the next request.
export async function exportOrders(get) {
  const ids = [];
  const seen = new Set();
  let path = "/orders";
  for (;;) {
    if (seen.has(path)) throw Error("Repeated page");
    seen.add(path);
    const page = await get(path);
    ids.push(...page.ids);
    const token = page.cursor ?? page.next;
    if (token === undefined) return ids;
    path = "/orders?after=" + encodeURIComponent(token);
  }
}
