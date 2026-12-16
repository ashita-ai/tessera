package grpcengine_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestOperationSitesOriginalSource(t *testing.T) {
	const raw = `syntax = "proto3";
package library.v2;
import "missing/types.proto";
// rpc NotAMethod(Item) returns (Item);
service Books {
  option deprecated = true;
  rpc Read(
      .common.Key
  ) returns (common.Book)
  ;
  rpc Sync(stream common.Book) returns (stream common.Book) {
    option (custom.note) = "rpc Fake(A) returns (B);";
  } // trailing comment
}

service Authors {
  rpc Read(common.Key) returns (common.Author);
}`
	want := map[string]grpcengine.OperationSite{
		"library.v2.Books/Read":   {Start: 7, End: 10},
		"library.v2.Books/Sync":   {Start: 11, End: 13},
		"library.v2.Authors/Read": {Start: 17, End: 17},
	}
	for _, source := range []string{raw, strings.ReplaceAll(raw, "\n", "\r\n")} {
		if got := grpcengine.OperationSites(source); !maps.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestOperationSitesMatchDescriptorKeys(t *testing.T) {
	const source = `syntax = "proto3";
message Item {}
service Catalog {
  rpc Read(Item) returns (Item); rpc Write(Item) returns (Item);
}`
	for _, raw := range []string{source, source + "\npackage shop.v1;"} {
		parsed, err := grpcengine.New().Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		sites := grpcengine.OperationSites(raw)
		if len(sites) != 2 || len(parsed.Operations) != len(sites) {
			t.Fatalf("got %v for %+v", sites, parsed.Operations)
		}
		for _, op := range parsed.Operations {
			if site := sites[op.Key]; site.Start != 4 || site.End != 4 {
				t.Errorf("%s: %+v", op.Key, site)
			}
		}
	}
}

func TestOperationSitesRejectAmbiguousLocations(t *testing.T) {
	const duplicate = `service Catalog {
  rpc Read(Item) returns (Item);
  rpc List(Item) returns (Item);
  rpc Read(Item) returns (Item);
  rpc Read(Item) returns (Item);
}`
	if got := grpcengine.OperationSites(duplicate); len(got) != 1 || got["Catalog/List"].Start != 3 {
		t.Fatalf("expected only the unique RPC: %v", got)
	}
	const service = "service Library { rpc List(Query) returns (Books); }"
	for _, raw := range []string{
		"", "message NoService {}",
		service + " service Broken { rpc Missing(",
		"package first; package second; " + service,
		service + "\n" + service,
		service + "\x00", service + "\xff",
		`{"tessera_protobuf":1,"root":"api.proto","source":"` + service + `"}`,
		strings.Repeat(" ", grpcengine.MaxBundleBytes) + service,
	} {
		if sites := grpcengine.OperationSites(raw); len(sites) != 0 {
			t.Errorf("unexpected evidence for %.80q: %v", raw, sites)
		}
	}
}

func TestOperationSitesWithTypesTransitiveAndCyclic(t *testing.T) {
	const raw = `syntax = "proto3";
package shop.v1;

enum OrderStatus {
  ORDER_STATUS_UNSPECIFIED = 0;
  ORDER_STATUS_OPEN = 1;
}

message Money {
  string currency = 1;
  int64 units = 2;
}

message Order {
  message LineItem {
    string sku = 1;
    Money price = 2;
  }
  enum Priority {
    PRIORITY_UNSPECIFIED = 0;
    PRIORITY_HIGH = 1;
  }
  string id = 1;
  OrderStatus status = 2;
  repeated LineItem items = 3;
  map<string, Money> adjustments = 4;
  oneof detail {
    Priority priority = 5;
    Node graph = 6;
  }
}

message Node {
  string label = 1;
  Node next = 2;
  .shop.v1.Money fee = 3;
}

message GetOrderRequest {
  string id = 1;
}

message ChargeRequest {
  v1.Money amount = 1;
}

message ChargeResponse {
  bool ok = 1;
}

message UnusedMessage {
  string note = 1;
}

service Orders {
  rpc GetOrder(GetOrderRequest) returns (Order);
}

service Billing {
  rpc Charge(ChargeRequest) returns (ChargeResponse);
}`

	ops, types := grpcengine.OperationSitesWithTypes(raw)
	if len(ops) != 2 || ops["shop.v1.Orders/GetOrder"].Start != 56 || ops["shop.v1.Billing/Charge"].Start != 60 {
		t.Fatalf("unexpected rpc sites: %+v", ops)
	}
	byName := map[string]grpcengine.TypeSite{}
	for _, ts := range types {
		byName[ts.Name] = ts
	}
	want := []struct {
		name       string
		start, end int
		ops        []string
	}{
		{"shop.v1.OrderStatus", 4, 7, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.Money", 9, 12, []string{"shop.v1.Billing/Charge", "shop.v1.Orders/GetOrder"}},
		{"shop.v1.Order", 14, 31, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.Order.LineItem", 15, 18, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.Order.Priority", 19, 22, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.Node", 33, 37, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.GetOrderRequest", 39, 41, []string{"shop.v1.Orders/GetOrder"}},
		{"shop.v1.ChargeRequest", 43, 45, []string{"shop.v1.Billing/Charge"}},
		{"shop.v1.ChargeResponse", 47, 49, []string{"shop.v1.Billing/Charge"}},
		{"shop.v1.UnusedMessage", 51, 53, nil},
	}
	for _, w := range want {
		got, ok := byName[w.name]
		if !ok {
			t.Fatalf("missing type site %s in %+v", w.name, types)
		}
		if got.Start != w.start || got.End != w.end || !slices.Equal(got.Operations, w.ops) {
			t.Errorf("%s: got %+v, want [%d..%d] ops=%v", w.name, got, w.start, w.end, w.ops)
		}
	}
}
