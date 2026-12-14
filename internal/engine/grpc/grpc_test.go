package grpcengine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

const protoV1 = `
syntax = "proto3";
package orders.v1;

enum OrderStatus {
  ORDER_STATUS_UNSPECIFIED = 0;
  ORDER_STATUS_PENDING = 1;
  ORDER_STATUS_PAID = 2;
}

message GetOrderRequest {
  string order_id = 1;
  int32 version = 2;
}

message OrderResponse {
  string order_id = 1;
  int64 total_cents = 2;
  OrderStatus status = 3;
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (OrderResponse);
  rpc WatchOrder(GetOrderRequest) returns (stream OrderResponse);
}
`

func TestGRPCWireCompatibilityCatchesTagAndEncodingBreaks(t *testing.T) {
	eng := grpcengine.New()

	parsed, err := eng.Parse(protoV1)
	if err != nil {
		t.Fatalf("parse proto v1: %v", err)
	}
	if len(parsed.Operations) != 2 {
		t.Fatalf("expected 2 RPC operations, got %d", len(parsed.Operations))
	}

	// Compatible change: add new field #4, widen int32 -> int64
	protoCompat := `
syntax = "proto3";
package orders.v1;

enum OrderStatus {
  ORDER_STATUS_UNSPECIFIED = 0;
  ORDER_STATUS_PENDING = 1;
  ORDER_STATUS_PAID = 2;
  ORDER_STATUS_SHIPPED = 3;
}

message GetOrderRequest {
  string order_id = 1;
  int64 version = 2;
}

message OrderResponse {
  string order_id = 1;
  int64 total_cents = 2;
  OrderStatus status = 3;
  string tracking_url = 4;
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (OrderResponse);
  rpc WatchOrder(GetOrderRequest) returns (stream OrderResponse);
}
`
	compatDiff, err := eng.Diff(protoV1, protoCompat, domain.CompatBackward)
	if err != nil {
		t.Fatalf("diff compat: %v", err)
	}
	if compatDiff.IsBreaking {
		t.Fatalf("expected compatible proto diff, got: %+v", compatDiff.Changes)
	}

	// Breaking wire changes:
	// - Change wire number of order_id from 1 to 10
	// - Change total_cents from int64 (varint) to sint64 (zigzag) -> WIRE BREAK!
	// - Flip WatchOrder from server stream to unary
	// - Remove enum value ORDER_STATUS_PAID
	protoBreak := `
syntax = "proto3";
package orders.v1;

enum OrderStatus {
  ORDER_STATUS_UNSPECIFIED = 0;
  ORDER_STATUS_PENDING = 1;
}

message GetOrderRequest {
  string order_id = 10;
  int32 version = 2;
}

message OrderResponse {
  string order_id = 1;
  sint64 total_cents = 2;
  OrderStatus status = 3;
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (OrderResponse);
  rpc WatchOrder(GetOrderRequest) returns (OrderResponse);
}
`
	breakDiff, err := eng.Diff(protoV1, protoBreak, domain.CompatBackward)
	if err != nil {
		t.Fatalf("diff break: %v", err)
	}
	if !breakDiff.IsBreaking {
		t.Fatalf("expected breaking proto diff")
	}
	codes := map[string]bool{}
	for _, c := range breakDiff.Changes {
		if c.Severity == domain.SeverityBreaking {
			codes[c.Code] = true
		}
	}
	for _, want := range []string{
		"GRPC_FIELD_NUMBER_CHANGED",
		"GRPC_FIELD_WIRE_TYPE_CHANGED",
		"GRPC_STREAMING_CHANGED",
		"GRPC_ENUM_VALUE_REMOVED",
	} {
		if !codes[want] {
			t.Errorf("expected breaking code %s, got %+v", want, breakDiff.Changes)
		}
	}
}

func TestNestedTypesAndRequiredFields(t *testing.T) {
	const common = `syntax = "proto2"; package inventory;
	message A { message Product {} enum Color { RED = 0; GREEN = 1; } }
	message B { message Product {} enum Color { RED = 0; GREEN = 1; } }`
	oldSpec := common + `
	message Req { optional A.Product product = 1; optional A.Color color = 2; optional string id = 3; }
	service Catalog { rpc Get(A.Product) returns (A.Product); }`
	newSpec := strings.Replace(common, "GREEN = 1;", "", 1) + `
	message Req { optional B.Product product = 1; optional B.Color color = 2; required string id = 3; required string account = 4; }
	service Catalog { rpc Get(B.Product) returns (B.Product); }`
	diff, err := grpcengine.New().Diff(oldSpec, newSpec, domain.CompatBackward)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Req.product":                    "GRPC_FIELD_WIRE_TYPE_CHANGED",
		"Req.color":                      "GRPC_FIELD_WIRE_TYPE_CHANGED",
		"Req.id":                         "GRPC_FIELD_CARDINALITY_CHANGED",
		"Req.account":                    "GRPC_REQUIRED_FIELD_ADDED",
		"inventory.Catalog/Get.request":  "GRPC_METHOD_INPUT_CHANGED",
		"inventory.Catalog/Get.response": "GRPC_METHOD_OUTPUT_CHANGED",
		"A.Color.GREEN":                  "GRPC_ENUM_VALUE_REMOVED",
	}
	for _, ch := range diff.Changes {
		if ch.Severity != domain.SeverityBreaking || ch.Code != want[ch.Path] || ch.Suggestion == "" {
			t.Errorf("unexpected change: %+v", ch)
		}
		delete(want, ch.Path)
	}
	if len(want) > 0 {
		t.Fatalf("missed %v", want)
	}
}

func TestProtobufFieldExpansion(t *testing.T) {
	const schema = `syntax = "proto3";
	message Node { Node child = 1; int32 n = 2; }
	message Root { Node left = 1; Node right = 2; }
	service Tree { rpc Read (Root) returns (Root); }`
	eng := grpcengine.New()
	parsed, err := eng.Parse(schema)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"left", "left.child", "left.n", "right", "right.child", "right.n"}
	if len(parsed.Operations) != 1 || !slices.Equal(parsed.Operations[0].RequestFields, want) || !slices.Equal(parsed.Operations[0].ResponseFields, want) {
		t.Fatalf("unexpected recursive field paths: %+v", parsed.Operations)
	}
	var spec strings.Builder
	spec.WriteString(`syntax="proto3"; service Tree { rpc Read (M0) returns (M0); }`)
	for i := 0; i < 130; i++ {
		fmt.Fprintf(&spec, "message M%d { M%d child=1; }\n", i, i+1)
	}
	spec.WriteString("message M130 {}")
	if _, err := eng.Parse(spec.String()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("deep expansion: %v", err)
	}
}

func TestRPCTypeUsage(t *testing.T) {
	const before = `syntax = "proto3";
	package billing.v1;
	message Empty {}
	message Tree {
		enum Currency { UNKNOWN = 0; EUR = 1; }
		message Price { int64 cents = 1; Currency currency = 2; }
		repeated Tree nodes = 1;
		map<string,Price> prices = 2;
	}
	message Unrelated { message Price { string text = 1; } Price price = 1; }
	message Unused { int64 units = 1; }
	service Ledger {
		rpc Write(Tree) returns (Empty);
		rpc Health(Unrelated) returns (Empty);
		rpc Read(Empty) returns (stream Tree);
	}
	service Import { rpc Echo(Tree.Price) returns (Tree.Price); }
	`
	after := strings.NewReplacer("int64 cents", "sint64 cents", "EUR = 1;", "", "int64 units", "sint64 units").Replace(before)
	diff, err := grpcengine.New().Diff(before, after, domain.CompatBackward)
	if err != nil || diff.BreakingCount != 3 {
		t.Fatalf("unexpected diff: %+v %v", diff, err)
	}
	want := []string{"billing.v1.Import/Echo", "billing.v1.Ledger/Read", "billing.v1.Ledger/Write"}
	for _, ch := range diff.Changes {
		switch ch.Path {
		case "Tree.Price.cents", "Tree.Currency.EUR":
			if ch.Operation != "" || !slices.Equal(ch.AffectedOperations, want) {
				t.Errorf("incorrect shared type scope: %+v", ch)
			}
		case "Unused.units":
			if len(ch.AffectedOperations) != 0 {
				t.Errorf("unknown usage must fall back to the interface: %+v", ch)
			}
		default:
			t.Fatalf("unexpected change: %+v", ch)
		}
	}
}

func TestRemovedGRPCServiceAndTypesUseBaseline(t *testing.T) {
	const before = `syntax = "proto3";
	message Empty {}
	message Value { enum Kind { UNKNOWN = 0; } Kind kind = 1; }
	service Retired { rpc Save(Value) returns (Empty); }
	service Kept { rpc Ping(Empty) returns (Empty); }`
	const after = `syntax = "proto3";
	message Empty {}
	service Kept { rpc Ping(Empty) returns (Empty); }`
	diff, err := grpcengine.New().Diff(before, after, domain.CompatBackward)
	if err != nil || diff.BreakingCount != 3 {
		t.Fatalf("unexpected diff: %+v %v", diff, err)
	}
	for _, ch := range diff.Changes {
		if !slices.Equal(ch.AffectedOperations, []string{"Retired/Save"}) {
			t.Errorf("lost baseline reachability: %+v", ch)
		}
	}
}
