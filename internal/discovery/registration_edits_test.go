package discovery

import (
	"strings"
	"testing"
)

func TestHistoryHTTPKeys(t *testing.T) {
	for file, source := range map[string]string{
		"app.go": `package app
  func routes() { mux.HandleFunc("GET /books", read) }`,
		"src/main/java/Controller.java": `import org.springframework.web.bind.annotation.*;
  @RestController class Controller {
  @GetMapping("/books")
  public Book getBooks() {} }`,
		"app/routes.py": `from fastapi import APIRouter
router = APIRouter()
@router.get("/books")
def books(): pass`,
		"app/routes.ts": `router.get('/books', list)`,
		"src/items.rs": `use axum::{Router, routing::get};
fn routes() -> Router { Router::new().route("/books", get(list)) }`,
		"src/main.rs": `use actix_web::get;
#[get("/books")]
async fn books() {}`,
	} {
		t.Run(file, func(t *testing.T) {
			got := HistoryHTTPKeys(file, source)
			if !RegistrationFile(file) || len(got) != 1 || !strings.Contains(got[0], "/books") {
				t.Fatalf("routes: %v", got)
			}
		})
	}
	for _, file := range []string{"app_test.go", "tests/app.py", "app/router.test.ts", "docs/main.go", "vendor/test/app.java", "router.yaml", ".hidden/app.ts", "src/tests.rs"} {
		if RegistrationFile(file) {
			t.Errorf("included %s", file)
		}
	}
}
