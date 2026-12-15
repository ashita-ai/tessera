# Try Tessera with Apache Airflow

Follow an HTTP request from a caller to its Python handler, test a breaking change and compare the repository with a rendered Kubernetes chart. You can do all three without starting Airflow, connecting to a cluster or creating a Tessera account.

Use a [local Tessera binary](installation.md), Git and a POSIX shell. The final step also uses Helm. This walkthrough uses the same [Airflow revision](https://github.com/apache/airflow/tree/8d7eed76a97ef2c3e0032503d47933bf7ab31eda) as Tessera's public project tests.

## Find the code behind an operation

Fetch one revision in a temporary directory. The checkout can take a few minutes.

```sh
sample=$(mktemp -d)
git init -q "$sample/airflow"
git -C "$sample/airflow" fetch --depth=1 --no-tags https://github.com/apache/airflow.git 8d7eed76a97ef2c3e0032503d47933bf7ab31eda
git -C "$sample/airflow" checkout -q --detach FETCH_HEAD
tessera explore "$sample/airflow"
```

Open the printed address. Choose **Follow edge3 → airflow-core** and look for the call in `NavTabs.tsx:38`. Select **Find operation** to open one of the 181 contracted operations. The service page shows the Python registration, the two response fields and the expected status code.

Under **Who depends on this operation?**, choose **Inspect link** beside the static evidence for `edge3`. This returns to that specific dependency, even if another service exposes the same path. **Show all links** restores the caller’s other dependencies. You can also start at the server by choosing **Inspect callers** in its operation catalog or selecting a route under **What it needs & ownership**.

To see which field to test, open **Overview → API map → Trace code**. Enter the following location and choose **Trace impact**.

```text
providers/edge3/src/airflow/providers/edge3/plugins/www/src/layouts/NavTabs.tsx:47
```

The client calls the API at line 38. The query returns `res.data` at line 39 and passes `data.version` to a navigation helper at line 47. Click the source locations to follow the value back to the request. Both `version` and `git_version` appear in the contract. This particular read only points to `version`. Other consumers could use either field.

A declaration covering all operations can appear here even without a recorded call. A general link from a repository scan cannot establish which operation the client uses. An empty list leaves caller coverage unknown.

![The version handler at line 28 returns git_version and version](../assets/airflow-operation.png)

Return to **Overview** and select **View scan report**. The counts below belong to this checkout. Different revisions and chart settings can produce different maps.

1. Search for `GET /api/v2/version`. Under **Operation callers**, find the call from `edge3` to `airflow-core`. The source location tells you where to check the caller's intent.
2. With the same search, open **Matched routes**. Find the registration in `routes/public/version.py:28` and its OpenAPI file.
3. Search for `dags.py:209`. The GET handler for `/api/v2/dags/{dag_id}` gets part of its path from parent routers. Tessera follows the explicit imports and literal prefixes.
4. Clear the search. The 177 matched registrations include 139 public API routes and 38 separately documented UI routes. Four authentication operations use a runtime mount that this static scan cannot verify.

**Operation callers** shows source evidence. **Matched routes** connects a registration to a contract. Neither tells you how often the code runs. Use [traces](../guides/otel-setup.md) for that.

Press Ctrl+C to stop the preview. Keep using the same shell so `$sample` still points to the checkout.

## Add a separately released SDK

Fetch the [Python client](https://github.com/apache/airflow-client-python/tree/2239fa90fba4f5bc484d465e045aadf309981b5d) into a second directory. You can skip this step if you only need the server map.

```sh
git init -q "$sample/airflow-client-python"
git -C "$sample/airflow-client-python" fetch --depth=1 --no-tags https://github.com/apache/airflow-client-python.git 2239fa90fba4f5bc484d465e045aadf309981b5d
git -C "$sample/airflow-client-python" checkout -q --detach FETCH_HEAD
tessera explore "$sample/airflow" "$sample/airflow-client-python"
```

Open **View scan report**, then **Client snapshots**. Look for the SDK's `spec/v2.yaml`. The two documents share 134 operations by method and path. Five public server operations are missing from this copy. Tessera recognizes generated Python request serializers and associates the client spec with the matching server. This establishes a relationship between the projects. It does not establish payload compatibility or usage of those 134 methods.

Press Ctrl+C before continuing.

## Break a constraint in a copy

Airflow's DAG run wait operation accepts a positive polling interval. Raise the exclusive minimum from zero to one second in a separate file.

```sh
spec="$sample/airflow/airflow-core/src/airflow/api_fastapi/core_api/openapi/v2-rest-api-generated.yaml"
sed '/- name: interval$/,/title: Interval$/s/exclusiveMinimum: 0\.0$/exclusiveMinimum: 1.0/' \
  "$spec" > "$sample/stricter.yaml"
tessera diff "$spec" "$sample/stricter.yaml"
```

Expect one `REQUEST_CONSTRAINT_TIGHTENED` on `query.interval` for `GET /api/v2/dags/{dag_id}/dagRuns/{dag_run_id}/wait`. The command exits with status 1. An existing client polling once per second would fail validation. To roll out the change, keep accepting the old interval while those clients migrate.

The version call found earlier gives no evidence that the same caller uses the wait operation. Inspect the affected operation's callers before requesting approvals.

## Compare the deployment

Render the chart with its bundled PostgreSQL dependency. The pipe avoids saving generated configuration on disk.

```sh
helm template airflow "$sample/airflow/chart" --namespace airflow \
  | tessera explore --k8s - -n airflow
```

Expect **eight workloads** and **zero inferred connections**. Search for `airflow-postgresql-hl`. The headless Service points to the existing PostgreSQL workload, so it does not create a second database.

The chart has 51 references to Secret-backed environment values. Tessera counts those references without resolving their values. A workload list cannot establish who actually called PostgreSQL. For a deployed cluster, send traces with namespace and workload attributes to a [reachable receiver](../guides/docker.md#map-a-kubernetes-application). A Pod cannot reach the local preview through its own loopback address.

The checkout and edited copy stay in the temporary directory. Use `printf '%s\n' "$sample"` to locate it when you are finished.
