package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func agreementErrorCode(err error, expected string) bool {
	var problem *commandError
	return errors.As(err, &problem) && problem.Code == expected
}

func TestAgreementPinsRequireRegistrySupport(t *testing.T) {
	t.Setenv("TESSERA_API_KEY", "")
	hash := strings.Repeat("a", 64)
	pins, err := parseAgreements([]string{"z=" + hash, "a=" + hash})
	if err != nil || pins.query() != "?agreement_id=a&agreement_id=z" {
		t.Fatal(pins, err)
	}
	for _, invalid := range [][]string{
		{""}, {"x="}, {"../x=" + hash}, {"x=" + strings.ToUpper(hash)}, {"x=" + strings.Repeat("g", 64)},
		{"x=" + hash, "x=" + hash}, make([]string, coordinator.MaxAgreements+1),
	} {
		if _, err := parseAgreements(invalid); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, tc := range []struct {
		name    string
		digests map[string]string
		want    string
	}{
		{"older", nil, "AGREEMENT_MISSING"},
		{"partial", map[string]string{"a": hash}, "AGREEMENT_MISSING"},
		{"other", map[string]string{"a": hash, "other": hash}, "AGREEMENT_MISSING"},
		{"changed", map[string]string{"a": hash, "z": strings.Repeat("b", 64)}, "AGREEMENT_CHANGED"},
		{"current", pins, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != "/api/v1/contracts/version/release-status"+pins.query() {
					t.Error(r.URL)
				}
				_ = json.NewEncoder(w).Encode(coordinator.ReleaseStatus{
					ContractID: "version", Current: true, Reassessed: true, CheckedAt: time.Now(),
					Holds: []coordinator.ReleaseHold{}, AgreementDigests: tc.digests,
				})
			}))
			defer srv.Close()
			cmd := NewRootCmd()
			cmd.SetContext(t.Context())
			var buf strings.Builder
			cmd.SetOut(&buf)
			err := checkLiveRelease(cmd, srv.URL, "", coordinator.ReleasePolicy{ContractID: "version"}, &coordinator.ReleaseReceipt{}, "json", checkedBuilds{}, callerPolicy{pins: pins})
			if tc.want == "" {
				if err != nil || !strings.Contains(buf.String(), hash) {
					t.Fatal(err, buf.String())
				}
			} else if !agreementErrorCode(err, tc.want) || buf.Len() != 0 {
				t.Fatal(err, buf.String())
			}
		})
	}
}
