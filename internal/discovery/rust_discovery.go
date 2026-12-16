package discovery

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
)

// rustWebOrGRPCCrates are Rust server frameworks whose presence in a crate's
// [dependencies] identifies a deployable service rather than a pure library.
var rustWebOrGRPCCrates = map[string]bool{
	"actix-web": true,
	"axum":      true,
	"tonic":     true,
	"rocket":    true,
	"warp":      true,
}

// cargoManifestInfo holds parsed metadata from a Cargo.toml file.
type cargoManifestInfo struct {
	pkgName          string
	hasPackage       bool
	hasWorkspace     bool
	hasBin           bool
	hasWebOrGRPCDep  bool
	workspaceMembers []string
}

func parseCargoToml(data []byte) cargoManifestInfo {
	var info cargoManifestInfo
	section := ""
	inMembers := false
	var membersBuf strings.Builder

	for line := range strings.SplitSeq(string(data), "\n") {
		clean, _, _ := strings.Cut(line, "#")
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]]") {
			inMembers = false
			section = trimmed
			if section == "[[bin]]" {
				info.hasBin = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inMembers = false
			section = trimmed
			switch section {
			case "[package]":
				info.hasPackage = true
			case "[workspace]":
				info.hasWorkspace = true
			}
			continue
		}

		switch {
		case section == "[package]":
			if info.pkgName == "" {
				if m := reCargoName.FindStringSubmatch(trimmed); len(m) > 1 {
					info.pkgName = strings.TrimSpace(m[1])
				}
			}
		case section == "[workspace]":
			if !inMembers {
				if k, v, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == "members" {
					inMembers = true
					membersBuf.WriteString(v)
					if strings.Contains(v, "]") {
						inMembers = false
					}
				}
			} else {
				membersBuf.WriteByte(' ')
				membersBuf.WriteString(trimmed)
				if strings.Contains(trimmed, "]") {
					inMembers = false
				}
			}
		case section == "[dependencies]" || strings.HasPrefix(section, "[dependencies."):
			if strings.HasPrefix(section, "[dependencies.") {
				crate := strings.TrimSuffix(strings.TrimPrefix(section, "[dependencies."), "]")
				crate = strings.Trim(crate, `"' `)
				if rustWebOrGRPCCrates[crate] {
					info.hasWebOrGRPCDep = true
				}
			} else if k, _, ok := strings.Cut(trimmed, "="); ok {
				crate := strings.TrimSpace(k)
				if dot := strings.IndexByte(crate, '.'); dot > 0 {
					crate = crate[:dot]
				}
				crate = strings.Trim(crate, `"' `)
				if rustWebOrGRPCCrates[crate] {
					info.hasWebOrGRPCDep = true
				}
			}
		}
	}

	if membersBuf.Len() > 0 {
		for _, m := range reCargoQuotedStr.FindAllStringSubmatch(membersBuf.String(), -1) {
			if member := normalizeRelPath(m[1]); member != "" {
				info.workspaceMembers = append(info.workspaceMembers, member)
			}
		}
	}
	return info
}

var reCargoQuotedStr = regexp.MustCompile(`["']([^"']+)["']`)

func cargoMemberMatches(relDir string, patterns []string) bool {
	if relDir == "" {
		return false
	}
	for _, pat := range patterns {
		if pat == relDir {
			return true
		}
		if matched, err := path.Match(pat, relDir); err == nil && matched {
			return true
		}
	}
	return false
}

// analyzeCargoManifest maps known Rust infrastructure crates in Cargo.toml to
// database/queue/external signals.
func analyzeCargoManifest(sig *codeSignals, content string) {
	section := ""
	for line := range strings.SplitSeq(content, "\n") {
		clean, _, _ := strings.Cut(line, "#")
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = trimmed
			continue
		}
		if section != "[dependencies]" && !strings.HasPrefix(section, "[dependencies.") {
			continue
		}
		crate := ""
		if strings.HasPrefix(section, "[dependencies.") {
			crate = strings.TrimSuffix(strings.TrimPrefix(section, "[dependencies."), "]")
		} else if k, _, ok := strings.Cut(trimmed, "="); ok {
			crate = strings.TrimSpace(k)
			if dot := strings.IndexByte(crate, '.'); dot > 0 {
				crate = crate[:dot]
			}
		}
		crate = strings.ToLower(strings.Trim(crate, `"' `))
		switch crate {
		case "tokio-postgres", "postgres", "deadpool-postgres", "bb8-postgres":
			sig.databases["postgres"] = true
		case "sqlx":
			if strings.Contains(trimmed, "postgres") {
				sig.databases["postgres"] = true
			} else if strings.Contains(trimmed, "mysql") {
				sig.databases["mysql"] = true
			} else if strings.Contains(trimmed, "sqlite") {
				sig.databases["sqlite"] = true
			}
		case "redis", "deadpool-redis", "fred":
			sig.databases["redis"] = true
		case "mongodb":
			sig.databases["mongodb"] = true
		case "clickhouse":
			sig.databases["clickhouse"] = true
		case "rdkafka":
			sig.queues["kafka"] = true
		case "lapin", "amqprs":
			sig.queues["rabbitmq"] = true
		case "async-nats":
			sig.queues["nats"] = true
		case "aws-sdk-sqs":
			sig.queues["sqs"] = true
		case "aws-sdk-s3":
			sig.externalAPIs["aws-s3"] = true
		case "aws-sdk-dynamodb":
			sig.databases["dynamodb"] = true
		}
	}
}

// ---------------------------------------------------------------------------
// Rust Comment Masking (handles nested /* */ comments, raw strings, lifetimes)
// ---------------------------------------------------------------------------

func maskRustComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		// Raw strings: r"...", r#"..."#, br"...", br#"..."#
		if (c == 'r' || (c == 'b' && i+1 < n && src[i+1] == 'r')) && (i == 0 || !isRustIdentChar(src[i-1])) {
			start := i
			j := i + 1
			if c == 'b' {
				j++
			}
			hashes := 0
			for j < n && src[j] == '#' {
				hashes++
				j++
			}
			if j < n && src[j] == '"' {
				j++ // opening quote
				for j < n {
					if src[j] == '"' {
						matched := true
						for h := 0; h < hashes; h++ {
							if j+1+h >= n || src[j+1+h] != '#' {
								matched = false
								break
							}
						}
						if matched {
							j += 1 + hashes
							break
						}
					}
					j++
				}
				b.WriteString(src[start:j])
				i = j
				continue
			}
		}
		// Normal string literal "..."
		if c == '"' {
			b.WriteByte(c)
			i++
			for i < n {
				ch := src[i]
				b.WriteByte(ch)
				i++
				if ch == '\\' && i < n {
					b.WriteByte(src[i])
					i++
					continue
				}
				if ch == '"' {
					break
				}
			}
			continue
		}
		// Char literal 'x' or '\n' (avoid eating Rust lifetimes like 'a or 'static)
		if c == '\'' && i+1 < n {
			if src[i+1] == '\\' {
				b.WriteByte(c)
				i++
				for i < n {
					ch := src[i]
					b.WriteByte(ch)
					i++
					if ch == '\\' && i < n {
						b.WriteByte(src[i])
						i++
						continue
					}
					if ch == '\'' || ch == '\n' {
						break
					}
				}
				continue
			}
			if i+2 < n && src[i+2] == '\'' && src[i+1] != '\n' {
				b.WriteString(src[i : i+3])
				i += 3
				continue
			}
		}
		// Line comment //
		if c == '/' && i+1 < n && src[i+1] == '/' {
			for i < n && src[i] != '\n' {
				b.WriteByte(' ')
				i++
			}
			continue
		}
		// Nested block comment /* ... */
		if c == '/' && i+1 < n && src[i+1] == '*' {
			depth := 1
			b.WriteString("  ")
			i += 2
			for i < n && depth > 0 {
				if src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					b.WriteString("  ")
					i += 2
					continue
				}
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					b.WriteString("  ")
					i += 2
					continue
				}
				if src[i] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
				i++
			}
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func isRustIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func hasRustCrate(masked, crate string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(crate) + `\b`)
	return re.MatchString(masked)
}

// ---------------------------------------------------------------------------
// Main Rust Source Analyzer
// ---------------------------------------------------------------------------

type rustTonicImpl struct {
	protoService string
	methodPascal string
	location     string
}

type rustRoute struct {
	method string
	path   string
	line   int
}

type rustStringVal struct {
	literal  string
	envVar   string
	urlPath  string // path portion when derived from format!("http://{env_var}/path")
	urlHost  string // host when known (e.g. from default value of env var)
	dynamic  bool
}

var (
	reRustEnvVar       = regexp.MustCompile(`(?:(?:std::)?env::var(?:_os)?|option_env!)\(\s*"([A-Z][A-Z0-9_]{1,})"\s*\)`)
	reRustLetBind      = regexp.MustCompile(`(?m)^[ \t]*(?:let\s+(?:mut\s+)?|const\s+|static\s+)([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*([^;]+);`)
	reRustUnwrapOrLit  = regexp.MustCompile(`\.unwrap_or(?:_else)?\(\s*(?:\|[^|]*\|\s*)?(?:String::from\(\s*)?"([^"]+)"`)
	reRustFormatCall   = regexp.MustCompile(`^format!\s*\(`)
	reRustTonicAddSvc  = regexp.MustCompile(`\.add_service\s*\(`)
	reRustServerNew    = regexp.MustCompile(`\b([A-Z][A-Za-z0-9_]*)Server::new\b`)
	reRustTonicImpl    = regexp.MustCompile(`impl\s+(?:[a-zA-Z0-9_]+::)*([A-Z][A-Za-z0-9_]*)\s+for\s+[A-Za-z0-9_<>,\s]+?\{`)
	reRustAsyncFn      = regexp.MustCompile(`(?m)^[ \t]*(?:pub\s+)?async\s+fn\s+([a-z][a-z0-9_]*)\s*\(`)
)

func analyzeRustSource(sig *codeSignals, relPath, content string) {
	masked := maskRustComments(content)

	// 1. Extract env::var("KEY") / std::env::var("KEY") / option_env!("KEY")
	for _, m := range reRustEnvVar.FindAllStringSubmatch(masked, -1) {
		k := m[1]
		if k != "" && !ignoredEnvVars[k] {
			sig.envVars[k] = true
			checkEnvKeyAndValue(sig, k, "")
		}
	}

	// 2. Collect local string / env / format! bindings for HTTP client & URL resolution
	bindings := collectRustStringBindings(masked)

	// 3. actix-web routes (strictly gated on actix_web)
	if hasRustCrate(masked, "actix_web") {
		extractActixRoutes(sig, relPath, masked)
	}

	// 4. axum routes (strictly gated on axum)
	if hasRustCrate(masked, "axum") {
		extractAxumRoutes(sig, relPath, masked)
	}

	// 5. tonic gRPC server registrations & trait impls (gated on tonic)
	if hasRustCrate(masked, "tonic") {
		extractTonicServer(sig, relPath, masked)
	}

	// 6. reqwest / awc HTTP clients (strictly gated on reqwest / awc + typed/constructed receiver)
	hasReqwest := hasRustCrate(masked, "reqwest")
	hasAWC := hasRustCrate(masked, "awc")
	if hasReqwest || hasAWC {
		extractRustHTTPClients(sig, relPath, masked, hasReqwest, hasAWC, bindings)
	}

	// 7. Connection URIs & URLs
	scanURIsAndURLs(sig, masked)
}

func collectRustStringBindings(masked string) map[string]rustStringVal {
	bindings := map[string]rustStringVal{}
	for pass := range 2 {
		for _, m := range reRustLetBind.FindAllStringSubmatch(masked, -1) {
			name := m[1]
			rhs := strings.TrimSpace(m[2])
			val := parseRustStringExpr(rhs, bindings)
			if pass == 0 {
				if prev, exists := bindings[name]; exists && prev != val {
					bindings[name] = rustStringVal{dynamic: true}
				} else {
					bindings[name] = val
				}
			} else if !val.dynamic && (bindings[name].dynamic || (bindings[name].literal == "" && bindings[name].envVar == "" && bindings[name].urlPath == "")) {
				bindings[name] = val
			}
		}
	}
	return bindings
}

func parseRustStringExpr(rhs string, bindings map[string]rustStringVal) rustStringVal {
	s := strings.TrimSpace(rhs)
	// Strip trailing ? / .to_string() / .to_owned() / .as_str() / .clone() / &
	s = strings.TrimPrefix(s, "&")
	s = strings.TrimSpace(s)

	if lit, ok := parseRustLiteral(s); ok {
		return rustStringVal{literal: lit}
	}

	// env::var("KEY") with optional .unwrap_or("default") / .unwrap_or_else(|_| "default".into())
	if em := reRustEnvVar.FindStringSubmatch(s); em != nil {
		key := em[1]
		defVal := ""
		if dm := reRustUnwrapOrLit.FindStringSubmatch(s); dm != nil {
			defVal = dm[1]
		}
		return rustStringVal{literal: defVal, envVar: key}
	}

	// format!("...", args...)
	if loc := reRustFormatCall.FindStringIndex(s); loc != nil {
		argStr, _ := extractBalancedParens(s, loc[1]-1)
		if argStr != "" {
			return parseRustFormatExpr(argStr, bindings)
		}
	}

	// Simple variable reference (stripping .as_str(), .clone(), .to_string())
	ident := strings.TrimSpace(s)
	for _, suf := range []string{".as_str()", ".clone()", ".to_string()", ".to_owned()", ".into()"} {
		ident = strings.TrimSuffix(ident, suf)
	}
	ident = strings.TrimSpace(ident)
	if b, ok := bindings[ident]; ok {
		return b
	}
	return rustStringVal{dynamic: true}
}

func parseRustLiteral(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, suf := range []string{".to_string()", ".to_owned()", ".into()"} {
		s = strings.TrimSuffix(s, suf)
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "String::from(") && strings.HasSuffix(s, ")") {
		s = strings.TrimSpace(s[len("String::from(") : len(s)-1])
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		inner := s[1 : len(s)-1]
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' {
				i++
				continue
			}
			if inner[i] == '"' {
				return "", false
			}
		}
		return inner, true
	}
	return "", false
}

var reRustFormatPlaceholder = regexp.MustCompile(`\{([A-Za-z0-9_]*)(?::[^}]*)?\}`)

// parseRustFormatExpr parses `format!("http://{}/getquote", quote_addr)` or
// `format!("http://{quote_addr}/getquote")` or `format!("{}/v1/items/{}", base_url, id)`.
func parseRustFormatExpr(argStr string, bindings map[string]rustStringVal) rustStringVal {
	args := splitTopLevelArgs(argStr)
	if len(args) == 0 {
		return rustStringVal{dynamic: true}
	}
	tpl, ok := parseRustLiteral(args[0])
	if !ok {
		return rustStringVal{dynamic: true}
	}
	posArgs := args[1:]
	posIdx := 0

	// Resolve each placeholder in the template.
	var parts []string
	var envVar string
	var hostFromOrigin string
	last := 0
	isOriginPlaceholder := func(start int) bool {
		prefix := tpl[:start]
		return prefix == "" || prefix == "http://" || prefix == "https://"
	}

	for _, loc := range reRustFormatPlaceholder.FindAllStringSubmatchIndex(tpl, -1) {
		parts = append(parts, tpl[last:loc[0]])
		capturedName := tpl[loc[2]:loc[3]]
		var argExpr string
		if capturedName != "" && !isDigits(capturedName) {
			argExpr = capturedName
		} else if posIdx < len(posArgs) {
			argExpr = posArgs[posIdx]
			posIdx++
		}
		b := rustStringVal{dynamic: true}
		if argExpr != "" {
			b = parseRustStringExpr(argExpr, bindings)
		}

		if isOriginPlaceholder(loc[0]) {
			if b.envVar != "" {
				envVar = b.envVar
				if b.literal != "" {
					// Default value like "quotes:8080" or "http://quotes:8080"
					def := b.literal
					if tpl[:loc[0]] != "" && (strings.HasPrefix(def, "http://") || strings.HasPrefix(def, "https://")) {
						def = strings.TrimPrefix(strings.TrimPrefix(def, "https://"), "http://")
					}
					parts = append(parts, def)
					hostFromOrigin = def
				} else {
					// Pure env var origin with no literal default: drop scheme/origin so we keep the path!
					parts = nil
				}
			} else if b.literal != "" {
				parts = append(parts, b.literal)
			} else {
				// Dynamic origin -> cannot determine target host or env
				return rustStringVal{dynamic: true}
			}
		} else {
			if b.literal != "" && !strings.ContainsAny(b.literal, " \t\r\n") {
				parts = append(parts, b.literal)
			} else {
				parts = append(parts, "{}")
			}
		}
		last = loc[1]
	}
	parts = append(parts, tpl[last:])
	built := strings.Join(parts, "")

	if envVar != "" {
		if strings.HasPrefix(built, "http://") || strings.HasPrefix(built, "https://") {
			return rustStringVal{literal: built, envVar: envVar, urlHost: hostFromOrigin}
		}
		if strings.HasPrefix(built, "/") {
			return rustStringVal{envVar: envVar, urlPath: built}
		}
		return rustStringVal{dynamic: true}
	}
	if strings.HasPrefix(built, "http://") || strings.HasPrefix(built, "https://") || strings.HasPrefix(built, "/") {
		return rustStringVal{literal: built}
	}
	return rustStringVal{dynamic: true}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Actix-Web Route Extraction
// ---------------------------------------------------------------------------

var (
	reActixAttr      = regexp.MustCompile(`#\[\s*(?:actix_web::)?(get|post|put|delete|patch|head|options)\s*\(\s*"([^"]+)"`)
	reActixRouteAttr = regexp.MustCompile(`#\[\s*(?:actix_web::)?route\s*\(\s*"([^"]+)"([^]]*)\]`)
	reActixMethodKV  = regexp.MustCompile(`method\s*=\s*"(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)"`)
	reRustFnAfter    = regexp.MustCompile(`^(?:\s*#\[[^\]]*\]\s*)*(?:\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\s*\()`)
	reActixScope     = regexp.MustCompile(`(?:actix_web::)?web::scope\s*\(\s*"([^"]+)"\s*\)`)
	reActixResource  = regexp.MustCompile(`(?:actix_web::)?web::resource\s*\(\s*"([^"]+)"\s*\)`)
	reActixRouteCall = regexp.MustCompile(`\.route\s*\(`)
	reActixWebMethod = regexp.MustCompile(`(?:actix_web::)?web::(get|post|put|delete|patch|head|options)\s*\(\s*\)`)
)

func extractActixRoutes(sig *codeSignals, relPath, masked string) {
	// 1. Collect attribute macros #[get("/path")] async fn handler(...)
	attrByFn := map[string][]rustRoute{}
	var unmounted []rustRoute
	mountedFns := map[string]bool{}

	for _, loc := range reActixAttr.FindAllStringSubmatchIndex(masked, -1) {
		method := strings.ToUpper(masked[loc[2]:loc[3]])
		routePath := masked[loc[4]:loc[5]]
		line := lineOfOffset(masked, loc[0])
		r := rustRoute{method: method, path: routePath, line: line}
		// Find closing `]` of attribute, then check following fn declaration
		if closeBr := strings.IndexByte(masked[loc[1]:], ']'); closeBr >= 0 {
			after := masked[loc[1]+closeBr+1:]
			if fm := reRustFnAfter.FindStringSubmatch(after); fm != nil {
				attrByFn[fm[1]] = append(attrByFn[fm[1]], r)
				continue
			}
		}
		unmounted = append(unmounted, r)
	}

	for _, loc := range reActixRouteAttr.FindAllStringSubmatchIndex(masked, -1) {
		routePath := masked[loc[2]:loc[3]]
		rest := masked[loc[4]:loc[5]]
		line := lineOfOffset(masked, loc[0])
		methods := []string{}
		for _, mm := range reActixMethodKV.FindAllStringSubmatch(rest, -1) {
			methods = append(methods, mm[1])
		}
		if len(methods) == 0 {
			continue
		}
		fnName := ""
		if fm := reRustFnAfter.FindStringSubmatch(masked[loc[1]:]); fm != nil {
			fnName = fm[1]
		}
		for _, m := range methods {
			r := rustRoute{method: m, path: routePath, line: line}
			if fnName != "" {
				attrByFn[fnName] = append(attrByFn[fnName], r)
			} else {
				unmounted = append(unmounted, r)
			}
		}
	}

	// Track byte ranges consumed by web::scope(...) so outer .route() scan doesn't double-emit them.
	type byteSpan struct{ start, end int }
	var scopeSpans []byteSpan
	inSpan := func(off int) bool {
		for _, sp := range scopeSpans {
			if off >= sp.start && off < sp.end {
				return true
			}
		}
		return false
	}

	// 2. Recursively scan web::scope("/prefix") chains
	var scanScope func(src string, baseOffset int, prefix string)
	scanScope = func(src string, baseOffset int, prefix string) {
		pos := 0
		for pos < len(src) {
			loc := reActixScope.FindStringSubmatchIndex(src[pos:])
			if loc == nil {
				break
			}
			absStart := pos + loc[0]
			scopePrefix := joinRustPath(prefix, src[pos+loc[2]:pos+loc[3]])
			chainEnd := findRustMethodChainEnd(src, pos+loc[1])
			chain := src[pos+loc[1] : chainEnd]
			if prefix == "" {
				scopeSpans = append(scopeSpans, byteSpan{baseOffset + absStart, baseOffset + chainEnd})
			}

			// Walk chained calls `.route(...)` / `.service(...)` on this scope.
			walkActixChain(chain, baseOffset+pos+loc[1], scopePrefix, masked, attrByFn, mountedFns, sig, relPath, scanScope)
			pos = chainEnd
		}
	}
	scanScope(masked, 0, "")

	// 3. Emit standalone (non-scoped) .route("/path", web::get().to(...)) calls
	for _, loc := range reActixRouteCall.FindAllStringIndex(masked, -1) {
		if inSpan(loc[0]) {
			continue
		}
		argStr, _ := extractBalancedParens(masked, loc[1]-1)
		if argStr == "" {
			continue
		}
		args := splitTopLevelArgs(argStr)
		if len(args) < 2 {
			continue
		}
		routePath, ok := parseRustLiteral(args[0])
		if !ok {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		for _, mm := range reActixWebMethod.FindAllStringSubmatch(args[1], -1) {
			sig.addRoute(strings.ToUpper(mm[1]), normalizeRustPath(routePath), relPath, line)
		}
	}

	// 4. Emit standalone web::resource("/path").route(web::get()...) outside scopes
	for _, loc := range reActixResource.FindAllStringSubmatchIndex(masked, -1) {
		if inSpan(loc[0]) {
			continue
		}
		resPath := masked[loc[2]:loc[3]]
		chainEnd := findRustMethodChainEnd(masked, loc[1])
		chain := masked[loc[1]:chainEnd]
		for _, rl := range reActixRouteCall.FindAllStringIndex(chain, -1) {
			argStr, _ := extractBalancedParens(chain, rl[1]-1)
			line := lineOfOffset(masked, loc[1]+rl[0])
			for _, mm := range reActixWebMethod.FindAllStringSubmatch(argStr, -1) {
				sig.addRoute(strings.ToUpper(mm[1]), normalizeRustPath(resPath), relPath, line)
			}
		}
	}

	// 5. Emit attribute routes that were not mounted inside any web::scope
	for fnName, routes := range attrByFn {
		if mountedFns[fnName] {
			continue
		}
		for _, r := range routes {
			sig.addRoute(r.method, normalizeRustPath(r.path), relPath, r.line)
		}
	}
	for _, r := range unmounted {
		sig.addRoute(r.method, normalizeRustPath(r.path), relPath, r.line)
	}
}

func walkActixChain(
	chain string,
	chainBaseOffset int,
	prefix string,
	fullMasked string,
	attrByFn map[string][]rustRoute,
	mountedFns map[string]bool,
	sig *codeSignals,
	relPath string,
	scanScope func(src string, baseOffset int, prefix string),
) {
	i := 0
	for i < len(chain) {
		for i < len(chain) && (chain[i] == ' ' || chain[i] == '\t' || chain[i] == '\n' || chain[i] == '\r') {
			i++
		}
		if i >= len(chain) || chain[i] != '.' {
			break
		}
		i++ // skip '.'
		nameStart := i
		for i < len(chain) && isRustIdentChar(chain[i]) {
			i++
		}
		method := chain[nameStart:i]
		for i < len(chain) && (chain[i] == ' ' || chain[i] == '\t' || chain[i] == '\n' || chain[i] == '\r') {
			i++
		}
		if i >= len(chain) || chain[i] != '(' {
			break
		}
		argStr, closeIdx := extractBalancedParens(chain, i)
		if closeIdx < 0 {
			break
		}
		callLine := lineOfOffset(fullMasked, chainBaseOffset+nameStart)
		switch method {
		case "route":
			args := splitTopLevelArgs(argStr)
			if len(args) >= 2 {
				if sub, ok := parseRustLiteral(args[0]); ok {
					full := joinRustPath(prefix, sub)
					for _, mm := range reActixWebMethod.FindAllStringSubmatch(args[1], -1) {
						sig.addRoute(strings.ToUpper(mm[1]), normalizeRustPath(full), relPath, callLine)
					}
				}
			}
		case "service":
			trimmed := strings.TrimSpace(argStr)
			if reActixScope.MatchString(trimmed) {
				scanScope(argStr, chainBaseOffset+i+1, prefix)
			} else if rm := reActixResource.FindStringSubmatchIndex(trimmed); rm != nil {
				resPath := joinRustPath(prefix, trimmed[rm[2]:rm[3]])
				resChain := trimmed[rm[1]:]
				for _, rl := range reActixRouteCall.FindAllStringIndex(resChain, -1) {
					rArgs, _ := extractBalancedParens(resChain, rl[1]-1)
					for _, mm := range reActixWebMethod.FindAllStringSubmatch(rArgs, -1) {
						sig.addRoute(strings.ToUpper(mm[1]), normalizeRustPath(resPath), relPath, callLine)
					}
				}
			} else {
				// .service(handler_fn) or .service(handlers::handler_fn)
				fnName := trimmed
				if idx := strings.LastIndex(fnName, "::"); idx >= 0 {
					fnName = fnName[idx+2:]
				}
				if routes, ok := attrByFn[fnName]; ok {
					mountedFns[fnName] = true
					for _, r := range routes {
						sig.addRoute(r.method, normalizeRustPath(joinRustPath(prefix, r.path)), relPath, r.line)
					}
				}
			}
		}
		i = closeIdx + 1
	}
}

// findRustMethodChainEnd scans chained `.method(...)` calls starting at start
// and returns the index right after the final `)` of the chain.
func findRustMethodChainEnd(src string, start int) int {
	i := start
	for i < len(src) {
		j := i
		for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
			j++
		}
		if j >= len(src) || src[j] != '.' {
			return i
		}
		j++
		for j < len(src) && isRustIdentChar(src[j]) {
			j++
		}
		// Optional turbofish ::<...>
		if j+2 < len(src) && src[j] == ':' && src[j+1] == ':' && src[j+2] == '<' {
			depth := 0
			for j < len(src) {
				if src[j] == '<' {
					depth++
				} else if src[j] == '>' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
		}
		for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
			j++
		}
		if j >= len(src) || src[j] != '(' {
			return i
		}
		_, closeIdx := extractBalancedParens(src, j)
		if closeIdx < 0 {
			return i
		}
		i = closeIdx + 1
	}
	return i
}

// ---------------------------------------------------------------------------
// Axum Route Extraction (.route + .nest + .merge)
// ---------------------------------------------------------------------------

var (
	reAxumRouterVar   = regexp.MustCompile(`(?m)\blet\s+(?:mut\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*(?:axum::)?Router::new\s*\(\s*\)`)
	reAxumRouterNew   = regexp.MustCompile(`\b(?:axum::)?Router::new\s*\(\s*\)`)
	reAxumFnReturns   = regexp.MustCompile(`(?m)\bfn\s+([A-Za-z_][A-Za-z0-9_]*)\s*\([^)]*\)\s*->\s*(?:axum::)?Router\b[^{]*\{`)
	reAxumRoutingVerb = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:(?:axum::)?routing::)?(get|post|put|delete|patch|head|options)\s*\(`)
)

type axumRouterDef struct {
	routes []rustRoute
	nests  []axumNestRef
	merges []string
}

type axumNestRef struct {
	prefix string
	target string
}

func extractAxumRoutes(sig *codeSignals, relPath, masked string) {
	namedRouters := map[string]*axumRouterDef{}
	var rootRouters []*axumRouterDef

	// Track spans already consumed by named Router::new() chains or fn -> Router bodies.
	type span struct{ start, end int }
	var consumed []span
	isConsumed := func(off int) bool {
		for _, sp := range consumed {
			if off >= sp.start && off < sp.end {
				return true
			}
		}
		return false
	}

	// 1. Named local router variables: let api = Router::new().route(...).nest(...);
	for _, loc := range reAxumRouterVar.FindAllStringSubmatchIndex(masked, -1) {
		varName := masked[loc[2]:loc[3]]
		chainEnd := findRustMethodChainEnd(masked, loc[1])
		consumed = append(consumed, span{loc[0], chainEnd})
		def := parseAxumChain(masked[loc[1]:chainEnd], loc[1], masked)
		namedRouters[varName] = def
	}

	// 2. Helper functions returning Router: fn items_router() -> Router { Router::new().route(...) }
	for _, loc := range reAxumFnReturns.FindAllStringSubmatchIndex(masked, -1) {
		fnName := masked[loc[2]:loc[3]]
		bodyEnd := findMatchingBrace(masked, loc[1]-1)
		if bodyEnd < 0 {
			continue
		}
		body := masked[loc[1]:bodyEnd]
		if rnLoc := reAxumRouterNew.FindStringIndex(body); rnLoc != nil {
			absStart := loc[1] + rnLoc[0]
			if !isConsumed(absStart) {
				chainEnd := findRustMethodChainEnd(masked, loc[1]+rnLoc[1])
				consumed = append(consumed, span{absStart, chainEnd})
				def := parseAxumChain(masked[loc[1]+rnLoc[1]:chainEnd], loc[1]+rnLoc[1], masked)
				namedRouters[fnName] = def
			}
		}
	}

	// 3. Remaining Router::new() chains (e.g. direct return / axum::serve(..., Router::new()...))
	for _, loc := range reAxumRouterNew.FindAllStringIndex(masked, -1) {
		if isConsumed(loc[0]) {
			continue
		}
		chainEnd := findRustMethodChainEnd(masked, loc[1])
		consumed = append(consumed, span{loc[0], chainEnd})
		def := parseAxumChain(masked[loc[1]:chainEnd], loc[1], masked)
		rootRouters = append(rootRouters, def)
	}

	// Determine which named routers are nested/merged into another router.
	referenced := map[string]bool{}
	markRefs := func(def *axumRouterDef) {
		for _, n := range def.nests {
			if _, ok := namedRouters[n.target]; ok {
				referenced[n.target] = true
			}
		}
		for _, m := range def.merges {
			if _, ok := namedRouters[m]; ok {
				referenced[m] = true
			}
		}
	}
	for _, def := range namedRouters {
		markRefs(def)
	}
	for _, def := range rootRouters {
		markRefs(def)
	}

	// Expand and emit routes from all top-level routers (unreferenced named routers + anonymous roots).
	var emitRouter func(def *axumRouterDef, prefix string, depth int)
	emitRouter = func(def *axumRouterDef, prefix string, depth int) {
		if def == nil || depth > 8 {
			return
		}
		for _, r := range def.routes {
			sig.addRoute(r.method, normalizeRustPath(joinRustPath(prefix, r.path)), relPath, r.line)
		}
		for _, n := range def.nests {
			if sub, ok := namedRouters[n.target]; ok {
				emitRouter(sub, joinRustPath(prefix, n.prefix), depth+1)
			}
		}
		for _, m := range def.merges {
			if sub, ok := namedRouters[m]; ok {
				emitRouter(sub, prefix, depth+1)
			}
		}
	}

	for _, name := range sortedKeys(namedRouters) {
		if referenced[name] {
			continue
		}
		emitRouter(namedRouters[name], "", 0)
	}
	for _, def := range rootRouters {
		emitRouter(def, "", 0)
	}
}

func parseAxumChain(chain string, baseOffset int, fullMasked string) *axumRouterDef {
	def := &axumRouterDef{}
	i := 0
	for i < len(chain) {
		for i < len(chain) && (chain[i] == ' ' || chain[i] == '\t' || chain[i] == '\n' || chain[i] == '\r') {
			i++
		}
		if i >= len(chain) || chain[i] != '.' {
			break
		}
		i++
		nameStart := i
		for i < len(chain) && isRustIdentChar(chain[i]) {
			i++
		}
		method := chain[nameStart:i]
		for i < len(chain) && (chain[i] == ' ' || chain[i] == '\t' || chain[i] == '\n' || chain[i] == '\r') {
			i++
		}
		if i >= len(chain) || chain[i] != '(' {
			break
		}
		argStr, closeIdx := extractBalancedParens(chain, i)
		if closeIdx < 0 {
			break
		}
		line := lineOfOffset(fullMasked, baseOffset+nameStart)

		switch method {
		case "route":
			args := splitTopLevelArgs(argStr)
			if len(args) >= 2 {
				if p, ok := parseRustLiteral(args[0]); ok {
					// Match chained verbs: get(h1).post(h2).put(h3).delete(h4)
					for _, vm := range reAxumRoutingVerb.FindAllStringSubmatch(args[1], -1) {
						def.routes = append(def.routes, rustRoute{
							method: strings.ToUpper(vm[1]),
							path:   p,
							line:   line,
						})
					}
				}
			}
		case "nest", "nest_service":
			args := splitTopLevelArgs(argStr)
			if len(args) >= 2 {
				if prefix, ok := parseRustLiteral(args[0]); ok {
					subExpr := strings.TrimSpace(args[1])
					// Inline Router::new()... inside .nest("/prefix", Router::new().route(...))
					if rnLoc := reAxumRouterNew.FindStringIndex(subExpr); rnLoc != nil {
						subChainEnd := findRustMethodChainEnd(subExpr, rnLoc[1])
						subBase := baseOffset + i + 1 + strings.Index(argStr, subExpr) + rnLoc[1]
						inlineDef := parseAxumChain(subExpr[rnLoc[1]:subChainEnd], subBase, fullMasked)
						for _, r := range inlineDef.routes {
							def.routes = append(def.routes, rustRoute{
								method: r.method,
								path:   joinRustPath(prefix, r.path),
								line:   r.line,
							})
						}
						for _, n := range inlineDef.nests {
							def.nests = append(def.nests, axumNestRef{
								prefix: joinRustPath(prefix, n.prefix),
								target: n.target,
							})
						}
					} else {
						target := strings.TrimSuffix(subExpr, "()")
						if idx := strings.LastIndex(target, "::"); idx >= 0 {
							target = target[idx+2:]
						}
						target = strings.TrimSpace(target)
						if reSimpleIdent.MatchString(target) {
							def.nests = append(def.nests, axumNestRef{prefix: prefix, target: target})
						}
					}
				}
			}
		case "merge":
			args := splitTopLevelArgs(argStr)
			if len(args) >= 1 {
				subExpr := strings.TrimSpace(args[0])
				if rnLoc := reAxumRouterNew.FindStringIndex(subExpr); rnLoc != nil {
					subChainEnd := findRustMethodChainEnd(subExpr, rnLoc[1])
					subBase := baseOffset + i + 1 + strings.Index(argStr, subExpr) + rnLoc[1]
					inlineDef := parseAxumChain(subExpr[rnLoc[1]:subChainEnd], subBase, fullMasked)
					def.routes = append(def.routes, inlineDef.routes...)
					def.nests = append(def.nests, inlineDef.nests...)
				} else {
					target := strings.TrimSuffix(subExpr, "()")
					if idx := strings.LastIndex(target, "::"); idx >= 0 {
						target = target[idx+2:]
					}
					target = strings.TrimSpace(target)
					if reSimpleIdent.MatchString(target) {
						def.merges = append(def.merges, target)
					}
				}
			}
		}
		i = closeIdx + 1
	}
	return def
}

func findMatchingBrace(src string, openIdx int) int {
	if openIdx < 0 || openIdx >= len(src) || src[openIdx] != '{' {
		return -1
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		if src[i] == '"' {
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '"' {
					break
				}
				i++
			}
			continue
		}
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

var reRustWildcardParam = regexp.MustCompile(`/\*([A-Za-z_][A-Za-z0-9_]*)`)

func normalizeRustPath(p string) string {
	p = reRustWildcardParam.ReplaceAllString(p, "/{$1}")
	return normalizeRoutePath(p)
}

func joinRustPath(prefix, sub string) string {
	prefix = strings.TrimSpace(prefix)
	sub = strings.TrimSpace(sub)
	if prefix == "" || prefix == "/" {
		if !strings.HasPrefix(sub, "/") {
			return "/" + sub
		}
		return sub
	}
	if sub == "" || sub == "/" {
		if !strings.HasPrefix(prefix, "/") {
			return "/" + prefix
		}
		return prefix
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(sub, "/")
}

// ---------------------------------------------------------------------------
// Tonic gRPC Server & Client Extraction
// ---------------------------------------------------------------------------

func extractTonicServer(sig *codeSignals, relPath, masked string) {
	// 1. .add_service(OrderServiceServer::new(...))
	for _, loc := range reRustTonicAddSvc.FindAllStringIndex(masked, -1) {
		argStr, _ := extractBalancedParens(masked, loc[1]-1)
		if sm := reRustServerNew.FindStringSubmatch(argStr); sm != nil {
			key := "GRPC " + sm[1]
			if !sig.routes[key] {
				sig.routes[key] = true
				sig.locations[key] = fmt.Sprintf("%s:%d", relPath, lineOfOffset(masked, loc[0]))
			}
		}
	}

	// 2. impl OrderService for MyOrderService { async fn get_order(...) ... }
	for _, loc := range reRustTonicImpl.FindAllStringSubmatchIndex(masked, -1) {
		traitName := masked[loc[2]:loc[3]]
		// Skip standard library / framework traits.
		if isStandardRustTrait(traitName) {
			continue
		}
		openBrace := loc[1] - 1
		closeBrace := findMatchingBrace(masked, openBrace)
		if closeBrace < 0 {
			continue
		}
		body := masked[openBrace+1 : closeBrace]
		// Only consider impl blocks that look like tonic service impls (contain tonic::Request or tonic::Response or #[tonic::async_trait])
		before := masked[max(0, loc[0]-64):loc[0]]
		if !strings.Contains(body, "tonic::") && !strings.Contains(body, "Request<") && !strings.Contains(body, "Response<") && !strings.Contains(before, "async_trait") {
			continue
		}
		for _, fnLoc := range reRustAsyncFn.FindAllStringSubmatchIndex(body, -1) {
			methodSnake := body[fnLoc[2]:fnLoc[3]]
			methodPascal := snakeToPascal(methodSnake)
			if methodPascal == "" {
				continue
			}
			line := lineOfOffset(masked, openBrace+1+fnLoc[0])
			sig.rustTonicImpls = append(sig.rustTonicImpls, rustTonicImpl{
				protoService: traitName,
				methodPascal: methodPascal,
				location:     fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}
}

func resolveRustTonicImpls(appServices []*serviceRecord, signalsBySvc map[string]*codeSignals, specs []AutoDetectSpec) {
	// Index proto operations by short service name -> lowercase method -> canonical full opKey.
	type protoKey struct{ shortSvc, lowerMethod string }
	protoOps := map[protoKey]string{}
	protoOpsBySvc := map[string]map[protoKey]string{}

	for _, sp := range specs {
		if sp.Protocol != domain.ProtocolGRPC {
			continue
		}
		parsed, err := grpcengine.New().Parse(sp.Content)
		if err != nil {
			continue
		}
		for _, op := range parsed.Operations {
			full, method, ok := strings.Cut(op.Key, "/")
			if !ok || method == "" {
				continue
			}
			shortSvc := full[strings.LastIndexByte(full, '.')+1:]
			pk := protoKey{shortSvc, strings.ToLower(method)}
			protoOps[pk] = op.Key
			if protoOpsBySvc[sp.ServiceName] == nil {
				protoOpsBySvc[sp.ServiceName] = map[protoKey]string{}
			}
			protoOpsBySvc[sp.ServiceName][pk] = op.Key
		}
	}

	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		if sig == nil || len(sig.rustTonicImpls) == 0 {
			continue
		}
		for _, impl := range sig.rustTonicImpls {
			pk := protoKey{impl.protoService, strings.ToLower(impl.methodPascal)}
			opKey := protoOpsBySvc[rec.name][pk]
			if opKey == "" {
				opKey = protoOps[pk]
			}
			if opKey == "" {
				continue
			}
			if !sig.routes[opKey] {
				sig.routes[opKey] = true
				sig.locations[opKey] = impl.location
			}
		}
	}
}

func isStandardRustTrait(name string) bool {
	switch name {
	case "Default", "Clone", "Copy", "Debug", "Display", "Drop", "From", "Into", "TryFrom", "TryInto",
		"PartialEq", "Eq", "PartialOrd", "Ord", "Hash", "Send", "Sync", "Unpin", "Iterator", "IntoIterator",
		"Future", "Stream", "Sink", "Read", "Write", "Error", "Serialize", "Deserialize", "FromRequest",
		"IntoResponse", "Layer", "Service":
		return true
	}
	return false
}

func snakeToPascal(s string) string {
	var b strings.Builder
	upperNext := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			upperNext = true
			continue
		}
		if upperNext && c >= 'a' && c <= 'z' {
			b.WriteByte(c - ('a' - 'A'))
		} else {
			b.WriteByte(c)
		}
		upperNext = false
	}
	return b.String()
}

// grpcRustCalls extracts tonic gRPC client RPC calls from a Rust file.
// Called from grpcCalls.observe when ext == ".rs".
var (
	reRustGRPCClientCtor = regexp.MustCompile(`\blet\s+(?:mut\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*(?:[a-zA-Z0-9_]+::)*([A-Z][A-Za-z0-9_]*)Client::(?:connect|new|with_interceptor)\s*\(`)
	reRustGRPCClientType = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*(?:&(?:mut\s+)?)?(?:[a-zA-Z0-9_]+::)*([A-Z][A-Za-z0-9_]*)Client\s*<`)
	reRustGRPCMethodCall = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.([a-z][a-z0-9_]*)\s*\(`)
)

var nonTonicRPCMethods = map[string]bool{
	"connect": true, "new": true, "with_interceptor": true, "clone": true,
	"into_inner": true, "max_decoding_message_size": true, "max_encoding_message_size": true,
	"send_compressed": true, "accept_compressed": true, "ready": true, "poll_ready": true,
}

func grpcRustCalls(src string, record grpcCall) {
	masked := maskRustComments(src)
	if !strings.Contains(masked, "Client") {
		return
	}
	// Gate on tonic or generated Client::connect / Client::with_interceptor / Client<Channel>
	if !hasRustCrate(masked, "tonic") && !strings.Contains(masked, "Client::connect") && !strings.Contains(masked, "Client::with_interceptor") {
		return
	}

	clients := grpcBindings[string]{}
	for _, m := range reRustGRPCClientCtor.FindAllStringSubmatch(masked, -1) {
		varName, svcName := m[1], m[2]
		if !nonGRPCClientNames[strings.ToLower(svcName)] {
			clients.bind(varName, svcName)
		}
	}
	for _, m := range reRustGRPCClientType.FindAllStringSubmatch(masked, -1) {
		varName, svcName := m[1], m[2]
		if !nonGRPCClientNames[strings.ToLower(svcName)] {
			clients.bind(varName, svcName)
		}
	}
	if len(clients) == 0 {
		return
	}

	for _, loc := range reRustGRPCMethodCall.FindAllStringSubmatchIndex(masked, -1) {
		recv := masked[loc[2]:loc[3]]
		methodSnake := masked[loc[4]:loc[5]]
		svcName := clients[recv]
		if svcName == "" || nonTonicRPCMethods[methodSnake] {
			continue
		}
		// Skip if preceded by `.` (chained call on a different object)
		if loc[0] > 0 && masked[loc[0]-1] == '.' {
			continue
		}
		methodPascal := snakeToPascal(methodSnake)
		if methodPascal == "" {
			continue
		}
		record(svcName, methodPascal, lineOfOffset(masked, loc[0]))
	}
}

// ---------------------------------------------------------------------------
// Rust HTTP Clients: reqwest & awc (strictly import + receiver gated)
// ---------------------------------------------------------------------------

var (
	reRustReqwestUseClient = regexp.MustCompile(`\buse\s+(?:reqwest|awc)::(?:[a-zA-Z0-9_]+::)*(?:\{[^}]*\bClient\b[^}]*\}|Client\b)`)
	reRustHTTPClientBind   = regexp.MustCompile(`\blet\s+(?:mut\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*(reqwest::Client|awc::Client|Client)::(?:new|default|builder)\s*\(`)
	reRustHTTPClientParam  = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*(?:&(?:mut\s+)?)?(?:Arc<\s*)?(reqwest::Client|awc::Client|Client)\b`)
	reRustReqwestFreeGet   = regexp.MustCompile(`\breqwest::get\s*\(`)
	reRustInlineClientCall = regexp.MustCompile(`\b(?:reqwest|awc)::Client::(?:new|default)\s*\(\s*\)\.(get|post|put|patch|delete|head)\s*\(`)
	reRustRecvHTTPCall     = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.(get|post|put|patch|delete|head|request)\s*\(`)
	reRustHTTPMethodEnum   = regexp.MustCompile(`\bMethod::(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b`)
)

func extractRustHTTPClients(sig *codeSignals, relPath, masked string, hasReqwest, hasAWC bool, bindings map[string]rustStringVal) {
	bareClientImported := reRustReqwestUseClient.MatchString(masked)

	// Build strict set of variables known to be reqwest::Client or awc::Client.
	httpClients := map[string]bool{}
	for _, m := range reRustHTTPClientBind.FindAllStringSubmatch(masked, -1) {
		varName, typ := m[1], m[2]
		if typ == "Client" && !bareClientImported {
			continue
		}
		httpClients[varName] = true
	}
	for _, m := range reRustHTTPClientParam.FindAllStringSubmatch(masked, -1) {
		varName, typ := m[1], m[2]
		if typ == "Client" && !bareClientImported {
			continue
		}
		httpClients[varName] = true
	}

	emitURL := func(method, urlExpr string, line int) {
		val := parseRustStringExpr(urlExpr, bindings)
		loc := fmt.Sprintf("%s:%d", relPath, line)
		if val.dynamic {
			return
		}
		if val.envVar != "" {
			if val.literal != "" {
				sig.addCall(method, val.literal, val.envVar, loc)
				sig.calledEnvRef[val.envVar] = loc
				return
			}
			if val.urlPath != "" {
				sig.addCall(method, val.urlPath, val.envVar, loc)
				sig.calledEnvRef[val.envVar] = loc
				return
			}
			return
		}
		if val.literal != "" {
			sig.addCall(method, val.literal, "", loc)
		}
	}

	// 1. Free function: reqwest::get(url)
	if hasReqwest {
		for _, loc := range reRustReqwestFreeGet.FindAllStringIndex(masked, -1) {
			argStr, _ := extractBalancedParens(masked, loc[1]-1)
			args := splitTopLevelArgs(argStr)
			if len(args) >= 1 {
				emitURL("GET", args[0], lineOfOffset(masked, loc[0]))
			}
		}
	}

	// 2. Inline constructor chain: reqwest::Client::new().get(url) / awc::Client::default().post(url)
	for _, loc := range reRustInlineClientCall.FindAllStringSubmatchIndex(masked, -1) {
		method := strings.ToUpper(masked[loc[2]:loc[3]])
		argStr, _ := extractBalancedParens(masked, loc[1]-1)
		args := splitTopLevelArgs(argStr)
		if len(args) >= 1 {
			emitURL(method, args[0], lineOfOffset(masked, loc[0]))
		}
	}

	// 3. Tracked client receiver calls: client.get(url), self.client.post(url), client.request(Method::POST, url)
	if len(httpClients) == 0 {
		return
	}
	for _, loc := range reRustRecvHTTPCall.FindAllStringSubmatchIndex(masked, -1) {
		recv := masked[loc[2]:loc[3]]
		if !httpClients[recv] {
			continue
		}
		verb := masked[loc[4]:loc[5]]
		argStr, _ := extractBalancedParens(masked, loc[1]-1)
		args := splitTopLevelArgs(argStr)
		if len(args) == 0 {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		if verb == "request" {
			if len(args) >= 2 {
				if mm := reRustHTTPMethodEnum.FindStringSubmatch(args[0]); mm != nil {
					emitURL(mm[1], args[1], line)
				}
			}
			continue
		}
		emitURL(strings.ToUpper(verb), args[0], line)
	}
}
