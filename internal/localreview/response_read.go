package localreview

import (
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

var jsonBody = regexp.MustCompile(`^2([0-9]{2}|XX)\.body\.([a-zA-Z_$][a-zA-Z_$0-9]*)$`)

func (file File) possibleRead(d domain.InferredDepInfo, ch domain.DiffChange) discovery.ResponseRead {
	read, ok := file.reads[d.Evidence]
	if !ok || read.Field != ch.FieldPath || d.Source != "code:http" || ch.Direction != "response" || d.OperationKey != ch.Operation || len(ch.AffectedOperations) > 1 {
		return discovery.ResponseRead{}
	}
	switch ch.Code {
	case "RESPONSE_FIELD_REMOVED", "RESPONSE_FIELD_MADE_OPTIONAL", "RESPONSE_TYPE_CHANGED", "RESPONSE_MADE_NULLABLE", "RESPONSE_ENUM_REMOVED":
	default:
		return discovery.ResponseRead{}
	}
	// Do not match a same-named error field, nested key, variant or array element.
	path, ok := strings.CutPrefix(ch.Path, ch.Operation+".response.")
	match := jsonBody.FindStringSubmatch(path)
	if !ok || match == nil || match[1] == "04" || match[1] == "05" || match[2] != read.Field {
		return discovery.ResponseRead{}
	}
	return read
}
