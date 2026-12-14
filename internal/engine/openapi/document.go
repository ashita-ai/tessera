package openapi

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

// Consume escaped backslashes in pairs so literal text like "\\ud83d\\ude00"
// stays literal. A single high or low surrogate is still an error.
var jsonSurrogates = regexp.MustCompile(`\\\\|\\u[dD][89a-bA-B][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}`)

// UnmarshalDocument reads a full OpenAPI document or a projection used during
// discovery. YAML rejects the paired UTF-16 escapes emitted by JSON encoders.
// Decode only those pairs, keeping duplicate keys visible to the YAML decoder
// and leaving the original contract untouched for hashing and publication.
func UnmarshalDocument(raw string, dest any) error {
	if (strings.Contains(raw, "\\ud") || strings.Contains(raw, "\\uD")) && json.Valid([]byte(raw)) {
		raw = jsonSurrogates.ReplaceAllStringFunc(raw, func(pair string) string {
			if len(pair) == 2 {
				return pair
			}
			high, _ := strconv.ParseUint(pair[2:6], 16, 16)
			low, _ := strconv.ParseUint(pair[8:12], 16, 16)
			return string(utf16.DecodeRune(rune(high), rune(low)))
		})
	}
	// yaml.Unmarshal stops after the first document, so a malformed suffix
	// or a second contract could otherwise pass a compatibility check.
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	if err := decoder.Decode(dest); err != nil {
		if err == io.EOF {
			return fmt.Errorf("empty OpenAPI document")
		}
		return err
	}
	var extra yaml.Node
	switch err := decoder.Decode(&extra); err {
	case io.EOF:
		return nil
	case nil:
		return fmt.Errorf("expected one OpenAPI document, found another at line %d", extra.Line)
	default:
		return fmt.Errorf("invalid trailing content: %w", err)
	}
}
