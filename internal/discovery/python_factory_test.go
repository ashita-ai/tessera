package discovery

import (
	"maps"
	"strings"
	"testing"
)

func TestPythonFlaskFactory(t *testing.T) {
	got := scanPythonRoutes(t, map[string]string{
		"main.py": `from flask import Flask, request
def create_app():
    """Build the service."""
    server = Flask(__name__)
    @server.route(
        "/orders/<int:order>",
        methods=["GET", "PATCH"],
    )
    def read():
        return request.method
    if debugging():
        @server.get("/internal")
        def debug(): pass
    return server
if __name__ == "__main__":
    INSTANCE = create_app()
    INSTANCE.run(port=8000)`,
		"jobs.py": `import flask as web
def make_app():
    api = web.Flask(__name__)
    @api.post("/jobs")
    def add(): pass
    return api
application = make_app()`,
		"site.py": `from flask import Flask as Application
def create_app():
    app = Application(__name__)
    @app.get("/profile")
    def profile(): pass
    return app
if __name__ == '__main__':
    create_app().run()`,
	})
	want := map[string]string{
		"GET /orders/{order}": "main.py:5", "PATCH /orders/{order}": "main.py:5",
		"POST /jobs": "jobs.py:4", "GET /profile": "site.py:4",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPythonFlaskFactoryNoGuessing(t *testing.T) {
	const setup = `from flask import Flask
def create_app():
    server = Flask(__name__)
    @server.get("/orders")
    def read(): pass
    return server
`
	const serve = `if __name__ == "__main__":
    instance = create_app()
    instance.run()`
	for name, edit := range map[string][2]string{
		"not started":            {serve, ""},
		"module subapp":          {serve, "sub = create_app()"},
		"wrong guard":            {"__main__", "development"},
		"other app run":          {"instance.run()", "other.run()"},
		"instance replaced":      {"instance.run()", "instance = other\n    instance.run()"},
		"factory wrapped":        {"instance = create_app()", "instance = create_app().wrap()"},
		"factory shadowed":       {serve, "create_app = plugin\n" + serve},
		"factory decorated":      {"def create_app()", "@wrapper\ndef create_app()"},
		"conditional deployment": {"instance.run()", "if enabled:\n        instance.run()"},
		"conditional assignment": {"return server", "if debug:\n        server = other\n    return server"},
		"conditional instance":   {"instance.run()", "if enabled:\n        instance = other\n    instance.run()"},
		"not returned":           {"return server", "return other"},
		"literal return":         {"return server", "return 'server'"},
		"conditional return":     {"return server", "if debug:\n        return other\n    return server"},
		"reassigned":             {"return server", "server = plugin\n    return server"},
		"unverified import":      {"from flask import Flask", "from other import Flask"},
		"shadowed import":        {"def create_app()", "def create_app(Flask)"},
		"shadowing class":        {"def create_app()", "class Flask: pass\ndef create_app()"},
		"shadowing alias":        {"def create_app()", "import other as Flask\ndef create_app()"},
		"other framework":        {"server = Flask", "server = FastAPI"},
		"wrapped constructor":    {"Flask(__name__)", "Flask(__name__).wrap()"},
		"dynamic methods":        {`get("/orders")`, `route("/orders", methods=choose("DELETE"))`},
		"dynamic kwargs":         {`get("/orders")`, `route("/orders", **opts)`},
	} {
		t.Run(name, func(t *testing.T) {
			src := strings.Replace(setup+serve, edit[0], edit[1], 1)
			if got := scanPythonRoutes(t, map[string]string{"main.py": src}); len(got) != 0 {
				t.Fatalf("guessed factory routes: %v", got)
			}
		})
	}
}
