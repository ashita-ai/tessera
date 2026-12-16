package discovery

import (
	"slices"
	"testing"
	"testing/fstest"
)

func TestJavaRestTemplateAndWebClientCalls(t *testing.T) {
	sig := newCodeSignals()
	analyzeJavaHTTP(sig, "src/main/java/com/example/LedgerClient.java", `package com.example;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.http.HttpMethod;
import org.springframework.web.client.RestTemplate;
import org.springframework.web.reactive.function.client.WebClient;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;

public class LedgerClient {
    private final RestTemplate restTemplate;
    private final WebClient balancesClient;
    private final WebClient inventoryClient;
    private final String ledgerUri;

    @Value("${BALANCES_API_ADDR}")
    private String balancesApiAddr;

    @Value("http://${ORDERS_API_ADDR:localhost:8080}/orders")
    private String ordersUri;

    public LedgerClient(RestTemplate restTemplate, @Value("${LEDGER_API_ADDR}") final String ledgerAddr) {
        this.restTemplate = restTemplate;
        this.ledgerUri = String.format("http://%s/transactions", ledgerAddr);
        this.balancesClient = WebClient.builder().baseUrl("http://" + balancesApiAddr + "/v1").build();
        this.inventoryClient = WebClient.create("https://inventory.internal/v2");
    }

    public void run(String accountId, String orderId) {
        restTemplate.exchange("http://" + balancesApiAddr + "/balances/" + accountId, HttpMethod.GET, null, String.class);
        restTemplate.getForObject(ordersUri + "/" + orderId, String.class);
        restTemplate.postForEntity(this.ledgerUri + "/entries", null, String.class);
        restTemplate.put(String.format("%s/items/%s", System.getenv("USERS_API_URL"), accountId), null);
        restTemplate.delete(System.getenv().getOrDefault("CATALOG_URL", "http://catalog") + "/books/" + orderId);
        restTemplate.patchForObject("https://billing.internal/invoices/{id}", null, String.class, orderId);

        balancesClient.get().uri("/balances/" + accountId).retrieve();
        balancesClient.post().uri("/balances/sync").retrieve();
        inventoryClient.delete().uri("/items/" + orderId).retrieve();
        inventoryClient.patch().uri("/items/stock").retrieve();

        HttpClient jdk = HttpClient.newHttpClient();
        HttpRequest.newBuilder()
            .uri(URI.create("https://audit.internal/events/" + orderId))
            .POST(HttpRequest.BodyPublishers.noBody())
            .build();
        HttpRequest.newBuilder(URI.create("https://audit.internal/health"))
            .GET()
            .build();
    }
}
`)
	want := []httpCall{
		{key: "GET /balances/{}", env: "BALANCES_API_ADDR", location: "src/main/java/com/example/LedgerClient.java:31"},
		{key: "GET /orders/{}", env: "ORDERS_API_ADDR", location: "src/main/java/com/example/LedgerClient.java:32"},
		{key: "POST /transactions/entries", env: "LEDGER_API_ADDR", location: "src/main/java/com/example/LedgerClient.java:33"},
		{key: "PUT /items/{}", env: "USERS_API_URL", location: "src/main/java/com/example/LedgerClient.java:34"},
		{key: "DELETE /books/{}", env: "CATALOG_URL", location: "src/main/java/com/example/LedgerClient.java:35"},
		{key: "PATCH /invoices/{id}", host: "billing.internal", location: "src/main/java/com/example/LedgerClient.java:36"},
		{key: "GET /v1/balances/{}", env: "BALANCES_API_ADDR", location: "src/main/java/com/example/LedgerClient.java:38"},
		{key: "POST /v1/balances/sync", env: "BALANCES_API_ADDR", location: "src/main/java/com/example/LedgerClient.java:39"},
		{key: "DELETE /v2/items/{}", host: "inventory.internal", location: "src/main/java/com/example/LedgerClient.java:40"},
		{key: "PATCH /v2/items/stock", host: "inventory.internal", location: "src/main/java/com/example/LedgerClient.java:41"},
		{key: "POST /events/{}", host: "audit.internal", location: "src/main/java/com/example/LedgerClient.java:46"},
		{key: "GET /health", host: "audit.internal", location: "src/main/java/com/example/LedgerClient.java:49"},
	}
	if !slices.Equal(sig.calls, want) {
		t.Fatalf("got calls:\n%+v\nwant:\n%+v", sig.calls, want)
	}
}

func TestJavaHTTPNoGuessing(t *testing.T) {
	sig := newCodeSignals()
	// Comments, text blocks, string literals, non-client receivers, dynamic URLs/methods,
	// relative paths without baseUrl, SpEL @Value, and overwritten variables must all fail closed.
	analyzeJavaHTTP(sig, "src/main/java/com/example/Safe.java", `package com.example;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.http.HttpMethod;
import org.springframework.web.client.RestTemplate;
import org.springframework.web.reactive.function.client.WebClient;

class Safe {
    private RestTemplate restTemplate;
    private WebClient bareClient;
    @Value("#{settings.base}")
    private String spelUrl;

    void check(Map<String, String> map, Other other, String dynamicUrl, HttpMethod dynamicMethod) {
        // restTemplate.getForObject("https://comment.internal/items", String.class);
        /* bareClient.post().uri("https://block.internal/items"); */
        String sample = "restTemplate.delete(\"https://literal.internal/items\")";
        String doc = """
            restTemplate.getForObject("https://textblock.internal/items", String.class);
            """;
        map.put("https://map.internal/items", "v");
        other.getForObject("https://other.internal/items", String.class);
        restTemplate.getForObject(dynamicUrl, String.class);
        restTemplate.exchange("https://shop.internal/items", dynamicMethod, null, String.class);
        restTemplate.getForObject("/relative/only", String.class);
        restTemplate.getForObject(spelUrl + "/items", String.class);
        bareClient.get().uri("/relative/no-base").retrieve();
        bareClient.get().uri(b -> b.path("/lambda").build()).retrieve();

        String u = "https://shop.internal/first";
        u = compute();
        restTemplate.getForObject(u, String.class);
    }
}
`)
	if len(sig.calls) != 0 {
		t.Fatalf("unexpected speculative Java HTTP calls: %+v", sig.calls)
	}

	// Test files must be skipped.
	for _, testFile := range []string{
		"src/test/java/com/example/LedgerClient.java",
		"src/main/java/com/example/LedgerClientTest.java",
	} {
		s := newCodeSignals()
		analyzeJavaHTTP(s, testFile, `class T {
			RestTemplate rt = new RestTemplate();
			void f() { rt.getForObject("https://shop.internal/items", String.class); }
		}`)
		if len(s.calls) != 0 {
			t.Fatalf("test file %s emitted calls: %+v", testFile, s.calls)
		}
	}
}

func TestJavaHTTPAutoDetectEndToEndAndOutboundCalls(t *testing.T) {
	tree := fstest.MapFS{
		"services/balances/pom.xml": {Data: []byte("<project/>")},
		"services/balances/src/main/java/com/example/BalancesController.java": {Data: []byte(`package com.example;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.bind.annotation.GetMapping;
@RestController
public class BalancesController {
    @GetMapping("/balances/{accountId}")
    public String getBalance() { return "0"; }
}
`)},
		"services/ledger/pom.xml": {Data: []byte("<project/>")},
		"services/ledger/src/main/java/com/example/BalanceReader.java": {Data: []byte(`package com.example;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.web.client.RestTemplate;
public class BalanceReader {
    private final RestTemplate restTemplate = new RestTemplate();
    @Value("${BALANCES_API_ADDR}")
    private String balancesApiAddr;
    public String fetch(String accountId) {
        return restTemplate.getForObject("http://" + balancesApiAddr + "/balances/" + accountId, String.class);
    }
}
`)},
	}
	res, err := AutoDetectFS(t.TempDir(), tree, AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	foundDep := false
	for _, d := range res.Dependencies {
		if d.Consumer == "ledger" && d.Producer == "balances" && d.OperationKey == "GET /balances/{accountId}" && d.Source == "code:http" {
			foundDep = true
			break
		}
	}
	if !foundDep {
		t.Fatalf("expected ledger -> balances GET /balances/{accountId} code:http dep, got: %+v", res.Dependencies)
	}
	foundOutbound := false
	for _, oc := range res.OutboundCalls {
		if oc.Consumer == "ledger" && oc.Protocol == "http" && oc.OperationKey == "GET /balances/{}" && oc.TargetEnv == "BALANCES_API_ADDR" {
			foundOutbound = true
			break
		}
	}
	if !foundOutbound {
		t.Fatalf("expected ledger outbound call persisted for cross-repo relinking, got: %+v", res.OutboundCalls)
	}
}
