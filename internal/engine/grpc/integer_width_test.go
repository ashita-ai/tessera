package grpcengine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

func TestWiderResponseTruncatesInOlderReader(t *testing.T) {
	const spec = `syntax="proto3";
	message Empty {}
	message Stats { %s total=1; }
	service Index { rpc Read(Empty) returns (Stats); }`
	message := func(src string) *dynamicpb.Message {
		t.Helper()
		fd, err := grpcengine.CompileBundle(src)
		if err != nil {
			t.Fatal(err)
		}
		return dynamicpb.NewMessage(fd.Messages().ByName("Stats"))
	}
	for _, tc := range []struct {
		old, next      string
		sent, received any
	}{
		{"int32", "int64", int64(1 << 31), int32(-1 << 31)},
		{"uint32", "uint64", uint64(1<<32 + 7), uint32(7)},
	} {
		t.Run(tc.old, func(t *testing.T) {
			before, after := fmt.Sprintf(spec, tc.old), fmt.Sprintf(spec, tc.next)
			writer, reader := message(after), message(before)
			writer.Set(writer.Descriptor().Fields().ByNumber(1), protoreflect.ValueOf(tc.sent))
			data, err := proto.Marshal(writer)
			if err != nil {
				t.Fatal(err)
			}
			if err := proto.Unmarshal(data, reader); err != nil {
				t.Fatal(err)
			}
			if got := reader.Get(reader.Descriptor().Fields().ByNumber(1)).Interface(); got != tc.received {
				t.Fatalf("sent %v, expected truncated %v, got %v", tc.sent, tc.received, got)
			}
			d, err := grpcengine.New().Diff(before, after, domain.CompatBackward)
			if err != nil || d.BreakingCount != 1 || d.Changes[0].Code != "GRPC_FIELD_INTEGER_WIDENED" ||
				d.Changes[0].OldValue != tc.old || d.Changes[0].NewValue != tc.next || !strings.Contains(d.Changes[0].Message, "truncate") {
				t.Fatalf("silent truncation missed: %+v %v", d, err)
			}
		})
	}
}

func TestWiderIntegerDeploymentOrder(t *testing.T) {
	const types = `syntax="proto3"; package stats;
	message Empty {}
	message Payload { Counter counter=1; }
	message Counter { repeated int32 values=1; }`
	for _, tc := range []struct {
		direction, method string
		breakingModes     []domain.CompatibilityMode
	}{
		{"request", "rpc Use(Payload) returns (Empty);", []domain.CompatibilityMode{domain.CompatForward, domain.CompatFull}},
		{"response", "rpc Use(Empty) returns (Payload);", []domain.CompatibilityMode{"", domain.CompatBackward, domain.CompatFull}},
	} {
		before := types + "service Metrics { " + tc.method + " rpc Ping(Empty) returns (Empty); }"
		after := strings.Replace(before, "int32", "int64", 1)
		for _, mode := range []domain.CompatibilityMode{"", domain.CompatBackward, domain.CompatForward, domain.CompatFull, domain.CompatNone} {
			d, err := grpcengine.New().Diff(before, after, mode)
			breaks := slices.Contains(tc.breakingModes, mode)
			if err != nil || len(d.Changes) != 1 || d.IsBreaking != breaks {
				t.Fatalf("%s in %q mode: %+v %v", tc.direction, mode, d, err)
			}
			ch := d.Changes[0]
			if ch.Code != "GRPC_FIELD_INTEGER_WIDENED" || ch.Direction != tc.direction || ch.FieldPath != "counter.values" ||
				!slices.Equal(ch.AffectedOperations, []string{"stats.Metrics/Use"}) || (ch.Suggestion != "") != breaks {
				t.Fatalf("%s in %q mode: %+v", tc.direction, mode, ch)
			}
		}
	}
}

func TestWiderSharedIntegerUsesOnlySendingMethods(t *testing.T) {
	const root = `syntax="proto3"; package stats;
	import "payloads.proto";
	message Empty {}
	service Metrics {
	  rpc Write(payloads.Input) returns (Empty);
	  rpc Stream(Empty) returns (stream payloads.Output);
	  rpc Sync(stream payloads.Input) returns (stream payloads.Output);
	  rpc Ping(Empty) returns (Empty);
	}`
	const payloads = `syntax="proto3"; package payloads;
	import "counters.proto";
	message Input { counters.Entry update=1; }
	message Output { repeated counters.Entry rows=1; }`
	build := func(kind string) string {
		return mustBundle(t, root, map[string]string{
			"payloads.proto": payloads,
			"counters.proto": `syntax="proto3"; package counters; message Entry { ` + kind + ` total=1; }`,
		})
	}
	before, after := build("uint32"), build("uint64")
	const stream, sync, write = "stats.Metrics/Stream", "stats.Metrics/Sync", "stats.Metrics/Write"
	for _, tc := range []struct {
		mode            domain.CompatibilityMode
		direction, path string
		ops             []string
	}{
		{domain.CompatBackward, "response", "rows.total", []string{stream, sync}},
		{domain.CompatForward, "request", "update.total", []string{sync, write}},
		{domain.CompatFull, "wire", "total", []string{stream, sync, write}},
		{domain.CompatNone, "wire", "total", []string{stream, sync, write}},
	} {
		d, err := grpcengine.New().Diff(before, after, tc.mode)
		if err != nil || len(d.Changes) != 1 || d.IsBreaking != (tc.mode != domain.CompatNone) {
			t.Fatalf("%s: %+v %v", tc.mode, d, err)
		}
		ch := d.Changes[0]
		if ch.Path != "counters.Entry.total" || ch.Direction != tc.direction || ch.FieldPath != tc.path ||
			!slices.Equal(ch.AffectedOperations, tc.ops) {
			t.Fatalf("%s: %+v", tc.mode, ch)
		}
	}
}

func TestWiderIntegerAmbiguousPathsAndUnknownUse(t *testing.T) {
	const counter = `syntax="proto3"; message Counter { int32 total=1; }`
	const tree = counter + `message Node { Node next=1; map<string, Counter> data=2; }
	message Empty {}
	service Tree { rpc Get(Empty) returns (Node); rpc Ping(Empty) returns (Empty); }`
	for _, tc := range []struct {
		before   string
		mode     domain.CompatibilityMode
		breaking bool
		ops      []string
	}{
		{counter, domain.CompatBackward, true, nil},
		{counter, domain.CompatForward, true, nil},
		{tree, domain.CompatBackward, true, []string{"Tree/Get"}},
		{tree, domain.CompatForward, false, []string{"Tree/Get"}},
	} {
		d, err := grpcengine.New().Diff(tc.before, strings.Replace(tc.before, "int32", "int64", 1), tc.mode)
		if err != nil || len(d.Changes) != 1 || d.IsBreaking != tc.breaking ||
			d.Changes[0].Direction != "wire" || !slices.Equal(d.Changes[0].AffectedOperations, tc.ops) {
			t.Fatalf("ambiguous location in %s: %+v %v", tc.mode, d, err)
		}
	}
}

func TestWiderIntegerMapKeysAndValues(t *testing.T) {
	const before = `syntax="proto3"; message Empty {}
	message Reply { map<int32,uint32> counts=1; }
	service Index { rpc Get(Empty) returns (Reply); }`
	for _, replacement := range []string{"map<int64,uint32>", "map<int32,uint64>", "map<int64,uint64>"} {
		after := strings.Replace(before, "map<int32,uint32>", replacement, 1)
		d, err := grpcengine.New().Diff(before, after, domain.CompatBackward)
		if err != nil || d.BreakingCount != 1 || d.Changes[0].Code != "GRPC_FIELD_INTEGER_WIDENED" ||
			d.Changes[0].NewValue != replacement || d.Changes[0].FieldPath != "counts" {
			t.Fatalf("missed %s: %+v %v", replacement, d, err)
		}
	}
}
