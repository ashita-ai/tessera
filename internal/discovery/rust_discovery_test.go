package discovery_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestRustCargoWorkspaceGroupingAndProtoOwnership(t *testing.T) {
	root := t.TempDir()

	// Root Cargo.toml with [package] + [workspace] + src/main.rs,
	// pure library crates that must stay grouped under parent service,
	// one dedicated binary/web crate, and a JS helper tool under tools/.
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), `[package]
name = "core-engine"
version = "0.1.0"

[workspace]
members = ["crates/*"]
`)
	mustWriteFile(t, filepath.Join(root, "src/main.rs"), "fn main() {}\n")
	mustWriteFile(t, filepath.Join(root, "crates/common-types/Cargo.toml"), "[package]\nname = \"common-types\"\nversion = \"0.1.0\"\n")
	mustWriteFile(t, filepath.Join(root, "crates/common-types/src/lib.rs"), "pub struct Item { pub id: String }\n")
	mustWriteFile(t, filepath.Join(root, "crates/storage-lib/Cargo.toml"), "[package]\nname = \"storage-lib\"\nversion = \"0.1.0\"\n")
	mustWriteFile(t, filepath.Join(root, "crates/storage-lib/src/lib.rs"), `use actix_web::{get, HttpResponse};

#[get("/internal/storage-status")]
pub async fn storage_status() -> HttpResponse { HttpResponse::Ok().finish() }
`)
	mustWriteFile(t, filepath.Join(root, "crates/gateway/Cargo.toml"), `[package]
name = "edge-gateway"
version = "0.1.0"

[dependencies]
axum = "0.7"
`)
	mustWriteFile(t, filepath.Join(root, "crates/gateway/src/lib.rs"), `use axum::{routing::get, Router};

pub fn router() -> Router {
    Router::new().route("/v1/ping", get(ping))
}
async fn ping() {}
`)
	mustWriteFile(t, filepath.Join(root, "proto/engine.proto"), `syntax = "proto3";
package engine.v1;
service CoreEngineService {
  rpc Check (CheckReq) returns (CheckResp);
}
message CheckReq { string id = 1; }
message CheckResp { bool ok = 1; }
`)
	mustWriteFile(t, filepath.Join(root, "tools/dev-helper/package.json"), `{"name":"dev-helper","scripts":{"start":"node run.js"}}`)
	mustWriteFile(t, filepath.Join(root, "tools/dev-helper/run.js"), "console.log('helper');\n")

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	var svcNames []string
	langByName := map[string]string{}
	for _, s := range res.Services {
		if s.Kind == domain.NodeService {
			svcNames = append(svcNames, s.Name)
			langByName[s.Name] = s.Language
		}
	}
	wantSvcs := []string{"core-engine", "edge-gateway"}
	if !slices.Equal(svcNames, wantSvcs) {
		t.Fatalf("services = %v, want %v (pure library crates must not become separate services)", svcNames, wantSvcs)
	}
	if langByName["core-engine"] != "rust" || langByName["edge-gateway"] != "rust" {
		t.Fatalf("expected rust language for both services, got %+v", langByName)
	}

	// Pure library crate routes stay grouped under parent service core-engine.
	if got := res.RouteLocations["core-engine"]["GET /internal/storage-status"]; got == "" {
		t.Fatalf("expected pure-lib workspace crate route grouped under core-engine, got %+v", res.RouteLocations)
	}
	if got := res.RouteLocations["edge-gateway"]["GET /v1/ping"]; got == "" {
		t.Fatalf("expected axum dep crate route on edge-gateway, got %+v", res.RouteLocations)
	}

	// Proto spec must be owned by core-engine, never a JS helper tool!
	protoOwner := ""
	for _, sp := range res.Specs {
		if sp.Protocol == domain.ProtocolGRPC {
			protoOwner = sp.ServiceName
		}
	}
	if protoOwner != "core-engine" {
		t.Fatalf("expected proto owner core-engine, got %q (specs: %+v)", protoOwner, res.Specs)
	}
}

func TestRustActixWebAxumRoutesAndNormalization(t *testing.T) {
	root := t.TempDir()

	// Service 1: actix-web with attribute macros, .route(web::...), and web::scope prefix composition
	mustWriteFile(t, filepath.Join(root, "services/quotes/Cargo.toml"), `[package]
name = "quotes"
version = "0.1.0"

[dependencies]
actix-web = "4"
`)
	mustWriteFile(t, filepath.Join(root, "services/quotes/src/main.rs"), `use actix_web::{get, post, web, App, HttpResponse};

#[get("/health")]
async fn health() -> HttpResponse {
    HttpResponse::Ok().finish()
}

#[get("/rates/{currency}")]
async fn get_rate() -> HttpResponse {
    HttpResponse::Ok().finish()
}

#[post("/calculate")]
async fn calculate() -> HttpResponse {
    HttpResponse::Ok().finish()
}

fn configure(cfg: &mut web::ServiceConfig) {
    cfg.service(health)
       .service(
           web::scope("/api/v1")
               .service(get_rate)
               .service(calculate)
               .route("/quotes/{id}", web::delete().to(delete_quote))
       )
       .route("/getquote", web::post().to(get_quote));
}

fn main() {}
`)

	// Service 2: axum with multi-line .route() and .nest() + :param normalization
	mustWriteFile(t, filepath.Join(root, "services/catalog/Cargo.toml"), `[package]
name = "catalog"
version = "0.1.0"

[dependencies]
axum = "0.7"
`)
	mustWriteFile(t, filepath.Join(root, "services/catalog/src/main.rs"), `use axum::{
    routing::{get, post},
    Router,
};

fn products_router() -> Router {
    Router::new()
        .route(
            "/products/:id",
            get(get_product)
                .post(update_product)
                .put(replace_product)
                .delete(delete_product),
        )
        .route("/products", get(list_products).post(create_product))
}

fn app() -> Router {
    Router::new()
        .nest("/v1", products_router())
        .route("/ready", get(ready))
}

fn main() {}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	wantQuotes := []string{
		"DELETE /api/v1/quotes/{id}",
		"GET /api/v1/rates/{currency}",
		"GET /health",
		"POST /api/v1/calculate",
		"POST /getquote",
	}
	var gotQuotes []string
	for k := range res.RouteLocations["quotes"] {
		gotQuotes = append(gotQuotes, k)
	}
	slices.Sort(gotQuotes)
	if !slices.Equal(gotQuotes, wantQuotes) {
		t.Fatalf("quotes routes = %v, want %v", gotQuotes, wantQuotes)
	}

	wantCatalog := []string{
		"DELETE /v1/products/{id}",
		"GET /ready",
		"GET /v1/products",
		"GET /v1/products/{id}",
		"POST /v1/products",
		"POST /v1/products/{id}",
		"PUT /v1/products/{id}",
	}
	var gotCatalog []string
	for k := range res.RouteLocations["catalog"] {
		gotCatalog = append(gotCatalog, k)
	}
	slices.Sort(gotCatalog)
	if !slices.Equal(gotCatalog, wantCatalog) {
		t.Fatalf("catalog routes = %v, want %v", gotCatalog, wantCatalog)
	}
}

func TestRustTonicGRPCServerClientAndReqwestAWCClientsNoFalsePositives(t *testing.T) {
	root := t.TempDir()

	// Proto shared across repo
	mustWriteFile(t, filepath.Join(root, "proto/pricing.proto"), `syntax = "proto3";
package pricing.v1;

service PricingService {
  rpc GetPrice (PriceRequest) returns (PriceResponse);
  rpc ListDiscounts (DiscountRequest) returns (DiscountResponse);
}

message PriceRequest { string sku = 1; }
message PriceResponse { int64 cents = 1; }
message DiscountRequest {}
message DiscountResponse {}
`)

	// Rust Tonic gRPC server (pricing)
	mustWriteFile(t, filepath.Join(root, "services/pricing/Cargo.toml"), `[package]
name = "pricing"
version = "0.1.0"

[dependencies]
tonic = "0.12"
`)
	mustWriteFile(t, filepath.Join(root, "services/pricing/src/main.rs"), `use tonic::{transport::Server, Request, Response, Status};
use pb::pricing_service_server::{PricingService, PricingServiceServer};

pub struct MyPricing;

#[tonic::async_trait]
impl PricingService for MyPricing {
    async fn get_price(&self, _req: Request<PriceRequest>) -> Result<Response<PriceResponse>, Status> {
        todo!()
    }
    async fn list_discounts(&self, _req: Request<DiscountRequest>) -> Result<Response<DiscountResponse>, Status> {
        todo!()
    }
}

#[tokio::main]
async fn main() {
    let _ = Server::builder()
        .add_service(PricingServiceServer::new(MyPricing));
}
`)

	// Rust actix-web server (quote)
	mustWriteFile(t, filepath.Join(root, "services/quote/Cargo.toml"), `[package]
name = "quote"
version = "0.1.0"

[dependencies]
actix-web = "4"
`)
	mustWriteFile(t, filepath.Join(root, "services/quote/src/main.rs"), `use actix_web::{post, HttpResponse};

#[post("/getquote")]
async fn get_quote() -> HttpResponse { HttpResponse::Ok().finish() }

fn main() {}
`)

	// Rust caller (shipping): calls pricing via tonic gRPC, calls quote via reqwest + env::var + format!,
	// calls quote via awc, AND uses HashMap.get() + Vec.get() which MUST NOT false-match!
	mustWriteFile(t, filepath.Join(root, "services/shipping/Cargo.toml"), `[package]
name = "shipping"
version = "0.1.0"

[dependencies]
reqwest = "0.12"
awc = "3"
tonic = "0.12"
`)
	mustWriteFile(t, filepath.Join(root, "services/shipping/src/main.rs"), `use std::collections::HashMap;
use std::env;
use reqwest::Client;
use pb::pricing_service_client::PricingServiceClient;

async fn fetch_all(map: &HashMap<String, String>, items: &[String]) {
    // Must NEVER false-match as HTTP calls!
    let _ = map.get("http://quote/getquote");
    let _ = map.get("/getquote");
    let _ = items.get(0);

    // Tonic gRPC call
    let mut grpc_client = PricingServiceClient::connect("http://pricing:50051").await.unwrap();
    let _ = grpc_client.get_price(PriceRequest { sku: "abc".into() }).await;

    // Reqwest HTTP call via env::var + format!
    let quote_addr = env::var("QUOTE_ADDR").unwrap_or_else(|_| "quote:8090".to_string());
    let url = format!("http://{}/getquote", quote_addr);
    let http = Client::new();
    let _ = http.post(&url).send().await;

    // awc HTTP call
    let awc_client = awc::Client::default();
    let _ = awc_client.post("http://quote/getquote").send().await;
}

fn main() {}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify tonic gRPC server registrations in RouteLocations (including snake_case -> PascalCase RPC).
	if got := res.RouteLocations["pricing"]["pricing.v1.PricingService/GetPrice"]; got != "services/pricing/src/main.rs:8" {
		t.Fatalf("expected tonic RPC registration services/pricing/src/main.rs:8, got %+v", res.RouteLocations["pricing"])
	}
	if got := res.RouteLocations["pricing"]["GRPC PricingService"]; got == "" {
		t.Fatalf("expected GRPC PricingService registration, got %+v", res.RouteLocations["pricing"])
	}

	// 2. Verify tonic gRPC client call matched pricing.v1.PricingService/GetPrice AND persisted to OutboundCalls.
	var foundGRPC, foundHTTP bool
	for _, d := range res.Dependencies {
		if d.Consumer == "shipping" && d.Producer == "pricing" && d.Source == "code:grpc" && d.OperationKey == "pricing.v1.PricingService/GetPrice" {
			foundGRPC = true
		}
		if d.Consumer == "shipping" && d.Producer == "quote" && d.Source == "code:http" && d.OperationKey == "POST /getquote" {
			foundHTTP = true
		}
	}
	if !foundGRPC {
		t.Fatalf("expected shipping -> pricing code:grpc pricing.v1.PricingService/GetPrice, got %+v", res.Dependencies)
	}
	if !foundHTTP {
		t.Fatalf("expected shipping -> quote code:http POST /getquote, got %+v", res.Dependencies)
	}

	hasOutboundGRPC := false
	for _, oc := range res.OutboundCalls {
		if oc.Consumer == "shipping" && oc.Protocol == "grpc" && oc.OperationKey == "PricingService/GetPrice" {
			hasOutboundGRPC = true
		}
		// Ensure HashMap.get("http://quote/getquote") on lines 8-10 NEVER leaked into OutboundCalls!
		if oc.CallSite == "services/shipping/src/main.rs:8" || oc.CallSite == "services/shipping/src/main.rs:9" || oc.CallSite == "services/shipping/src/main.rs:10" {
			t.Fatalf("HashMap/Vec .get() false-matched as outbound call: %+v", oc)
		}
	}
	if !hasOutboundGRPC {
		t.Fatalf("expected gRPC OutboundCall for PricingService/GetPrice, got %+v", res.OutboundCalls)
	}

	// 3. Verify env::var("QUOTE_ADDR") extracted into runtime_needs.env_vars.
	var shippingSvc *domain.DiscoveredService
	for i := range res.Services {
		if res.Services[i].Name == "shipping" {
			shippingSvc = &res.Services[i]
		}
	}
	if shippingSvc == nil || shippingSvc.RuntimeNeeds == nil || !slices.Contains(shippingSvc.RuntimeNeeds.EnvVars, "QUOTE_ADDR") {
		t.Fatalf("expected QUOTE_ADDR in shipping runtime_needs.env_vars, got %+v", shippingSvc)
	}

	// 4. Verify BOTH reqwest (line 20) and awc (line 24) calls appear in SourceCalls(), and HashMap.get (line 8) does NOT!
	var quoteSites []string
	for _, sc := range res.SourceCalls() {
		if sc.Consumer == "shipping" && sc.Producer == "quote" && sc.OperationKey == "POST /getquote" {
			quoteSites = append(quoteSites, sc.Evidence)
		}
		if sc.Evidence == "services/shipping/src/main.rs:8" || sc.Evidence == "services/shipping/src/main.rs:9" {
			t.Fatalf("HashMap.get false-matched in SourceCalls(): %+v", sc)
		}
	}
	wantSites := []string{"services/shipping/src/main.rs:20", "services/shipping/src/main.rs:24"}
	if !slices.Equal(quoteSites, wantSites) {
		t.Fatalf("expected reqwest+awc quote call sites %v, got %v", wantSites, quoteSites)
	}
}
