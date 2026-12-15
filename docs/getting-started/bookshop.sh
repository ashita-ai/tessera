#!/bin/sh
# Build a disposable local Git checkout and print its path. Never run the app.
set -eu
umask 077
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
shop=$(mktemp -d "${TMPDIR:-/tmp}/tessera-books.XXXXXXXX")
cd "$shop"
git init -q -b main
mkdir -p services/catalog services/storefront
cat > compose.yaml <<'YAML'
services:
  catalog:
    build: ./services/catalog
  storefront:
    build: ./services/storefront
YAML
cat > services/storefront/client.ts <<'TS'
export async function bookTitle() {
  const response = await fetch("/books/42")
  const book = await response.json()
  return book.title.toUpperCase()
}
TS
cat > services/catalog/main.py <<'PY'
from fastapi import FastAPI
app = FastAPI()

@app.get("/books/{id}")
def book(id: str):
    return {"id": id, "title": "The Left Hand of Darkness"}

@app.get("/authors")
def authors():
    return []
PY
cat > services/catalog/openapi.yaml <<'YAML'
openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get:
      parameters:
        - {in: path, name: id, required: true, schema: {type: string}}
      responses:
        '200':
          description: Book
          content:
            application/json:
              schema:
                type: object
                required: [id, title]
                properties:
                  id: {type: string}
                  title: {type: string}
  /authors:
    get:
      responses:
        '200':
          description: Authors
          content:
            application/json:
              schema: {type: array, items: {type: string}}
YAML
git add compose.yaml services
git -c user.name=Bookshop -c user.email=shop@example.invalid -c core.hooksPath=/dev/null \
    -c commit.gpgSign=false commit -qm "Expose the book title"

# Remove title from the response and contract. Leave the consumer unchanged.
sed 's/\[id, title\]/[id]/; /  title: {type: string}/d' services/catalog/openapi.yaml > candidate
mv candidate services/catalog/openapi.yaml
sed 's/, "title": "The Left Hand of Darkness"//' services/catalog/main.py > candidate
mv candidate services/catalog/main.py
pwd -P
