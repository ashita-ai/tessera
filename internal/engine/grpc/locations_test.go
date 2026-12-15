package grpcengine_test

import (
	"maps"
	"strings"
	"testing"

	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestOperationSitesOriginalSource(t *testing.T) {
	const raw = `syntax = "proto3";
package library.v2;
import "missing/types.proto";
// rpc NotAMethod(Item) returns (Item);
service Books {
  option deprecated = true;
  rpc Read(
      .common.Key
  ) returns (common.Book)
  ;
  rpc Sync(stream common.Book) returns (stream common.Book) {
    option (custom.note) = "rpc Fake(A) returns (B);";
  } // trailing comment
}

service Authors {
  rpc Read(common.Key) returns (common.Author);
}`
	want := map[string]grpcengine.OperationSite{
		"library.v2.Books/Read":   {Start: 7, End: 10},
		"library.v2.Books/Sync":   {Start: 11, End: 13},
		"library.v2.Authors/Read": {Start: 17, End: 17},
	}
	for _, source := range []string{raw, strings.ReplaceAll(raw, "\n", "\r\n")} {
		if got := grpcengine.OperationSites(source); !maps.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestOperationSitesMatchDescriptorKeys(t *testing.T) {
	const source = `syntax = "proto3";
message Item {}
service Catalog {
  rpc Read(Item) returns (Item); rpc Write(Item) returns (Item);
}`
	for _, raw := range []string{source, source + "\npackage shop.v1;"} {
		parsed, err := grpcengine.New().Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		sites := grpcengine.OperationSites(raw)
		if len(sites) != 2 || len(parsed.Operations) != len(sites) {
			t.Fatalf("got %v for %+v", sites, parsed.Operations)
		}
		for _, op := range parsed.Operations {
			if site := sites[op.Key]; site.Start != 4 || site.End != 4 {
				t.Errorf("%s: %+v", op.Key, site)
			}
		}
	}
}

func TestOperationSitesRejectAmbiguousLocations(t *testing.T) {
	const duplicate = `service Catalog {
  rpc Read(Item) returns (Item);
  rpc List(Item) returns (Item);
  rpc Read(Item) returns (Item);
  rpc Read(Item) returns (Item);
}`
	if got := grpcengine.OperationSites(duplicate); len(got) != 1 || got["Catalog/List"].Start != 3 {
		t.Fatalf("expected only the unique RPC: %v", got)
	}
	const service = "service Library { rpc List(Query) returns (Books); }"
	for _, raw := range []string{
		"", "message NoService {}",
		service + " service Broken { rpc Missing(",
		"package first; package second; " + service,
		service + "\n" + service,
		service + "\x00", service + "\xff",
		`{"tessera_protobuf":1,"root":"api.proto","source":"` + service + `"}`,
		strings.Repeat(" ", grpcengine.MaxBundleBytes) + service,
	} {
		if sites := grpcengine.OperationSites(raw); len(sites) != 0 {
			t.Errorf("unexpected evidence for %.80q: %v", raw, sites)
		}
	}
}
