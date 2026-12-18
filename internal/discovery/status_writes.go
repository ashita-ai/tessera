package discovery

import "io/fs"

// HTTPStatusWrite is a possible HTTP response in a named or inline HTTP
// handler. No messages, source text or log values enter the result.
type HTTPStatusWrite struct {
	File          string `json:"file,omitempty"`
	ForwardedFile string `json:"forwarded_file,omitempty"`
	ErrorSymbol   string `json:"error_symbol,omitempty"`
	Status        int    `json:"status"`
	Line          int    `json:"line"`
	Writer        string `json:"writer"`
	ConstructedAt int    `json:"constructed_at,omitempty"`
	ForwardedAt   int    `json:"forwarded_at,omitempty"`
	ErrorFrom     string `json:"error_from,omitempty"`
	CallLine      int    `json:"call_line,omitempty"`
}

// RouteStatusWrites reads the registered handlers once, sharing their
// bounded source walks with the impact index.
func RouteStatusWrites(tree fs.FS, locations []string) (goSpans, pythonSpans map[string]HandlerSpan, writes map[string][]HTTPStatusWrite) {
	goSpans, writes = GoRouteStatusWrites(tree, locations)
	pythonSpans = pythonRouteSpans(tree, locations, writes)
	return
}
