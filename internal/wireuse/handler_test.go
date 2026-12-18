package wireuse

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestHandlerDecodes(t *testing.T) {
	const prefix = `package handler
import transport "net/http"
import j "encoding/json"
type order struct{}
func create(r *transport.Request) {
 var body order
`
	const direct = "j.NewDecoder(r.Body).Decode(&body)"
	const strict = "d:=j.NewDecoder(limit(r))\nd.DisallowUnknownFields()\nd.Decode(&body)"
	for _, tt := range []struct{ name, statement, input, strict string }{
		{"direct", direct, "body", ""},
		{"wrapped", strict, "wrapper", "create.go:8"},
		{"bounded", "j.NewDecoder(io.LimitReader(r.Body, 42)).Decode(&body)", "wrapper", ""},
		{"local type", "type order struct{}\nvar in order\nj.NewDecoder(r.Body).Decode(&in)", "", ""},
		{"cache", "j.NewDecoder(cache.Body).Decode(&body)", "", ""},
		{"request lookalike", "var cache *Other\nj.NewDecoder(cache.Body).Decode(&body)", "", ""},
		{"shadowed request", "{r:=cache\n" + direct + "}", "", ""},
		{"no address", "j.NewDecoder(r.Body).Decode(body)", "", ""},
		{"different package", "var v other.order\nj.NewDecoder(r.Body).Decode(&v)", "", ""},
		{"shadowed import", "j:=other\n" + direct, "", ""},
		{"attached to different decoder", strings.Replace(strict, "d.Decode", "other.Decode", 1), "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fs := token.NewFileSet()
			f, err := parser.ParseFile(fs, "create.go", prefix+tt.statement+"\n}", 0)
			if err != nil {
				t.Fatal(err)
			}
			hits := HandlerDecodes(fs, f)
			if tt.input == "" {
				if len(hits) != 0 {
					t.Fatal(hits)
				}
				return
			}
			if len(hits) != 1 || hits[0].Type != "order" || hits[0].Input != tt.input || hits[0].StrictAt != tt.strict || hits[0].Package != "handler" {
				t.Fatal(hits)
			}
		})
	}
}

func TestBufferedBodyRequiresUnmodifiedRead(t *testing.T) {
	const fixture = `package orders
import (
 web "net/http"
 b "bytes"
 j "encoding/json"
 reader "io"
)
func handle(w web.ResponseWriter,r *web.Request){
 data,err:=reader.ReadAll(web.MaxBytesReader(w,r.Body,4096))
 if err!=nil{return}
 var v order
 d:=j.NewDecoder(b.NewReader(data))
 d.DisallowUnknownFields()
 _=d.Decode(&v)
}`
	for _, tt := range []struct {
		name, from, to string
		want           bool
	}{
		{"bounded", "4096", "8192", true},
		{"direct", "web.MaxBytesReader(w,r.Body,4096)", "r.Body", true},
		{"limit", "web.MaxBytesReader(w,r.Body,4096)", "reader.LimitReader(r.Body,1024)", true},
		{"other data", "r.Body", "cached.Body", false},
		{"wrong package", "\"io\"", "\"example.org/io\"", false},
		{"alias", "var v order", "use(data)\nvar v order", false},
		{"mutated", "var v order", "data[0]=0\nvar v order", false},
		{"replaced", "var v order", "data=other\nvar v order", false},
		{"wrong result", "data,err", "err,data", false},
		{"unrelated reader", "b.NewReader", "newReader", false},
		{"custom wrapper", "web.MaxBytesReader", "other.Limit", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fs := token.NewFileSet()
			f, err := parser.ParseFile(fs, "server.go", strings.Replace(fixture, tt.from, tt.to, 1), 0)
			if err != nil {
				t.Fatal(err)
			}
			hits := HandlerDecodes(fs, f)
			if tt.want {
				if len(hits) != 1 || hits[0].Type != "order" || hits[0].BodyRead != "server.go:9" || hits[0].Input != "buffered_body" || hits[0].StrictAt != "server.go:13" || hits[0].Location != "server.go:14" {
					t.Fatal(hits)
				}
			} else if len(hits) != 0 {
				t.Fatal(hits)
			}
		})
	}
}
