package discovery

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestPythonEnumDecoders(t *testing.T) {
	const src = `from enum import Enum
from pydantic import BaseModel, Field
from typing import Annotated
class State(str, Enum):
    """Status."""
    OLD = "old"
    NEW = "new"
class Item(BaseModel):
    state: Annotated[
        State, Field(title="State")
    ]
class Page(BaseModel):
    items: list[Item]
`
	target := openapi.ResponseEnum{Model: "Page", Field: "items[].state", Values: map[string]bool{"old": true, "new": true}}
	check := func(src string, want bool) {
		t.Helper()
		got := PythonEnumDecoders("models.py", src, []openapi.ResponseEnum{target})
		if !want {
			if len(got) > 0 {
				t.Fatalf("unexpected match %+v for %s", got, src)
			}
			return
		}
		if len(got) != 1 || got[0] != (EnumDecoder{"models.py", "Page", 12, "items[].state", 9, "State", 4}) {
			t.Fatalf("unexpected match %+v for %s", got, src)
		}
	}
	check(src, true)
	check(strings.NewReplacer("import Enum", "import StrEnum", "(str, Enum)", "(StrEnum)").Replace(src), true)
	check(strings.Replace(src, "state: Annotated[", "code: Annotated[", 1)+"\n", false)
	for _, pair := range [][2]string{
		{"Page(", "AnotherPage("},
		{"list[Item]", "Item"},
		{"list[Item]", "list[State]"},
		{"list[Item]", "list[Other]"},
		{"from enum", "from third_party"},
		{"from pydantic", "from custom"},
		{"class Item", "    def _missing_(cls, v): return cls.NEW\nclass Item"},
		{"NEW = \"new\"", "NEW = pick()"},
		{"NEW = \"new\"", "NEW = \"wrong\""},
		{"NEW = \"new\"", "NEW = \"new\"\n    ADDED = \"added\""},
		{"title=", "validation_alias="},
		{"title=", "alias="},
		{"State, Field", "State | str, Field"},
		{"class Page", "class Item(BaseModel): pass\nclass Page"},
		{"class Page", "    @field_validator('state')\n    def tolerant(cls,v): return v\nclass Page"},
		{"items: list[Item]", "items: list[Item]\n    items: str"},
		{"items: list[Item]", "items: list[Item]\n    items: Item"},
	} {
		check(strings.Replace(src, pair[0], pair[1], 1), false)
	}
}
