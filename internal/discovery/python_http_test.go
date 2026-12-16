package discovery

import (
	"slices"
	"testing"
)

func TestPythonClientCalls(t *testing.T) {
	s := newCodeSignals()
	analyzePythonHTTP(s, "src/shop.py", `import requests, httpx as api
from requests import put as save
def factory():
    app = Flask(__name__)
    def handler(account):
        url = "{}/{}".format(app.config["USERS"], account)
        requests.post(url=url, timeout=5)
        api.get(f'{app.config["USERS"]}/{account // 2}')
        save("https://catalog/items/{}?token={}".format(account, token))
        requests.delete(os.environ["BASE"] + "/sessions")
    app.config["USERS"] = 'http://{}/users'.format(
        os.environ.get("USERS_ADDR"))
    return app
api.patch(
    "http://client:8080/settings?x=y#z",
    json=payload
)
`)
	want := []httpCall{
		{key: "POST /users/{}", env: "USERS_ADDR", location: "src/shop.py:7"},
		{key: "GET /users/{}", env: "USERS_ADDR", location: "src/shop.py:8"},
		{key: "PUT /items/{}", host: "catalog", location: "src/shop.py:9"},
		{key: "DELETE /sessions", env: "BASE", location: "src/shop.py:10"},
		{key: "PATCH /settings", host: "client", location: "src/shop.py:14"},
	}
	if !slices.Equal(s.calls, want) {
		t.Fatalf("got %+v, want %+v", s.calls, want)
	}
}

func TestPythonClientDoesNotGuess(t *testing.T) {
	for _, src := range []string{
		`requests.get("https://shop/items")`,
		`import requests.utils
requests.get("https://shop/items")`,
		`from requests.tools import get
get("https://shop/items")`,
		`import httpx as api
from other import api
api.get("https://shop/items")`,
		`import requests
requests = local()
requests.get("https://shop/items")`,
		`import requests
def run(requests):
    requests.post("https://shop/items")`,
		`import httpx
app.config["BASE"] = "https://shop/items"
def run(app):
    httpx.get(app.config["BASE"])`,
		`import requests
# requests.post("https://shop/items")
"""requests.get("https://shop/items")"""
foo.requests.get("https://shop/items")
requests.get("/items")
requests.get("https://private:secret@shop/items")
requests.get("https://{}/items".format(other()))
requests.get(f"https://{host}/items")
requests.get(os.getenv("BASE") + suffix)
requests.get("https://shop/items".format())
requests.get("https://shop/" + value)
requests.get(build(url="https://shop/items"))
requests.GET("https://shop/items")
requests.request("GET", "https://shop/items")`,
		`import requests
a = b
b = a
requests.get(a)
base = "https://shop"
base = "https://elsewhere"
requests.get(base + "/items")`,
		`import requests
base = "https://shop"
requests.get(f"{base // 2}/items")`,
	} {
		s := newCodeSignals()
		analyzePythonHTTP(s, "app.py", src)
		if len(s.calls) != 0 {
			t.Errorf("unexpected call %+v for %q", s.calls, src)
		}
	}
}
