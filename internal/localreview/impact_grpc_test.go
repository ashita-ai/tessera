package localreview

import (
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestImpactAndPreflightGRPCProtoTypesAndPolyglotHandlers(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", `services:
  catalog:
    build: ./services/catalog
  pricing:
    build: ./services/pricing
  cart:
    build: ./services/cart
  shipping:
    build: ./services/shipping
  gateway:
    build: ./services/gateway
`)
	p.write("protos/shop.proto", `syntax = "proto3";
package shop.v1;

enum ProductStatus {
  PRODUCT_STATUS_UNSPECIFIED = 0;
  PRODUCT_STATUS_ACTIVE = 1;
}

message Money {
  string currency = 1;
  int64 units = 2;
}

message Product {
  string id = 1;
  ProductStatus status = 2;
  Money price = 3;
}

message GetProductRequest {
  string id = 1;
}

message GetQuoteRequest {
  string sku = 1;
}

message QuoteReply {
  Money total = 1;
}

message CartRequest {
  string user_id = 1;
}

message CartReply {
  int32 count = 1;
}

message ShipRequest {
  string order_id = 1;
}

message ShipReply {
  string tracking = 1;
}

service CatalogService {
  rpc GetProduct(GetProductRequest) returns (Product);
}

service PricingService {
  rpc GetQuote(GetQuoteRequest) returns (QuoteReply);
}

service CartService {
  rpc GetCart(CartRequest) returns (CartReply);
}

service ShippingService {
  rpc CreateShipment(ShipRequest) returns (ShipReply);
}
`)

	// Go gRPC server for CatalogService
	p.write("services/catalog/go.mod", "module example.test/catalog\ngo 1.24\n")
	p.write("services/catalog/server.go", `package catalog

import (
	"context"
	pb "example.test/gen/shop/v1"
	"google.golang.org/grpc"
)

type server struct {
	pb.UnimplementedCatalogServiceServer
}

func Register(s *grpc.Server) {
	pb.RegisterCatalogServiceServer(s, &server{})
}

func (s *server) GetProduct(ctx context.Context, req *pb.GetProductRequest) (*pb.Product, error) {
	name := req.Id
	return &pb.Product{Id: name}, nil
}
`)

	// Python gRPC server for PricingService
	p.write("services/pricing/requirements.txt", "grpcio\n")
	p.write("services/pricing/server.py", `import shop_pb2
import shop_pb2_grpc

class PricingHandler(shop_pb2_grpc.PricingServiceServicer):
    def GetQuote(self, request, context):
        total = shop_pb2.Money(currency="USD", units=50)
        return shop_pb2.QuoteReply(total=total)
`)

	// JS/TS gRPC server for CartService
	p.write("services/cart/package.json", `{"name":"cart","dependencies":{"@grpc/grpc-js":"^1.0.0"}}`)
	p.write("services/cart/server.ts", `import * as grpc from "@grpc/grpc-js";

export function bindCart(server: any, proto: any) {
  server.addService(proto.shop.v1.CartService.service, {
    getCart: async (call: any, callback: any) => {
      const uid = call.request.user_id;
      callback(null, { count: uid ? 1 : 0 });
    },
  });
}
`)

	// Java gRPC server for ShippingService
	p.write("services/shipping/pom.xml", `<project><modelVersion>4.0.0</modelVersion><artifactId>shipping</artifactId></project>`)
	p.write("services/shipping/src/main/java/com/acme/ShippingEndpoint.java", `package com.acme;

import io.grpc.stub.StreamObserver;

public class ShippingEndpoint extends ShippingServiceGrpc.ShippingServiceImplBase {
    @Override
    public void createShipment(ShipRequest req, StreamObserver<ShipReply> out) {
        out.onNext(ShipReply.getDefaultInstance());
        out.onCompleted();
    }
}
`)

	// Gateway caller invoking all four gRPC services
	p.write("services/gateway/package.json", `{"name":"gateway"}`)
	p.write("services/gateway/client.ts", `export function callAll(creds: any) {
  const catalog = new CatalogServiceClient("catalog:50051", creds);
  catalog.getProduct({ id: "1" });
  const pricing = new PricingServiceClient("pricing:50051", creds);
  pricing.getQuote({ sku: "abc" });
  const cart = new CartServiceClient("cart:50051", creds);
  cart.getCart({ user_id: "u1" });
  const shipping = new ShippingServiceClient("shipping:50051", creds);
  shipping.createShipment({ order_id: "o1" });
}
`)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cursor inside shared `message Money` (line 10) -> resolves BOTH GetProduct and GetQuote + their callers!
	rawMoney, err := project.Impact(t.Context(), "protos/shop.proto", 10, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	money := rawMoney.(ImpactReport)
	if money.Status != "located" || money.Total != 2 {
		t.Fatalf("Money message impact: status=%s total=%d results=%+v", money.Status, money.Total, money.Results)
	}
	ops := []string{money.Results[0].Operation, money.Results[1].Operation}
	slices.Sort(ops)
	if !slices.Equal(ops, []string{"shop.v1.CatalogService/GetProduct", "shop.v1.PricingService/GetQuote"}) {
		t.Fatalf("unexpected ops for Money: %v", ops)
	}
	for _, hit := range money.Results {
		if !slices.Contains(hit.MatchedBy, "contract_type") {
			t.Errorf("%s missing contract_type in %v", hit.Operation, hit.MatchedBy)
		}
		if len(hit.Specs) != 1 || hit.Specs[0].Definition == nil || hit.Specs[0].Definition.Start != 9 || hit.Specs[0].Definition.End != 12 {
			t.Errorf("%s expected Money range [9..12], got %+v", hit.Operation, hit.Specs)
		}
		if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "gateway" {
			t.Errorf("%s expected gateway caller, got %+v", hit.Operation, hit.Calls)
		}
	}

	// 2. Cursor inside `enum ProductStatus` (line 6) -> resolves ONLY GetProduct!
	rawEnum, err := project.Impact(t.Context(), "protos/shop.proto", 6, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	enumRep := rawEnum.(ImpactReport)
	if enumRep.Status != "located" || enumRep.Total != 1 || enumRep.Results[0].Operation != "shop.v1.CatalogService/GetProduct" {
		t.Fatalf("ProductStatus enum impact: %+v", enumRep)
	}
	if def := enumRep.Results[0].Specs[0].Definition; def == nil || def.Start != 4 || def.End != 7 {
		t.Fatalf("expected ProductStatus range [4..7], got %+v", def)
	}

	// 3. Cursor directly on RPC line (line 49) still uses RPC Definition [49..49] and "contract" (cache not mutated).
	rawRPC, err := project.Impact(t.Context(), "protos/shop.proto", 49, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	rpcRep := rawRPC.(ImpactReport)
	if rpcRep.Status != "located" || rpcRep.Total != 1 || !slices.Equal(rpcRep.Results[0].MatchedBy, []string{"contract"}) {
		t.Fatalf("RPC line impact: %+v", rpcRep)
	}
	if def := rpcRep.Results[0].Specs[0].Definition; def == nil || def.Start != 49 || def.End != 49 {
		t.Fatalf("expected RPC line range [49..49], got %+v", def)
	}

	// 4. Cursor inside each polyglot gRPC server handler body resolves to RPC, .proto, and gateway caller!
	handlerChecks := []struct {
		name string
		file string
		line int
		svc  string
		op   string
	}{
		{"go handler body", "services/catalog/server.go", 18, "catalog", "shop.v1.CatalogService/GetProduct"},
		{"go registration line", "services/catalog/server.go", 14, "catalog", "shop.v1.CatalogService/GetProduct"},
		{"python servicer body", "services/pricing/server.py", 6, "pricing", "shop.v1.PricingService/GetQuote"},
		{"js/ts addService body", "services/cart/server.ts", 6, "cart", "shop.v1.CartService/GetCart"},
		{"java ImplBase body", "services/shipping/src/main/java/com/acme/ShippingEndpoint.java", 8, "shipping", "shop.v1.ShippingService/CreateShipment"},
	}
	for _, tc := range handlerChecks {
		t.Run(tc.name, func(t *testing.T) {
			pre := runPreflight(t, project, mcp.PreflightRequest{File: tc.file, Line: tc.line})
			if pre.Status != "located" || pre.Impact == nil || pre.Impact.Total != 1 {
				t.Fatalf("preflight %s:%d: status=%s impact=%+v", tc.file, tc.line, pre.Status, pre.Impact)
			}
			hit := pre.Impact.Results[0]
			if hit.Service != tc.svc || hit.Operation != tc.op || hit.Contract != "matched" {
				t.Errorf("unexpected hit: %+v", hit)
			}
			if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "gateway" {
				t.Errorf("missing gateway caller: %+v", hit.Calls)
			}
			if len(hit.Specs) != 1 || hit.Specs[0].Path != "protos/shop.proto" {
				t.Errorf("missing proto spec: %+v", hit.Specs)
			}
		})
	}
}

func TestImpactJavaAndJSHTTPHandlerSpans(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", `services:
  ledger:
    build: ./services/ledger
  orders:
    build: ./services/orders
  web:
    build: ./services/web
`)
	p.write("services/ledger/pom.xml", `<project><modelVersion>4.0.0</modelVersion><artifactId>ledger</artifactId></project>`)
	p.write("services/ledger/src/main/java/com/acme/BalanceController.java", `package com.acme;

import org.springframework.web.bind.annotation.*;

@RestController
@RequestMapping("/api")
public class BalanceController {
    @GetMapping("/balances/{id}")
    public String getBalance(@PathVariable String id) {
        String prefix = "bal:";
        return prefix + id;
    }
}
`)
	p.write("services/orders/package.json", `{"name":"orders","dependencies":{"express":"^4.18.0"}}`)
	p.write("services/orders/server.ts", `import express from "express";
const app = express();

app.get("/orders", async (req, res) => {
  const list = [];
  res.json(list);
});
`)
	p.write("services/web/package.json", `{"name":"web"}`)
	p.write("services/web/client.ts", `export async function load() {
  await fetch("http://ledger/api/balances/1");
  await fetch("http://orders/orders");
}
`)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// Cursor inside Java method body (line 10, 2 lines below @GetMapping)
	rawJava, err := project.Impact(t.Context(), "services/ledger/src/main/java/com/acme/BalanceController.java", 10, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	javaRep := rawJava.(ImpactReport)
	if javaRep.Status != "located" || javaRep.Total != 1 || javaRep.Results[0].Operation != "GET /api/balances/{id}" {
		t.Fatalf("java body impact: %+v", javaRep)
	}
	if !slices.Contains(javaRep.Results[0].MatchedBy, "handler") || len(javaRep.Results[0].Calls) != 1 {
		t.Fatalf("expected handler match + web caller: %+v", javaRep.Results[0])
	}

	// Cursor inside Express handler body (line 5)
	rawJS, err := project.Impact(t.Context(), "services/orders/server.ts", 5, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	jsRep := rawJS.(ImpactReport)
	if jsRep.Status != "located" || jsRep.Total != 1 || jsRep.Results[0].Operation != "GET /orders" {
		t.Fatalf("js body impact: %+v", jsRep)
	}
	if !slices.Contains(jsRep.Results[0].MatchedBy, "handler") || len(jsRep.Results[0].Calls) != 1 {
		t.Fatalf("expected handler match + web caller: %+v", jsRep.Results[0])
	}
}

func TestInheritedJavaRegistrationImpact(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: receipts\n")
	p.write("src/main/java/api/Root.java", `package api;
public abstract class Root extends BaseRestHandler {
 public RestChannelConsumer prepareRequest(RestRequest req, Client c) {
   return perform(req,c);
 }
 protected abstract RestChannelConsumer perform(RestRequest req,Client c);
}`)
	const file = "src/main/java/api/Receipts.java"
	p.write(file, `package api;
class Receipts extends Root {
 public List<Route> routes() {
  return List.of(new Route(POST, "/receipts"));
 }
 public RestChannelConsumer perform(RestRequest req,Client c) {
  return accept(req);
 }
}`)
	p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	r := readContext(t, project, "POST /receipts", 5)
	if r.TotalMatches != 1 || r.Results[0].Handler != "perform" || r.Results[0].Registration != file+":4" {
		t.Fatal(r)
	}
	impact, err := project.impactAt(t.Context(), "", file, 7, 5, 0)
	if err != nil || impact.Total != 1 || !slices.Contains(impact.Results[0].MatchedBy, "handler") || impact.Results[0].Operation != "POST /receipts" {
		t.Fatal(impact, err)
	}
}

func TestJavaConstantImpactAndWatch(t *testing.T) {
	p := newRangeFixture(t)
	p.write("tessera.yaml", "service: books\n")
	const fields = "src/main/java/api/Paths.java"
	const file = "src/main/java/web/Books.java"
	p.write(fields, `package api;
public class Paths {
 public static final String ROOT = "/v2/";
}`)
	p.write(file, `package web;
import static api.Paths.ROOT;
public class Books extends BaseRestHandler {
 public List<Route> routes() {
  return List.of(new Route(GET, ROOT + "books"), new Route(GET, "/authors"));
 }
 public RestChannelConsumer prepareRequest(RestRequest req,Client c) {
  return accept(req);
 }
}`)
	base := p.save()
	p.write(fields, `package api;
public class Paths {
 public static final String ROOT = "/v3/";
}`)
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, base, head, true, true)
	if err != nil {
		t.Fatal(err)
	}
	hit, err := project.impactAt(t.Context(), head, fields, 3, 5, 0)
	if err != nil || hit.Total != 1 || hit.Results[0].Operation != "GET /v3/books" || !slices.Equal(hit.Results[0].MatchedBy, []string{"route_constant"}) {
		t.Fatal(hit, err)
	}
	reg := hit.Results[0].Registrations[0]
	if reg.Location != file+":5" || reg.Handler == nil || reg.Handler.Name != "prepareRequest" || !slices.Equal(reg.Constants, []string{fields + ":3"}) {
		t.Fatal(reg)
	}
	plan, err := project.Plan(t.Context(), mcp.RepairRequest{Freeze: true}, nil)
	if err != nil || plan.Gate != "fail" || plan.Total != 1 || plan.Tasks[0].OperationKey() != "GET /v2/books" || plan.Tasks[0].Rule != "REGISTRATION_MISSING" {
		t.Fatal(plan, err)
	}
	raw, err := project.Watch(t.Context(), mcp.WatchRequest{Service: "books", Operation: "GET /v2/books", ControlOperation: "GET /authors", ExpectedBase: base, ExpectedHead: head})
	if err != nil {
		t.Fatal(err)
	}
	watch := raw.(AgentWatchReport)
	if watch.Target.Signal != "missing_registration" || watch.Control == nil || watch.Control.Status != "unchanged" {
		t.Fatalf("watch %+v", watch)
	}
}
