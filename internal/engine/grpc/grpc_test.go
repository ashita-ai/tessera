package grpcengine_test

import (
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
