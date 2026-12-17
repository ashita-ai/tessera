#!/bin/sh
# Read-only black-box regression tests for the CLI. Never build or start the apps.
set -eu
export GIT_TERMINAL_PROMPT=0 GIT_LFS_SKIP_SMUDGE=1 GIT_OPTIONAL_LOCKS=0
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bin=${TESSERA_BIN:-./bin/tessera}
test -x "$bin" || { echo "Run make build first." >&2; exit 1; }
command -v jq >/dev/null || { echo "Install jq to check the JSON maps." >&2; exit 1; }
command -v helm >/dev/null || { echo "Install Helm to render the Airflow chart." >&2; exit 1; }

# Cross-check the agent's answer against a physical line in the pinned source.
# A graph edge by itself cannot verify a handler range or spec ownership.
check_impact() {
    jq -nc --arg file "$1" --argjson line "$2" \
        '{jsonrpc:"2.0",id:1,method:"tools/call",params:{name:"tessera_impact",arguments:{$file,$line}}}' \
        > "$work/question.json"
    "$bin" mcp --local "$dir" < "$work/question.json" > "$work/answer.json"
    jq -e --arg op "$3" --arg kind "$4" '
        .result.structuredContent |
        .status == "located" and .total_matches == 1 and
        (.results[0] | .operation == $op and .watch_arguments.operation == $op and
         (.matched_by | index($kind) != null) and ('"$5"'))' "$work/answer.json" > /dev/null || {
        echo "Incorrect impact for $name $1:$2" >&2
        exit 1
    }
}

check_project() {
    repo=$1
    sha=$2
    assertion=$3
    name=${repo##*/}
    if [ -n "${TESSERA_SAMPLES_DIR:-}" ]; then
        dir=$TESSERA_SAMPLES_DIR/$name
    else
        dir=$work/$name
        git init -q "$dir"
        git -C "$dir" fetch -q --no-tags --depth=1 "https://github.com/$repo.git" "$sha"
        git -C "$dir" -c core.hooksPath=/dev/null checkout -q --detach "$sha"
    fi
    if [ "$(git -C "$dir" rev-parse HEAD)" != "$sha" ]; then
        echo "Expected $repo at $sha" >&2
        exit 1
    fi
    echo "Checking $repo at $sha"
    for pass in 1 2; do
        "$bin" scan "$dir" --format json > "$work/map.json"
        jq -e 'def edge($from; $to; $op):
            any(.dependencies[]; .consumer == $from and .producer == $to and .operation_key == $op);
            '"$assertion" "$work/map.json" > /dev/null || {
            echo "Missing or incorrect mapping in $name" >&2
            exit 1
        }
        # Ordering and local paths are incidental. Compare identities and evidence.
        jq -S '{
            services: [.services[] | {name, kind, service_aliases, routes: .runtime_needs.exposed_routes, locations: .runtime_needs.route_locations}] | sort,
            specs: [.specs[] | {service_name, interface_name, protocol, rel_path}] | sort,
            route_matches: ((.route_matches // []) | sort),
            dependencies: (.dependencies | sort)
        }' "$work/map.json" > "$work/scan-$pass.json"
    done
    diff -u "$work/scan-1.json" "$work/scan-2.json"
    case "$name" in
        airflow)
            check_impact airflow-core/src/airflow/api_fastapi/core_api/routes/public/version.py 33 \
                "GET /api/v2/version" handler \
                '.contract_state == "matched" and .registrations[0].handler.name == "get_version" and
                 any(.call_sites[]; .consumer == "edge3" and (.location | endswith("NavTabs.tsx:38")) and
                     .possible_read.field == "version" and (.possible_read.body | endswith("NavTabs.tsx:39")) and
                     (.possible_read.location | endswith("NavTabs.tsx:47")))'
            ;;
        microservices-demo)
            check_impact protos/demo.proto 26 "hipstershop.CartService/EmptyCart" contract \
                '.service == "cartservice" and (.contracts | length) == 1 and .contracts[0].definition.start == 26 and
                 ([.call_sites[].consumer] | unique) == ["checkoutservice", "frontend"]'
            ;;
        bank-of-anthos)
            check_impact src/frontend/frontend.py 374 "POST /contacts/{username}" caller \
                '.service == "contacts" and .registrations[0].handler.name == "add_contact"'
            ;;
        superset)
            check_impact superset/charts/api.py 490 "GET /api/v1/chart/{id_or_uuid}" handler \
                '.registrations[0].handler.start == 481 and .contract_state == "matched"'
            ;;
        libredesk)
            check_impact cmd/teams.go 17 "GET /api/v1/teams" handler \
                '.registrations[0].location == "cmd/handlers.go:175" and any(.call_sites[]; .consumer == "frontend")'
            check_impact frontend/apps/main/src/views/admin/macros/MacroList.vue 60 "GET /api/v1/macros/compact" client_call \
                '.registrations[0].handler.name == "handleGetMacrosCompact" and
                 any(.call_sites[]; .location == "frontend/apps/main/src/api/index.js:364" and
                     .client_calls[0] == "frontend/apps/main/src/views/admin/macros/MacroList.vue:60" and
                     .possible_read == null)'
            # A dynamic segment selects user or team at runtime. Neither
            # registration is a verified caller match.
            "$bin" preflight --local "$dir" frontend/apps/main/src/stores/conversation.js:954 > "$work/dynamic.json"
            jq -e '.status == "unresolved" and (.watch_targets // [] | length == 0) and
                .impact.total_matches == 0 and (.impact.dynamic_path |
                    .segment == 6 and .call == "frontend/apps/main/src/api/index.js:302" and
                    [.candidates[].registration] == ["cmd/handlers.go:68","cmd/handlers.go:67"])' "$work/dynamic.json" > /dev/null
            ;;
        immich)
            check_impact open-api/immich-openapi-specs.json 4148 "POST /assets" contract \
                '.service == "immich" and any(.call_sites[]; .consumer == "cli")'
            ;;
    esac
    if [ "$name" = airflow ]; then
        # Raising the polling interval rejects previously valid requests.
        spec="$dir/airflow-core/src/airflow/api_fastapi/core_api/openapi/v2-rest-api-generated.yaml"
        sed '/- name: interval$/,/title: Interval$/s/exclusiveMinimum: 0\.0$/exclusiveMinimum: 1.0/' \
            "$spec" > "$work/interval.yaml"
        status=0
        "$bin" diff "$spec" "$work/interval.yaml" --format json > "$work/interval.json" || status=$?
        test "$status" -eq 1
        jq -e '.is_breaking and (.changes | length) == 1 and
            .changes[0].operation == "GET /api/v2/dags/{dag_id}/dagRuns/{dag_run_id}/wait" and
            .changes[0].field_path == "query.interval" and
            .changes[0].code == "REQUEST_CONSTRAINT_TIGHTENED"' "$work/interval.json" > /dev/null

        # The pinned chart vendors PostgreSQL. Render locally, without cluster access.
        # Generated Secret data varies between renders. Only check the map.
        KUBECONFIG=/dev/null helm template airflow "$dir/chart" --namespace airflow > "$work/airflow.yaml"
        "$bin" discover k8s --file "$work/airflow.yaml" --namespace airflow --format json > "$work/airflow.json"
        jq -e '([.nodes[].name] | sort) == [
                "airflow-api-server", "airflow-dag-processor", "airflow-postgresql", "airflow-redis",
                "airflow-scheduler", "airflow-statsd", "airflow-triggerer", "airflow-worker"
            ] and all(.nodes[]; .namespace == "airflow") and
            any(.nodes[]; .name == "airflow-postgresql" and .kind == "database" and
                .service_aliases == ["airflow-postgresql-hl"]) and
            ([.nodes[].secret_refs] | add) == 51 and
            all(.edges[]; .source == "kubernetes:configmap" and .operation_key == "*" and
                .evidence == "mounted configmap") and
            ([.edges[] | [.consumer, .producer]] | sort) ==
              (["airflow-api-server", "airflow-dag-processor", "airflow-scheduler",
                "airflow-triggerer", "airflow-worker"] |
               [.[] as $from | ("airflow-api-server", "airflow-statsd") |
                select(. != $from) | [$from, .]] | sort)' \
            "$work/airflow.json" > /dev/null || {
            echo "Incorrect Airflow workloads, aliases, Secret references or inferred connections" >&2
            exit 1
        }
    fi
    if [ "$name" = eShop ]; then
        # IDs may be numbers or strings. Check both directions of a shared schema.
        spec="$dir/src/Catalog.API/Catalog.API.json"
        jq 'del(.components.schemas.CatalogItem.properties.id.pattern)' "$spec" > "$work/item.json"
        status=0
        "$bin" diff "$spec" "$work/item.json" --format json > "$work/item-diff.json" || status=$?
        test "$status" -eq 1
        jq -e '.is_breaking and .breaking_count == 7 and
            any(.changes[]; .operation == "GET /api/catalog/items" and .field_path == "data[].id" and
                .code == "RESPONSE_PATTERN_REMOVED" and .severity == "breaking") and
            any(.changes[]; .operation == "POST /api/catalog/items" and .field_path == "id" and
                .code == "REQUEST_PATTERN_REMOVED" and .severity != "breaking")' "$work/item-diff.json" > /dev/null
    fi
    if [ "$name" = etcd ]; then
        # A shared Swagger 2.0 schema is used by both range and transaction replies.
        spec="$dir/Documentation/dev-guide/apispec/swagger/rpc.swagger.json"
        jq 'del(.definitions.etcdserverpbRangeResponse.properties.kvs)' "$spec" > "$work/removed.json"
        status=0
        "$bin" diff "$spec" "$work/removed.json" --format json > "$work/diff.json" || status=$?
        test "$status" -eq 1
        jq -e '.is_breaking and
            any(.changes[]; .operation == "POST /v3/kv/range" and .field_path == "kvs" and .severity == "breaking") and
            any(.changes[]; .operation == "POST /v3/kv/txn" and .field_path == "responses[].response_range.kvs" and .severity == "breaking")' \
            "$work/diff.json" > /dev/null
    fi
    if [ "$name" = microservices-demo ]; then
        "$bin" discover k8s --file "$dir/release/kubernetes-manifests.yaml" \
            --namespace boutique --format json > "$work/manifest.json"
        jq -e '(.nodes | length) == 12 and (.edges | length) == 16 and
            any(.nodes[]; .name == "frontend" and .service_aliases == ["frontend-external"]) and
            any(.edges[]; .consumer == "checkoutservice" and .producer == "cartservice")' \
            "$work/manifest.json" > /dev/null
    fi
}

check_project apache/airflow 8d7eed76a97ef2c3e0032503d47933bf7ab31eda \
    'edge("edge3"; "airflow-core"; "GET /api/v2/version") and
     any(.services[]; .name == "airflow-core" and
        (.runtime_needs.route_locations["GET /api/v2/version"] | endswith("/routes/public/version.py:28"))) and
     all(.services[]; .name != "RELEASE-NAME-kerberos-kdc") and
     ([.route_matches[] | select(.service_name == "airflow-core")] |
        (map(select(.spec_path | endswith("/v2-rest-api-generated.yaml"))) | length) == 139 and
        (map(select(.spec_path | endswith("/_private_ui.yaml"))) | length) == 38 and
        any(.[]; .operation == "GET /api/v2/dags/{dag_id}" and
            (.location | endswith("/routes/public/dags.py:209"))))'
check_project apache/airflow-client-python 2239fa90fba4f5bc484d465e045aadf309981b5d \
    'any(.specs[]; .rel_path == "spec/v2.yaml") and (.dependencies | length) == 0'

# Exercise both a full checkout and just its contract. Generated SDK methods
# identify a client snapshot without implying application traffic.
samples=${TESSERA_SAMPLES_DIR:-$work}
airflow=$(cd "$samples/airflow" && pwd -P)
sdk=$(cd "$samples/airflow-client-python" && pwd -P)
for api in "$airflow" "$airflow/airflow-core/src/airflow/api_fastapi/core_api/openapi/v2-rest-api-generated.yaml"; do
    "$bin" scan "$api" "$sdk" -f json > "$work/workspace.json"
    jq -e '(.client_snapshots | length) == 1 and
        (.client_snapshots[0] | .consumer == "apache-airflow-client" and
            .matched_operations == 134 and (.missing_operations | length) == 5 and
            (.extra_operations | length) == 0 and (.used_missing_operations | length) == 0) and
        (.client_snapshots[0].producer as $server |
            [.dependencies[] | select(.consumer == "apache-airflow-client") | [.producer, .operation_key, .source]]
            == [[$server, "*", "code:client-snapshot"]]) and
        all(.specs[]; .service_name != "apache-airflow-client")' "$work/workspace.json" > /dev/null || {
        echo "Incorrect client snapshot or inferred SDK usage for $api" >&2
        exit 1
    }
done

# The generated Python client is a snapshot. Only the observed source call
# from the UI belongs in the trace, even with both projects selected.
"$bin" mcp --local "$airflow" --local "$sdk" <<'EOF' > "$work/trace.json"
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_impact","arguments":{"file":"airflow/airflow-core/src/airflow/api_fastapi/core_api/routes/public/version.py","line":28}}}
EOF
jq -e '.result.structuredContent |
    .scope == "workspace" and .status == "located" and .total_matches == 1 and
    (.results[0] | .operation == "GET /api/v2/version" and .contract_state == "matched" and
     (.contracts[0].path | endswith("/v2-rest-api-generated.yaml")) and
     [.call_sites[].consumer] == ["edge3"] and (.call_sites[0].location | endswith("/NavTabs.tsx:38")) and
     (has("watch_arguments") | not))' "$work/trace.json" > /dev/null || {
    echo "Incorrect Airflow workspace trace" >&2
    exit 1
}

check_project GoogleCloudPlatform/microservices-demo d2e4dbdd50def1eb3afd8a73e0900628fd95fa53 \
    'edge("checkoutservice"; "cartservice"; "hipstershop.CartService/EmptyCart") and
     any(.services[]; .name == "frontend" and .service_aliases == ["frontend-external"]) and
     (any(.services[]; .name == "frontend-external") | not)'
check_project GoogleCloudPlatform/bank-of-anthos dd38d6c30705b8a2a3cab1f6338b9624e3ca2aaf \
    'all(.services[]; .name != "ignored-by-kustomize") and
     ([.services[] | select(.runtime_needs.exposed_routes != null) |
         [.name, (.runtime_needs.exposed_routes | unique | length)]] | sort) == [
         ["balancereader",4], ["contacts",4], ["frontend",14], ["ledgerwriter",3],
         ["transactionhistory",4], ["userservice",4]
     ] and
     any(.services[]; .name == "frontend" and (.runtime_needs.exposed_routes | index("GET /") != null)) and
     edge("frontend"; "contacts"; "POST /contacts/{username}") and
     edge("frontend"; "ledgerwriter"; "POST /transactions") and
     edge("frontend"; "userservice"; "POST /login") and
     edge("frontend"; "userservice"; "POST /users") and
     edge("frontend"; "balancereader"; "*") and
     edge("frontend"; "transactionhistory"; "*") and
     any(.dependencies[]; .consumer == "ledgerwriter" and .producer == "balancereader" and
         .operation_key == "GET /balances/{accountId}" and .source == "code:http" and
         (.evidence | endswith("/LedgerWriterController.java:215"))) and
     any(.dependencies[]; .consumer == "frontend" and .producer == "contacts" and
         .source == "code:http" and .evidence == "src/frontend/frontend.py:374") and
     ([.dependencies[] | select(.source == "code:database") | [.consumer, .producer]] | sort) == [
         ["balancereader","ledger-db"], ["contacts","accounts-db"], ["ledgerwriter","ledger-db"],
         ["transactionhistory","ledger-db"], ["userservice","accounts-db"]
     ] and
     ([.services[] | select(.kind == "database") | .name] | sort) == ["accounts-db","ledger-db"] and
     any(.services[]; .name == "balancereader" and
         (.runtime_needs.exposed_routes | index("GET /balances/{accountId}") != null))'
check_project open-telemetry/opentelemetry-demo bc82e79f8e7224c4604e9f6bf1df2d81cd471d73 \
    'edge("checkout"; "cart"; "oteldemo.CartService/GetCart")'
check_project dotnet/eShop f75cb1d7f56b6a65dbe0eb578a3e8317a542d6bd \
    'edge("basket-api"; "eventbus"; "*") and any(.specs[]; .service_name == "basket-api" and .protocol == "grpc")'
check_project BuoyantIO/emojivoto 9799218dbc08ff716554557f53fa71f181c98ff8 \
    'edge("web"; "emoji"; "emojivoto.v1.EmojiService/ListAll")'
check_project etcd-io/etcd f889d44fa78234bce067f6df2521b84718bd373a \
    '([.specs[] | select(.protocol == "grpc") | .interface_name] | sort) ==
     ["Auth","Cluster","KV","Lease","Maintenance","Watch","v3election","v3lock"]'
check_project apache/superset 57f28f3e5f6355eb502dfd22113bf7546dcdf67f \
    'edge("superset-frontend"; "superset"; "GET /api/v1/theme/") and
     ([.route_matches[] | select(.service_name == "superset")] |
        length == 255 and
        all(.[]; .spec_path == "docs/static/resources/openapi.json") and
        any(.[]; .operation == "GET /api/v1/chart/{id_or_uuid}" and .location == "superset/charts/api.py:481") and
        any(.[]; .operation == "POST /api/v1/chart/" and .location == "superset/charts/api.py:836") and
        any(.[]; .operation == "DELETE /api/v1/theme/{pk}" and .location == "superset/themes/api.py:209")) and
     (any(.dependencies[]; .consumer == "mcp_service" and .source == "code:database" and
      (.producer == "db" or .producer == "db-light")) | not)'
check_project abhinavxd/libredesk 554b77bd6125e83a8262c7ad49a5ab506b0b7b3a \
    'edge("frontend"; "app"; "GET /api/v1/teams") and
     any(.services[]; .name == "app" and .runtime_needs.route_locations["GET /api/v1/teams"] == "cmd/handlers.go:175") and
     ([.dependencies[] | select(.consumer == "frontend" and .producer == "app" and .source == "code:http"
        and .operation_key != "*") | .operation_key] | unique | length >= 269) and
     all(.dependencies[]; ((.evidence // "") | contains(".cy.js:") | not))'
check_project immich-app/immich b701b6fa06a7dd39a974f09ba10617e336378f07 \
    'edge("cli"; "immich"; "POST /assets") and
     any(.specs[]; .service_name == "immich" and .rel_path == "open-api/immich-openapi-specs.json") and
     edge("immich"; "immich-machine-learning"; "*")'
echo "Public project checks passed."
