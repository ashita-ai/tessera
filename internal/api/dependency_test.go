package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestDeclareOnlyKnownOperationsAndClearFields(t *testing.T) {
	base := setupTestServer(t).URL + "/api/v1"
	post := func(path string, payload any, status int) map[string]any {
		t.Helper()
		res, out := doJSON(t, http.MethodPost, base+path, payload)
		if res.StatusCode != status {
			t.Fatalf("%s got %d want %d: %+v", path, res.StatusCode, status, out)
		}
		return out
	}
	for _, name := range []string{"caller", "producer"} {
		post("/services", map[string]any{"name": name}, 201)
	}
	dep := map[string]any{"consumer_service_id": "caller", "producer_service_id": "producer", "operation_key": "Query.total"}
	post("/dependencies", dep, 201)
	post("/services/producer/publish", map[string]any{"interfaces": []any{
		map[string]string{"interface_name": "cart", "protocol": "graphql", "raw_spec": "type Query { total: Int }"},
		map[string]string{"interface_name": "receipt", "protocol": "graphql", "raw_spec": "type Query { details: String }"},
	}}, 201)
	_, out := doJSON(t, http.MethodGet, base+"/services/producer/interfaces", nil)
	for _, v := range out["interfaces"].([]any) {
		if info := v.(map[string]any); info["name"] == "receipt" {
			dep["interface_id"] = info["id"]
		}
	}
	post("/dependencies", dep, 400)
	delete(dep, "interface_id")
	dep["operation_key"] = "Query.ttoal"
	if err := post("/dependencies", dep, 400); !strings.Contains(err["error"].(string), "operation_key") {
		t.Fatal(err)
	}
	dep["operation_key"] = " Query.total "
	dep["used_fields"] = []string{" "}
	post("/dependencies", dep, 400)
	dep["used_fields"] = []string{" amount "}
	result := post("/dependencies", dep, 201)
	if result["operation_key"] != "Query.total" || result["used_fields"].([]any)[0] != "amount" {
		t.Fatal(result)
	}
	delete(dep, "used_fields")
	if result := post("/dependencies", dep, 201); result["used_fields"] == nil {
		t.Fatal("omission cleared projection")
	}
	dep["used_fields"] = []string{}
	if result := post("/dependencies", dep, 201); result["used_fields"] != nil {
		t.Fatal("empty array did not restore coverage")
	}
	dep["operation_key"] = "*"
	post("/dependencies", dep, 201)
}

func TestConditionalDeclarationWrites(t *testing.T) {
	base := setupTestServer(t).URL + "/api/v1"
	for _, name := range []string{"consumer", "producer"} {
		if resp, out := doJSON(t, http.MethodPost, base+"/services", map[string]any{"name": name}); resp.StatusCode != 201 {
			t.Fatal(out)
		}
	}
	url := base + "/dependencies"
	save := func(at, field string, status int) map[string]any {
		t.Helper()
		resp, out := doJSON(t, http.MethodPost, url, map[string]any{
			"consumer_service_id": "consumer", "producer_service_id": "producer", "used_fields": []string{field}, "expected_updated_at": at,
		})
		if resp.StatusCode != status || status == 409 && out["code"] != "DECLARATION_STALE" {
			t.Fatalf("want %d got %d %v", status, resp.StatusCode, out)
		}
		return out
	}
	save("invalid", "name", 400)
	first := save("", "id", 201)
	save("", "total", 409)
	second := save(first["updated_at"].(string), "status", 201)
	save(first["updated_at"].(string), "total", 409)
	if first["id"] != second["id"] || first["updated_at"] == second["updated_at"] {
		t.Fatal("edit must preserve identity and change the timestamp")
	}
	resp, _ := doJSON(t, http.MethodDelete, url+"/"+second["id"].(string), nil)
	if resp.StatusCode >= 300 {
		t.Fatal(resp.StatusCode)
	}
	save(second["updated_at"].(string), "name", 409)
	save("", "customer", 201)
}

func TestScopedDeclarationsKeepBothInterfaces(t *testing.T) {
	base := setupTestServer(t).URL + "/api/v1"
	post := func(path string, payload any, status int) map[string]any {
		t.Helper()
		res, out := doJSON(t, http.MethodPost, base+path, payload)
		if res.StatusCode != status {
			t.Fatalf("%s got %d want %d: %+v", path, res.StatusCode, status, out)
		}
		return out
	}
	for _, name := range []string{"app", "producer"} {
		post("/services", map[string]any{"name": name}, 201)
	}
	schema := func(name, fields string) map[string]string {
		return map[string]string{"interface_name": name, "protocol": "graphql", "raw_spec": "type Query { item: Item } type Item { " + fields + " }"}
	}
	post("/services/producer/publish", map[string]any{"interfaces": []any{
		schema("public", "id: ID price: Int"), schema("private", "id: ID price: Int"),
	}}, 201)
	_, body := doJSON(t, http.MethodGet, base+"/services/producer/interfaces", nil)
	ids := map[string]string{}
	for _, entry := range body["interfaces"].([]any) {
		iface := entry.(map[string]any)
		ids[iface["name"].(string)] = iface["id"].(string)
	}
	save := func(iface, field string, guard *string, status int) map[string]any {
		t.Helper()
		in := map[string]any{"consumer_service_id": "app", "producer_service_id": "producer", "operation_key": "Query.item", "interface_id": ids[iface], "used_fields": []string{field}}
		if guard != nil {
			in["expected_updated_at"] = *guard
		}
		return post("/dependencies", in, status)
	}
	public := save("public", "price", nil, 201)
	private := save("private", "id", nil, 201)
	if public["id"] == private["id"] {
		t.Fatal("one interface replaced another")
	}
	publicStamp := public["updated_at"].(string)
	if out := save("", "id", &publicStamp, 409); out["code"] != "DECLARATION_STALE" {
		t.Fatal(out)
	}
	if out := save("public", "price", &publicStamp, 201); out["id"] != public["id"] {
		t.Fatal(out)
	}
	result := post("/services/producer/publish", map[string]any{"interfaces": []any{schema("public", "id: ID")}}, 202)
	if result["action"] != "proposal_created" || len(result["affected_services"].([]any)) != 1 {
		t.Fatalf("public price removal escaped review: %+v", result)
	}
}

func TestPromoteConcreteCallWithinInterface(t *testing.T) {
	base := setupTestServer(t).URL + "/api/v1/"
	post := func(path string, body any, want int) map[string]any {
		t.Helper()
		res, out := doJSON(t, http.MethodPost, base+path, body)
		if res.StatusCode != want {
			t.Fatalf("%s: got %d want %d: %+v", path, res.StatusCode, want, out)
		}
		return out
	}
	for _, svc := range []string{"client", "shop"} {
		post("services", map[string]string{"name": svc}, 201)
	}
	schema := func(name, key string) map[string]string {
		return map[string]string{"interface_name": name, "protocol": "openapi", "raw_spec": `openapi: 3.0.3
info: {title: Shop, version: '1'}
paths:
  /items/{` + key + `}:
    get:
      responses:
        '200': {description: ok}
`}
	}
	post("services/shop/publish", map[string]any{"interfaces": []any{schema("public", "sku"), schema("private", "id")}}, 201)
	_, out := doJSON(t, http.MethodGet, base+"services/shop/interfaces", nil)
	ids := map[string]string{}
	for _, item := range out["interfaces"].([]any) {
		iface := item.(map[string]any)
		ids[iface["name"].(string)] = iface["id"].(string)
	}
	const path = "discover/promote-edge"
	body := map[string]any{"consumer_service_id": "client", "producer_service_id": "shop", "interface_id": ids["private"], "operation_key": "GET /items/42", "used_fields": []string{" "}}
	post(path, body, 400)
	body["used_fields"] = []string{" price "}
	body["producer_service_id"] = "client"
	post(path, body, 400)
	body["producer_service_id"] = "shop"
	body["operation_key"] = "GET /other"
	post(path, body, 400)
	body["operation_key"] = "GET /items/42"
	delete(body, "interface_id")
	if out := post(path, body, 400); !strings.Contains(out["error"].(string), "Multiple routes") {
		t.Fatal(out)
	}
	for name, key := range map[string]string{"public": "sku", "private": "id"} {
		body["interface_id"] = ids[name]
		dep := post(path, body, 201)
		if dep["interface_id"] != ids[name] || dep["operation_key"] != "GET /items/{"+key+"}" || dep["used_fields"].([]any)[0] != "price" {
			t.Fatal(dep)
		}
		body["operation_key"] = "GET /items/43"
		post(path, body, 409)
	}
}
