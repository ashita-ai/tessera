package discovery

import (
	"strings"
	"testing"
)

func TestRegistrationShapes(t *testing.T) {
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
	} {
		t.Run(file, func(t *testing.T) {
			got := RegistrationShapes(file, source)
			if !RegistrationFile(file) || len(got) != 1 || !strings.Contains(got[0], "/books") {
				t.Fatalf("routes: %v", got)
			}
		})
	}
	for _, file := range []string{"app_test.go", "tests/app.py", "app/router.test.ts", "docs/main.go", "vendor/test/app.java", "router.yaml", ".hidden/app.ts"} {
		if RegistrationFile(file) {
			t.Errorf("included %s", file)
		}
	}
}
