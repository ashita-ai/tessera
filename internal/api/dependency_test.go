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
