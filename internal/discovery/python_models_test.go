package discovery_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func writePyModelFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func findInferredSpec(t *testing.T, res *discovery.AutoDetectResult, service string) string {
	t.Helper()
	for _, sp := range res.Specs {
		if sp.ServiceName == service && sp.InterfaceName == "inferred-http" {
			return sp.Content
		}
	}
	t.Fatalf("no inferred-http spec found for service %q (specs=%d)", service, len(res.Specs))
	return ""
}

func TestFastAPIPydanticResponseModelsAndOpenAPIDiff(t *testing.T) {
	baseFiles := func(includeCurrency bool) map[string]string {
		currencyLine := ""
		if includeCurrency {
			currencyLine = "    currency: str\n"
		}
		return map[string]string{
			"services/orders/pyproject.toml": `[project]
name = "orders"
dependencies = ["fastapi", "pydantic"]
`,
			"services/orders/schemas.py": `from datetime import date, datetime
from decimal import Decimal
from typing import ClassVar, List, Optional, Sequence, Union
from uuid import UUID
from pydantic import BaseModel, ConfigDict, EmailStr, Field, HttpUrl

class AuditBase(BaseModel):
    created_at: datetime
    audit_date: date

class LineItem(BaseModel):
    sku: str
    qty: int
    unit_price: Decimal

class OrderOut(AuditBase):
    model_config = ConfigDict(from_attributes=True)
    SCHEMA_VERSION: ClassVar[int] = 1
    _internal_flag: bool = False

    id: UUID
` + currencyLine + `    email: EmailStr
    receipt_url: HttpUrl
    active: bool
    total: float = Field(..., alias="totalAmount")
    note: Optional[str] = None
    tag_summary: str | None = None
    priority: Union[int, None] = None
    tags: List[str]
    labels: Sequence[str]
    items: list[LineItem]
    metadata: dict
    secret_token: str = Field(exclude=True)

class TreeNode(BaseModel):
    class Config:
        orm_mode = True
    label: str
    child: Optional["TreeNode"] = None
`,
			"services/orders/routes.py": `from typing import List
from fastapi import APIRouter
from .schemas import OrderOut, TreeNode

router = APIRouter(prefix="/orders")

@router.get("/{id}", response_model=OrderOut)
async def get_order(id: str):
    return {}

@router.get("", response_model=List[OrderOut])
async def list_orders():
    return []

@router.post("")
async def create_order() -> OrderOut:
    return {}

@router.get("/tree")
def get_tree() -> TreeNode:
    return {}

@router.get("/raw", response_model=None)
def raw_order() -> OrderOut:
    return {}
`,
			"services/orders/main.py": `from fastapi import FastAPI
from .routes import router

app = FastAPI()
app.include_router(router, prefix="/v1")
`,
		}
	}

	rootV1 := t.TempDir()
	writePyModelFixture(t, rootV1, baseFiles(true))
	resV1, err := discovery.AutoDetectWithOptions(rootV1, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetect v1 failed: %v", err)
	}
	specV1 := findInferredSpec(t, resV1, "orders")

	// Verify deterministic output and valid OpenAPI 3.0.3 parsing.
	oa := openapi.New()
	parsedV1, err := oa.Parse(specV1)
	if err != nil {
		t.Fatalf("OpenAPI engine failed to parse synthesized v1 spec: %v\nspec:\n%s", err, specV1)
	}
	if len(parsedV1.Operations) != 5 {
		t.Fatalf("expected 5 operations, got %d: %v", len(parsedV1.Operations), parsedV1.Operations)
	}

	// Verify expected schema fields, aliases, inheritance, exclusions, and suppression.
	for _, wantSub := range []string{
		"components:\n  schemas:\n",
		"    LineItem:",
		"    OrderOut:",
		"    TreeNode:",
		`        "totalAmount":`,
		`        "created_at":`,
		`        "audit_date":`,
		`        "currency":`,
		`        "items":`,
		`          $ref: "#/components/schemas/LineItem"`,
		`          $ref: "#/components/schemas/OrderOut"`,
		`          $ref: "#/components/schemas/TreeNode"`,
		"          nullable: true",
		`        - "totalAmount"`,
		`        - "currency"`,
	} {
		if !strings.Contains(specV1, wantSub) {
			t.Errorf("synthesized spec missing %q\nspec:\n%s", wantSub, specV1)
		}
	}
	for _, forbidden := range []string{
		"secret_token",
		"_internal_flag",
		"SCHEMA_VERSION",
		"model_config",
		"orm_mode",
		`"total":`,
	} {
		if strings.Contains(specV1, forbidden) {
			t.Errorf("synthesized spec unexpectedly contained %q\nspec:\n%s", forbidden, specV1)
		}
	}
	// Verify response_model=None suppressed schema on /v1/orders/raw.
	rawIdx := strings.Index(specV1, `"/v1/orders/raw":`)
	if rawIdx < 0 {
		t.Fatalf("missing /v1/orders/raw in spec:\n%s", specV1)
	}
	rawSection := specV1[rawIdx:]
	if nextPath := strings.Index(rawSection[1:], "\n  \"/"); nextPath > 0 {
		rawSection = rawSection[:nextPath+1]
	} else if compIdx := strings.Index(rawSection, "\ncomponents:"); compIdx > 0 {
		rawSection = rawSection[:compIdx]
	}
	if strings.Contains(rawSection, "application/json") {
		t.Fatalf("response_model=None failed to suppress schema:\n%s", rawSection)
	}

	// Now remove required field `currency` in v2 and verify OpenAPI diff catches a breaking change!
	rootV2 := t.TempDir()
	writePyModelFixture(t, rootV2, baseFiles(false))
	resV2, err := discovery.AutoDetectWithOptions(rootV2, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetect v2 failed: %v", err)
	}
	specV2 := findInferredSpec(t, resV2, "orders")
	if _, err := oa.Parse(specV2); err != nil {
		t.Fatalf("OpenAPI engine failed to parse synthesized v2 spec: %v\nspec:\n%s", err, specV2)
	}

	diff, err := oa.Diff(specV1, specV2, domain.CompatBackward)
	if err != nil {
		t.Fatalf("OpenAPI diff failed: %v", err)
	}
	if !diff.IsBreaking {
		t.Fatalf("expected breaking change when removing required field 'currency' from Pydantic model, got diff: %+v", diff)
	}
	foundCurrencyBreak := false
	for _, ch := range diff.Changes {
		if ch.Severity == domain.SeverityBreaking && strings.Contains(ch.Message+ch.Path+ch.FieldPath, "currency") {
			foundCurrencyBreak = true
			break
		}
	}
	if !foundCurrencyBreak {
		t.Fatalf("expected breaking change mentioning 'currency', got changes: %+v", diff.Changes)
	}
}

func TestFastAPIPydanticTaintInheritanceDepthFlaskAndExplicitSpec(t *testing.T) {
	root := t.TempDir()
	writePyModelFixture(t, root, map[string]string{
		"services/bad/pyproject.toml": `[project]
name = "bad"
dependencies = ["fastapi", "pydantic", "flask"]
`,
		"services/bad/models.py": `from pydantic import BaseModel, ConfigDict, Field, field_serializer, model_serializer

class AliasGenV2(BaseModel):
    model_config = ConfigDict(alias_generator=to_camel)
    user_id: str

class AliasGenV1(BaseModel):
    class Config:
        alias_generator = to_camel
    user_id: str

class ModelSer(BaseModel):
    x: str
    @model_serializer
    def ser(self):
        return {"y": self.x}

class FieldSer(BaseModel):
    x: str
    @field_serializer("x")
    def ser_x(self, v):
        return v

class DynamicAlias(BaseModel):
    x: str = Field(alias=get_alias())

class MultiBase(BaseModel, Mixin):
    x: str

class UnknownBase(NotPydantic):
    x: str

class CycleA(CycleB):
    a: str

class CycleB(CycleA):
    b: str

class L1(BaseModel):
    f1: str

class L2(L1):
    f2: str

class L3(L2):
    f3: str

class L4(L3):
    f4: str

class L5(L4):
    f5: str
`,
		"services/bad/unverified.py": `from custom_lib import BaseModel

class FakeModel(BaseModel):
    id: str
`,
		"services/bad/main.py": `from fastapi import FastAPI
from flask import Flask
from .models import AliasGenV2, AliasGenV1, ModelSer, FieldSer, DynamicAlias, MultiBase, UnknownBase, CycleA, L4, L5
from .unverified import FakeModel

app = FastAPI()

@app.get("/alias-v2", response_model=AliasGenV2)
def r1(): return {}
@app.get("/alias-v1", response_model=AliasGenV1)
def r2(): return {}
@app.get("/model-ser", response_model=ModelSer)
def r3(): return {}
@app.get("/field-ser", response_model=FieldSer)
def r4(): return {}
@app.get("/dyn-alias", response_model=DynamicAlias)
def r5(): return {}
@app.get("/multi", response_model=MultiBase)
def r6(): return {}
@app.get("/unknown", response_model=UnknownBase)
def r7(): return {}
@app.get("/cycle", response_model=CycleA)
def r8(): return {}
@app.get("/fake", response_model=FakeModel)
def r9(): return {}
@app.get("/depth4", response_model=L4)
def r10(): return {}
@app.get("/depth5", response_model=L5)
def r11(): return {}

flask_app = Flask(__name__)

@flask_app.get("/flask-route")
def r_flask() -> L4:
    return {}
`,
	})

	res, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}
	spec := findInferredSpec(t, res, "bad")
	if _, err := openapi.New().Parse(spec); err != nil {
		t.Fatalf("synthesized spec failed OpenAPI parse: %v\nspec:\n%s", err, spec)
	}

	// Only L4 (depth <= 4, on FastAPI) should appear in components.schemas!
	if !strings.Contains(spec, "    L4:") || !strings.Contains(spec, `"f1":`) || !strings.Contains(spec, `"f4":`) {
		t.Fatalf("expected L4 with inherited f1..f4 in spec:\n%s", spec)
	}
	for _, rejected := range []string{"AliasGenV2", "AliasGenV1", "ModelSer", "FieldSer", "DynamicAlias", "MultiBase", "UnknownBase", "CycleA", "FakeModel", "L5"} {
		if strings.Contains(spec, rejected) {
			t.Errorf("tainted/invalid model %q leaked into synthesized spec:\n%s", rejected, spec)
		}
	}
	// Verify Flask route did NOT get L4 from `-> L4`.
	flaskIdx := strings.Index(spec, `"/flask-route":`)
	if flaskIdx < 0 {
		t.Fatalf("missing /flask-route in spec:\n%s", spec)
	}
	flaskSection := spec[flaskIdx:]
	if nextPath := strings.Index(flaskSection[1:], "\n  \"/"); nextPath > 0 {
		flaskSection = flaskSection[:nextPath+1]
	} else if compIdx := strings.Index(flaskSection, "\ncomponents:"); compIdx > 0 {
		flaskSection = flaskSection[:compIdx]
	}
	if strings.Contains(flaskSection, "application/json") {
		t.Fatalf("Flask route unexpectedly inferred schema from -> ReturnType:\n%s", flaskSection)
	}

	// Explicit OpenAPI spec must take precedence (zero effect on explicit-spec repos!).
	explicitRoot := t.TempDir()
	const explicitYAML = `openapi: 3.0.3
info:
  title: Explicit API
  version: "1.0.0"
paths:
  /items:
    get:
      responses:
        "200":
          description: OK
`
	writePyModelFixture(t, explicitRoot, map[string]string{
		"services/explicit/pyproject.toml": `[project]
name = "explicit"
dependencies = ["fastapi", "pydantic"]
`,
		"services/explicit/openapi.yaml": explicitYAML,
		"services/explicit/main.py": `from fastapi import FastAPI
from pydantic import BaseModel
app = FastAPI()
class Item(BaseModel):
    id: str
@app.get("/items", response_model=Item)
def items(): return {}
`,
	})
	expRes, err := discovery.AutoDetectWithOptions(explicitRoot, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetect explicit failed: %v", err)
	}
	for _, sp := range expRes.Specs {
		if sp.ServiceName == "explicit" && sp.InterfaceName == "inferred-http" {
			t.Fatalf("synthesized spec created despite explicit OpenAPI spec: %+v", sp)
		}
		if sp.ServiceName == "explicit" && sp.Content != explicitYAML {
			t.Fatalf("explicit OpenAPI spec was altered")
		}
	}
}

func TestFastAPISQLModelSchemaSynthesis(t *testing.T) {
	root := t.TempDir()
	writePyModelFixture(t, root, map[string]string{
		"services/catalog/pyproject.toml": `[project]
name = "catalog"
dependencies = ["fastapi", "sqlmodel"]
`,
		"services/catalog/models.py": `import sqlmodel
from typing import Optional
from uuid import UUID
from sqlmodel import Field, Relationship, SQLModel

class ItemBase(SQLModel):
    title: str = Field(max_length=255)
    description: str | None = None

class Item(ItemBase, table=True):
    id: UUID | None = Field(default=None, primary_key=True)
    owner_id: UUID
    owner: Optional["Owner"] = Relationship(back_populates="items")

class ItemPublic(ItemBase):
    id: UUID

class DirectEntry(sqlmodel.SQLModel, table=True):
    code: str = sqlmodel.Field(max_length=32)
    active: bool = True
`,
		"services/catalog/fake.py": `from custom_orm import SQLModel

class FakeTable(SQLModel, table=True):
    secret: str
`,
		"services/catalog/main.py": `from fastapi import FastAPI
from .models import DirectEntry, Item, ItemPublic
from .fake import FakeTable

app = FastAPI()

@app.get("/items/{id}", response_model=ItemPublic)
def get_item(id: str):
    return {}

@app.post("/items")
def create_item() -> Item:
    return {}

@app.get("/entries")
def list_entries() -> list[DirectEntry]:
    return []

@app.get("/fake", response_model=FakeTable)
def get_fake():
    return {}
`,
	})

	res, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{SynthesizeContracts: true})
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}
	spec := findInferredSpec(t, res, "catalog")
	if _, err := openapi.New().Parse(spec); err != nil {
		t.Fatalf("synthesized SQLModel OpenAPI failed to parse: %v\n%s", err, spec)
	}
	for _, want := range []string{
		`$ref: "#/components/schemas/ItemPublic"`,
		`$ref: "#/components/schemas/Item"`,
		`$ref: "#/components/schemas/DirectEntry"`,
		"    ItemPublic:\n",
		"    Item:\n",
		"    DirectEntry:\n",
		`"title":`,
		`"owner_id":`,
		`"code":`,
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("synthesized SQLModel spec missing %q:\n%s", want, spec)
		}
	}
	for _, unwanted := range []string{`"owner":`, "FakeTable"} {
		if strings.Contains(spec, unwanted) {
			t.Errorf("synthesized SQLModel spec unexpectedly contained %q:\n%s", unwanted, spec)
		}
	}
}
