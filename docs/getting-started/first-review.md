# Find a caller that will break

A catalog API stops returning book titles. A storefront still calls `book.title.toUpperCase()`. Use the same change to try the browser, a terminal review and a coding agent. The client and server are source files only. You can follow the request without running either app.

Prefer a browser? [Try the interactive bookshop](../bookshop.html). It uses the same storefront with a Go handler so you can compare the contract check with a source warning. No installation is required.

## Create a disposable checkout

You need [Tessera on your PATH](installation.md), Git and a POSIX shell. From a Tessera source checkout, run the following commands. If you installed a binary, [download the example script](bookshop.sh), inspect it and substitute its path in the first line.

```sh
shop=$(sh docs/getting-started/bookshop.sh)
printf '%s\n' "$shop"
git -C "$shop" diff
```

The script creates a new temporary directory, commits a baseline in it and edits only the catalog. Keep this terminal open so you can reuse `$shop`. The storefront still expects the old response.

## Start from the caller

```sh
tessera explore "$shop"
```

1. Open the printed URL on the same computer. Choose **API map → Trace code**.
2. Enter `services/storefront/client.ts:2` and choose **Trace impact**.
3. Look for `GET /books/{id}` and its registration in `services/catalog/main.py:4`. Under **Possible callers**, follow the `title` read to `client.ts:4`. The route still matches the spec. Choose **Review changes** above the trace to see which part of the response disappeared.
4. For the same coverage as the CLI brief below, choose **Check HTTP routes**. Then choose **Copy brief for agent** to share the finding and its coverage. Press Escape to return to the trace. Use Ctrl+C in the terminal to stop the map.

![Tessera identifies title as the removed field and the storefront as a caller to test](../assets/bookshop-review.png)

## Verify the risk

```sh
tessera review "$shop" -f brief
```

Expect exit code `1`, `status: breaking` and `gate: fail`. Find `RESPONSE_FIELD_REMOVED` on `title`. In `evidence`, `call` points to line 2. The `possible_read` object follows the response body on line 3 to the `title` access on line 4. Field usage is still `unverified` because the consumer has no explicit field declaration. Verify the access in the client.

```sh
cat "$shop/services/storefront/client.ts"
```

Line 4 reads `book.title`. With `{"id":"42","title":"Dune"}` the result is `DUNE`. With `{"id":"42"}` the client tries to call `toUpperCase()` on `undefined`. Keep returning the title until the client can handle its absence.

## Give the same task to an agent

Use the directory printed above as the project in the [MCP configuration](../guides/mcp-agents.md#connect-a-checkout). Try this prompt.

> Call `tessera_impact` on `services/storefront/client.ts` line 2. Review the edits with `tessera_review`. Check the caller’s field access and show an input that fails. Use `tessera_watch` with service `catalog`, operation `GET /books/{id}`, control operation `GET /authors` and mode `breaking`. Did the second endpoint change?

Expect `breaking_contract` for the book and `unchanged` for the authors. The watch is a preview. It cannot contact a team.

### Why both routes still match

Ask `tessera_context` for `{"route_coverage":"matched","caller_check":"present"}`.
Expect `http_routes.matched` to be `2` and one result, `GET /books/{id}`.
Its example caller is `services/storefront/client.ts:2`. Change `caller_check`
to `"missing"` to see `GET /authors`, which has no local caller in this example.

Both registrations still match their OpenAPI methods and paths. The book
response lost `title`, so the field review above still fails. Use the
[route filters](../guides/mcp-agents.md#find-gaps-in-http-coverage) to find
calls to investigate, then review the actual change.

## Check the fix

In this temporary checkout only, restore the two catalog files and rerun the same review.

```sh
git -C "${shop:?Set shop to the temporary bookshop path}" restore services/catalog/main.py services/catalog/openapi.yaml
tessera review "$shop" -f brief
```

Expect `gate: pass` and `status: no_findings`. The tracked edits are gone. This comparison did not run a client test. The temporary checkout remains available if you want to try another change.
