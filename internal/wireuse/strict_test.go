package wireuse

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestStrictDecoderRequiresDirectBinding(t *testing.T) {
	const prefix = `package app
import j "encoding/json"
import meta "demo/types"
func read(input Reader) error {
    var order meta.Order
    d:=j.NewDecoder(input)
`
	strict := "d.DisallowUnknownFields()"
	read := "return d.Decode(&order)"
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"return", strict + "\n" + read, true},
		{"local after call", strict + "\nvar rows []meta.Order\nreturn d.Decode(&rows)", true},
		{"local before call", "var next *meta.Order\n" + strict + "\nreturn d.Decode(&next)", true},
		{"if init", strict + "\nif err:=d.Decode(&order);err!=nil{return err}\nreturn nil", true},
		{"if left", strict + "\nif d.Decode(&order)!=nil || d.Decode(new(any))==nil{return bad}\nreturn nil", true},
		{"plain", read, false},
		{"another reader", strict + "\nreturn j.NewDecoder(input).Decode(&order)", false},
		{"rebinding", strict + "\nd=j.NewDecoder(input)\n" + read, false},
		{"conditional flag", "if enabled {" + strict + "}\n" + read, false},
		{"conditional decode", strict + "\nif enabled && d.Decode(&order)!=nil{return bad}\nreturn nil", false},
		{"nested", strict + "\n{ d:=j.NewDecoder(input);" + read + " }", false},
		{"flag on other variable", "other.DisallowUnknownFields()\n" + read, false},
		{"non pointer", strict + "\nreturn d.Decode(order)", false},
		{"anonymous callback", strict + "\nreturn later(func() error{" + read + "})", false},
		{"alias passed away", strict + "\nconfigure(d)\n" + read, false},
		{"defer", "defer " + strict + "\n" + read, false},
		{"first decode other", strict + "\nvar first string\nd.Decode(&first)\n" + read, false},
		{"shadowed package", "var j Other\ne:=j.NewDecoder(input)\ne.DisallowUnknownFields()\nreturn e.Decode(&order)", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := fixture(map[string]string{"go.mod": "module demo\n", "types/model.go": "package types\ntype Order struct{}", "client.go": prefix + c.body + "\n}"})
			field := Field{"types", "types", "Order", "Priority"}
			uses, err := Find(t.Context(), tree, []Field{field})
			if err != nil {
				t.Fatal(err)
			}
			direct, err := FindStrict(t.Context(), tree, []Field{field})
			if err != nil || !slices.Equal(direct[field], slices.DeleteFunc(slices.Clone(uses[field]), func(u Use) bool { return u.StrictAt == "" })) {
				t.Fatalf("strict-only references %v differ from full scan %v (%v)", direct, uses, err)
			}
			hits := 0
			for _, use := range uses[field] {
				if use.StrictAt != "" {
					if use.Kind != "JSON decode" || !strings.HasPrefix(use.StrictAt, "client.go:") || use.Symbol != "read" {
						t.Fatal(use)
					}
					hits++
				}
			}
			if (hits == 1) != c.want || hits > 1 {
				t.Fatalf("got %+v", uses[field])
			}
		})
	}
}

func TestStrictResponseProof(t *testing.T) {
	field := Field{"types", "types", "Order", "Priority"}
	tree := fixture(map[string]string{"go.mod": "module demo\n", "types/model.go": "package types\ntype Order struct{}", "client.go": `package client
import "encoding/json"
import "net/http"
import "demo/types"
func read(client *http.Client){
 req,err:=http.NewRequest("GET","http://catalog/orders",nil)
 if err!=nil{return}
 resp,err:=client.Do(req)
 if err!=nil{return}
 defer resp.Body.Close()
 var item types.Order
 dec:=json.NewDecoder(resp.Body)
 dec.DisallowUnknownFields()
 if err:=dec.Decode(&item);err!=nil{return}
}`})
	refs, err := Find(t.Context(), tree, []Field{field})
	if err != nil || len(refs[field]) != 1 {
		t.Fatal(refs, err)
	}
	u := refs[field][0]
	if u.Request != "client.go:6" || u.StrictAt != "client.go:13" || u.Location != "client.go:14" {
		t.Fatal(u)
	}
}

func TestStrictForwardingAcrossSiblings(t *testing.T) {
	field := Field{"model", "model", "Order", "Priority"}
	const helper = `package catalog
import "encoding/json"
func parse(reader Reader, dst any) error {
 d:=json.NewDecoder(reader)
 d.DisallowUnknownFields()
 if err:=d.Decode(dst);err!=nil{return err}
 return checkTrailing(d)
}
`
	const client = `package catalog
import "demo/model"
func create(r Reader) error {
 var item model.Order
 return parse(r,&item)
}
`
	for _, tt := range []struct {
		name, reader, caller string
		want                 bool
	}{
		{"sibling", helper, client, true},
		{"local target", strings.Replace(helper, "d:=", "dst=new(string)\n d:=", 1), client, false},
		{"shadowed function", helper, strings.Replace(client, "var item", "parse:=other\n var item", 1), false},
		{"no check", strings.Replace(helper, "d.DisallowUnknownFields()", "", 1), client, false},
		{"nested", strings.TrimSpace(strings.Replace(helper, "d:=", "return func()error{\n d:=", 1)) + "()\n}\n", client, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tree := fixture(map[string]string{"go.mod": "module demo\n", "model/types.go": "package model\ntype Order struct{}", "catalog/read.go": tt.reader, "catalog/create.go": tt.caller})
			for _, find := range []func(context.Context, fs.FS, []Field) (map[Field][]Use, error){Find, FindStrict} {
				refs, err := find(t.Context(), tree, []Field{field})
				if err != nil {
					t.Fatal(err)
				}
				var hits []Use
				for _, u := range refs[field] {
					if u.StrictAt != "" {
						hits = append(hits, u)
					}
				}
				if tt.want {
					if !slices.Equal(hits, []Use{{Kind: "JSON decode", Symbol: "create", Location: "catalog/create.go:5", Helper: "catalog/read.go:6", StrictAt: "catalog/read.go:5"}}) {
						t.Fatal(hits)
					}
				} else if len(hits) > 0 {
					t.Fatal(hits)
				}
			}
		})
	}
}
