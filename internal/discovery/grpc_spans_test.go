package discovery

import (
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestGRPCRouteSpansPolyglot(t *testing.T) {
	const catalogProto = `syntax = "proto3";
package shop.v1;
message ProductRequest { string id = 1; }
message ProductReply { string name = 1; }
service CatalogService {
  rpc GetProduct(ProductRequest) returns (ProductReply);
  rpc ListProducts(ProductRequest) returns (ProductReply);
}
`
	const pricingProto = `syntax = "proto3";
package shop.v1;
message QuoteRequest { string sku = 1; }
message QuoteReply { int64 cents = 1; }
service PricingService {
  rpc GetQuote(QuoteRequest) returns (QuoteReply);
}
`
	const cartProto = `syntax = "proto3";
package shop.v1;
message CartRequest { string user_id = 1; }
message CartReply { int32 count = 1; }
service CartService {
  rpc GetCart(CartRequest) returns (CartReply);
  rpc ClearCart(CartRequest) returns (CartReply);
}
`
	const shippingProto = `syntax = "proto3";
package shop.v1;
message ShipRequest { string order_id = 1; }
message ShipReply { string tracking = 1; }
service ShippingService {
  rpc CreateShipment(ShipRequest) returns (ShipReply);
}
`

	// Go server: RegisterCatalogServiceServer + Unimplemented embedding
	const goServer = `package catalog

import (
	"context"
	pb "example.test/gen/shop/v1"
	"google.golang.org/grpc"
)

type server struct {
	pb.UnimplementedCatalogServiceServer
}

func Register(s *grpc.Server) {
	impl := &server{}
	pb.RegisterCatalogServiceServer(s, impl)
}

func (s *server) GetProduct(ctx context.Context, req *pb.ProductRequest) (*pb.ProductReply, error) {
	return &pb.ProductReply{Name: req.Id}, nil
}

func (s *server) ListProducts(ctx context.Context, req *pb.ProductRequest) (*pb.ProductReply, error) {
	return &pb.ProductReply{}, nil
}

func (s *server) helperMethod() {}
`

	// Python server: Servicer subclass + decorator
	const pyServer = `import pricing_pb2
import pricing_pb2_grpc

class PricingHandler(pricing_pb2_grpc.PricingServiceServicer):
    @trace
    def GetQuote(self, request, context):
        cents = 100
        return pricing_pb2.QuoteReply(cents=cents)

    def _internal(self):
        return None

def serve(server):
    pricing_pb2_grpc.add_PricingServiceServicer_to_server(PricingHandler(), server)
`

	// JS/TS server: addService with inline arrow AND same-file referenced function
	const jsServer = `import * as grpc from "@grpc/grpc-js";

function handleClearCart(call, callback) {
  callback(null, { count: 0 });
}

export function registerCart(server, proto) {
  server.addService(proto.shop.v1.CartService.service, {
    getCart: async (call, callback) => {
      const userId = call.request.user_id;
      callback(null, { count: userId ? 1 : 0 });
    },
    clearCart: handleClearCart,
  });
}
`

	// Java server: extends ShippingServiceGrpc.ShippingServiceImplBase
	const javaServer = `package com.acme.shipping;

import io.grpc.stub.StreamObserver;

public class ShippingEndpoint extends ShippingServiceGrpc.ShippingServiceImplBase {
    @Override
    public void createShipment(ShipRequest req, StreamObserver<ShipReply> out) {
        out.onNext(ShipReply.getDefaultInstance());
        out.onCompleted();
    }

    private void helper() {}
}
`

	// Unrelated service without a proto spec must never be scanned/matched.
	const unrelatedGo = `package frontend
type server struct{}
func (s *server) GetProduct() {}
`

	tree := fstest.MapFS{
		"services/catalog/server.go":                                    {Data: []byte(goServer)},
		"services/pricing/server.py":                                    {Data: []byte(pyServer)},
		"services/cart/server.ts":                                       {Data: []byte(jsServer)},
		"services/shipping/src/main/java/com/acme/ShippingEndpoint.java": {Data: []byte(javaServer)},
		"services/frontend/main.go":                                     {Data: []byte(unrelatedGo)},
	}

	specs := []AutoDetectSpec{
		{ServiceName: "catalog", Protocol: domain.ProtocolGRPC, RelPath: "proto/catalog.proto", Content: catalogProto},
		{ServiceName: "pricing", Protocol: domain.ProtocolGRPC, RelPath: "proto/pricing.proto", Content: pricingProto},
		{ServiceName: "cart", Protocol: domain.ProtocolGRPC, RelPath: "proto/cart.proto", Content: cartProto},
		{ServiceName: "shipping", Protocol: domain.ProtocolGRPC, RelPath: "proto/shipping.proto", Content: shippingProto},
	}
	services := []domain.DiscoveredService{
		{Name: "catalog", Kind: domain.NodeService, RootPath: "services/catalog"},
		{Name: "pricing", Kind: domain.NodeService, RootPath: "services/pricing"},
		{Name: "cart", Kind: domain.NodeService, RootPath: "services/cart"},
		{Name: "shipping", Kind: domain.NodeService, RootPath: "services/shipping"},
		{Name: "frontend", Kind: domain.NodeService, RootPath: "services/frontend"},
	}

	got := GRPCRouteSpans(tree, specs, services)

	assertOne := func(svc, op string, want GRPCHandlerSpan) {
		t.Helper()
		list := got[GRPCOperationKey{Service: svc, Operation: op}]
		if len(list) != 1 || list[0] != want {
			t.Errorf("%s %s: got %+v, want [%+v]", svc, op, list, want)
		}
	}

	assertOne("catalog", "shop.v1.CatalogService/GetProduct", GRPCHandlerSpan{
		Location: "services/catalog/server.go:15",
		Handler:  HandlerSpan{File: "services/catalog/server.go", Name: "server.GetProduct", Start: 18, End: 20},
	})
	assertOne("catalog", "shop.v1.CatalogService/ListProducts", GRPCHandlerSpan{
		Location: "services/catalog/server.go:15",
		Handler:  HandlerSpan{File: "services/catalog/server.go", Name: "server.ListProducts", Start: 22, End: 24},
	})
	assertOne("pricing", "shop.v1.PricingService/GetQuote", GRPCHandlerSpan{
		Location: "services/pricing/server.py:14",
		Handler:  HandlerSpan{File: "services/pricing/server.py", Name: "PricingHandler.GetQuote", Start: 5, End: 8},
	})
	assertOne("cart", "shop.v1.CartService/GetCart", GRPCHandlerSpan{
		Location: "services/cart/server.ts:9",
		Handler:  HandlerSpan{File: "services/cart/server.ts", Name: "getCart", Start: 9, End: 12},
	})
	assertOne("cart", "shop.v1.CartService/ClearCart", GRPCHandlerSpan{
		Location: "services/cart/server.ts:13",
		Handler:  HandlerSpan{File: "services/cart/server.ts", Name: "handleClearCart", Start: 3, End: 5},
	})
	assertOne("shipping", "shop.v1.ShippingService/CreateShipment", GRPCHandlerSpan{
		Location: "services/shipping/src/main/java/com/acme/ShippingEndpoint.java:7",
		Handler:  HandlerSpan{File: "services/shipping/src/main/java/com/acme/ShippingEndpoint.java", Name: "ShippingEndpoint.createShipment", Start: 6, End: 10},
	})
	if len(got) != 6 {
		t.Fatalf("expected 6 gRPC operation entries, got %d: %+v", len(got), got)
	}
}

func TestGRPCRouteSpansAdditionalForms(t *testing.T) {
	const protoSrc = `syntax = "proto3";
package acme.v1;
message Req { string id = 1; }
message Resp { string id = 1; }
service OrderService {
  rpc GetOrder(Req) returns (Resp);
  rpc CancelOrder(Req) returns (Resp);
}
`
	// Go: one package embeds UnimplementedOrderServiceServer without Register call,
	// another registers via constructor return type without embedding.
	const goEmbedOnly = `package handler
import "context"
type orderHandler struct {
	UnimplementedOrderServiceServer
}
func (h *orderHandler) GetOrder(ctx context.Context, req *Req) (*Resp, error) {
	return &Resp{Id: req.Id}, nil
}
`
	const goCtorReg = `package app
import "context"
type svcImpl struct{}
func newSvcImpl() *svcImpl { return &svcImpl{} }
func (s *svcImpl) CancelOrder(ctx context.Context, req *Req) (*Resp, error) {
	return &Resp{Id: req.Id}, nil
}
func wire(s any) {
	RegisterOrderServiceServer(s, newSvcImpl())
}
`
	// JS: const impl = { getOrder(call, cb) {...}, cancelOrder }
	const jsConstImpl = `function cancelOrder(call, cb) {
  cb(null, {});
}
const impl = {
  async getOrder(call, cb) {
    cb(null, { id: call.request.id });
  },
  cancelOrder,
};
server.addService(OrderServiceService, impl);
`
	tree := fstest.MapFS{
		"go-svc/handler/order.go": {Data: []byte(goEmbedOnly)},
		"go-svc/app/wire.go":      {Data: []byte(goCtorReg)},
		"js-svc/server.js":        {Data: []byte(jsConstImpl)},
	}
	specs := []AutoDetectSpec{
		{ServiceName: "go-svc", Protocol: domain.ProtocolGRPC, RelPath: "order.proto", Content: protoSrc},
		{ServiceName: "js-svc", Protocol: domain.ProtocolGRPC, RelPath: "order.proto", Content: protoSrc},
	}
	services := []domain.DiscoveredService{
		{Name: "go-svc", Kind: domain.NodeService, RootPath: "go-svc"},
		{Name: "js-svc", Kind: domain.NodeService, RootPath: "js-svc"},
	}
	got := GRPCRouteSpans(tree, specs, services)
	if list := got[GRPCOperationKey{"go-svc", "acme.v1.OrderService/GetOrder"}]; len(list) != 1 || list[0].Location != "go-svc/handler/order.go:6" || list[0].Handler.Start != 6 || list[0].Handler.End != 8 {
		t.Errorf("go embed-only GetOrder: %+v", list)
	}
	if list := got[GRPCOperationKey{"go-svc", "acme.v1.OrderService/CancelOrder"}]; len(list) != 1 || list[0].Location != "go-svc/app/wire.go:9" || list[0].Handler.Start != 5 || list[0].Handler.End != 7 {
		t.Errorf("go ctor CancelOrder: %+v", list)
	}
	if list := got[GRPCOperationKey{"js-svc", "acme.v1.OrderService/GetOrder"}]; len(list) != 1 || list[0].Handler.Start != 5 || list[0].Handler.End != 7 {
		t.Errorf("js shorthand method GetOrder: %+v", list)
	}
	if list := got[GRPCOperationKey{"js-svc", "acme.v1.OrderService/CancelOrder"}]; len(list) != 1 || list[0].Location != "js-svc/server.js:8" || list[0].Handler.Start != 1 || list[0].Handler.End != 3 {
		t.Errorf("js shorthand prop CancelOrder: %+v", list)
	}
}
