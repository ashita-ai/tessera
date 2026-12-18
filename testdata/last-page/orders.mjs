// A five-order snapshot with a page size of two. The old build wrote
// the continuation under "next". Both keys are optional in the same spec.
const orders = [101, 102, 103, 104, 105];

export function handle(req, res) {
  const url = new URL(req.url, "http://localhost");
  const reply = (body, status = 200) => {
    res.writeHead(status, { "content-type": "application/json" });
    res.end(JSON.stringify(body));
  };
  if (req.method !== "GET") return reply({}, 405);
  if (url.pathname === "/orders/count") return reply({ count: orders.length });
  if (url.pathname !== "/orders") return reply({}, 404);

  const start = Number(url.searchParams.get("after") ?? 0);
  if (!Number.isSafeInteger(start) || start < 0 || start > orders.length) return reply({}, 400);
  const page = { ids: orders.slice(start, start + 2) };
  if (start + 2 < orders.length) page.cursor = String(start + 2);
  reply(page);
}
