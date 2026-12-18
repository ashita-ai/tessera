// The driver copies both snapshots into this test module before running it.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"time"

	candidate "example.org/compare/candidate"
	original "example.org/compare/original"
)

func main() {
	old := httptest.NewServer(original.Routes())
	defer old.Close()
	next := httptest.NewServer(candidate.Routes())
	defer next.Close()

	before := original.Order{ID: "A7", Parcels: 2}
	after := candidate.Order{ID: "A7", Parcels: 2}
	express := after
	express.Express = true
	// Another writer includes the key even when the value is false.
	explicit := struct {
		original.Order
		Express bool `json:"express"`
	}{before, false}

	fmt.Println("Writer          Reader    POST /labels       POST /quotes")
	for _, tc := range []struct {
		writer  string
		order   any
		hasKey  bool
		express bool
	}{
		{"original", before, false, false},
		{"new, omitted", after, false, false},
		{"explicit false", explicit, true, false},
		{"new, express", express, true, true},
	} {
		payload, err := json.Marshal(tc.order)
		check(err)
		if bytes.Contains(payload, []byte(`"express"`)) != tc.hasKey ||
			bytes.Contains(payload, []byte(`"express":true`)) != tc.express {
			panic("unexpected serialization")
		}
		for _, server := range []struct {
			name string
			url  string
		}{{"old", old.URL}, {"new", next.URL}} {
			oldReader := server.name == "old"
			days := 5
			if tc.express && !oldReader {
				days = 1
			}
			label := call(server.url+"/labels", payload, tc.hasKey && oldReader, days)
			quote := call(server.url+"/quotes", payload, false, days)
			if tc.express && oldReader {
				quote += " (wrong)"
			}
			fmt.Printf("%-16s%-10s%-19s%s\n", tc.writer, server.name, label, quote)
		}
	}
	for _, server := range []*httptest.Server{old, next} {
		res, err := client.Get(server.URL + "/zones")
		check(err)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		check(err)
		if res.StatusCode != 200 || string(body) != "[\"domestic\"]\n" {
			panic("control route changed")
		}
	}
	fmt.Println("Control         both      GET /zones returned domestic")
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

var client = &http.Client{Timeout: 5 * time.Second}

func call(endpoint string, payload []byte, reject bool, days int) string {
	res, err := client.Post(endpoint, "application/json", bytes.NewReader(payload))
	check(err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	check(err)
	if reject {
		if res.StatusCode != 400 || string(body) != "json: unknown field \"express\"\n" {
			panic(fmt.Sprintf("expected a rejected key, got %d %q", res.StatusCode, body))
		}
		return "400 unknown key"
	}
	var result struct {
		ID      string
		Parcels int
		Days    int
	}
	check(json.Unmarshal(body, &result))
	if res.StatusCode != 200 || result.ID != "A7" || result.Parcels != 2 || result.Days != days {
		panic(fmt.Sprintf("unexpected delivery result %d %q", res.StatusCode, body))
	}
	return fmt.Sprintf("200 days=%d", result.Days)
}
