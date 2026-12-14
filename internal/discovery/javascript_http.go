package discovery

import (
	"fmt"
	"strings"
)

// This small lexer handles call argument boundaries and template strings. It
// never runs a package manager, a compiler plugin, or a repository script.
type jsToken struct {
	value   string
	line    int
	literal bool
}

func jsString(src string, start, depth int) (string, int) {
	quote := src[start]
	var value strings.Builder
	if depth > 12 {
		return "", len(src)
	}
	for i := start + 1; i < len(src); i++ {
		switch {
		case src[i] == quote:
			return value.String(), i + 1
		case src[i] == '\\' && i+1 < len(src):
			i++
			value.WriteByte(src[i])
		case quote == '`' && strings.HasPrefix(src[i:], "${"):
			begin := i + 2
			level := 1
			i = begin
			for i < len(src) && level > 0 {
				switch src[i] {
				case '"', '\'', '`':
					_, i = jsString(src, i, depth+1)
					continue
				case '{':
					level++
				case '}':
					level--
				}
				i++
			}
			if level != 0 {
				return "", len(src)
			}
			expr := src[begin : i-1]
			if value.Len() == 0 && reJSEnvDot.MatchString(expr) {
				value.WriteString("{" + reJSEnvDot.FindStringSubmatch(expr)[1] + "}")
			} else if strings.Contains(expr, "?${") {
				value.WriteByte('?')
			} else {
				value.WriteString("{}")
			}
			i--
		default:
			value.WriteByte(src[i])
		}
	}
	return "", len(src)
}

func jsIdentifier(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '$'
}

func jsTokens(src string) ([]jsToken, string) {
	var tokens []jsToken
	var masked []byte
	line := 1
	for i := 0; i < len(src); {
		start := i
		t := jsToken{line: line}
		switch {
		case src[i] <= ' ':
			i++
		case strings.HasPrefix(src[i:], "//"):
			if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(src)
			}
			masked = maskComment(src, masked, start, i)
		case strings.HasPrefix(src[i:], "/*"):
			if n := strings.Index(src[i+2:], "*/"); n >= 0 {
				i += n + 4
			} else {
				i = len(src)
			}
			masked = maskComment(src, masked, start, i)
		case src[i] == '"' || src[i] == '\'' || src[i] == '`':
			t.literal = true
			t.value, i = jsString(src, i, 0)
		case jsIdentifier(src[i]):
			for i < len(src) && jsIdentifier(src[i]) {
				i++
			}
			t.value = src[start:i]
		default:
			i++
			t.value = src[start:i]
		}
		if t.literal || t.value != "" {
			tokens = append(tokens, t)
		}
		line += strings.Count(src[start:i], "\n")
	}
	if masked != nil {
		src = string(masked)
	}
	return tokens, src
}

// Recognize request<T>(...), including object and nested generic response types.
func jsArguments(tokens []jsToken) []jsToken {
	if len(tokens) > 512 {
		tokens = tokens[:512]
	}
	if len(tokens) > 0 && tokens[0].value == "<" {
		depth := 1
		tokens = tokens[1:]
		for len(tokens) > 0 && depth > 0 {
			if !tokens[0].literal {
				switch tokens[0].value {
				case "<":
					depth++
				case ">":
					depth--
				}
			}
			tokens = tokens[1:]
		}
	}
	if len(tokens) == 0 || tokens[0].value != "(" {
		return nil
	}
	depth := 0
	for i, t := range tokens {
		if t.literal {
			continue
		}
		switch t.value {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return tokens[1:i]
			}
		}
	}
	return nil
}

// Append one placeholder per nonliteral operand. Stop at the end of
// the URL argument, even when an operand is itself a function call.
func jsConcat(prefix string, args []jsToken) string {
	var b strings.Builder
	b.WriteString(prefix)
	start, depth := 0, 0
	for i, t := range args {
		if depth == 0 && i == start {
			if t.literal {
				b.WriteString(t.value)
			} else {
				b.WriteString("{}")
			}
		}
		if t.literal {
			continue
		}
		switch t.value {
		case "(":
			depth++
		case ")":
			depth--
		case ",":
			if depth == 0 {
				return b.String()
			}
		case "+":
			if depth == 0 {
				start = i + 1
			}
		}
	}
	return b.String()
}

func jsRequest(args []jsToken, method string) (string, string, string) {
	var raw, env string
	depth, objects := 0, 0
	// A wrapper may take a request callback and a path argument. Honor
	// options in that callback while excluding nested headers or bodies.
	readOptions := method == ""
	if readOptions {
		method = "GET"
	}
	for i, t := range args {
		if readOptions && objects == 1 && t.value == "method" && i+2 < len(args) && args[i+1].value == ":" {
			if !args[i+2].literal || !isHTTPMethod(strings.ToUpper(args[i+2].value)) {
				return "", "", ""
			}
			method = strings.ToUpper(args[i+2].value)
		}
		if t.literal {
			if depth == 0 && raw == "" {
				v, key := splitOrigin(t.value)
				if strings.HasPrefix(v, "/") || strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") {
					raw, env = v, key
					// process.env.SERVICE_URL + "/path" and import.meta.env.*
					if i >= 4 && args[i-1].value == "+" && args[i-3].value == "." && args[i-4].value == "env" {
						env = args[i-2].value
					}
					if i+1 < len(args) && args[i+1].value == "+" {
						// Never collapse a dynamic detail path to the collection.
						raw = jsConcat(v, args[i+2:])
					}
				}
			}
			continue
		}
		switch t.value {
		case "{":
			objects++
			depth++
		case "}":
			objects--
			depth--
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		}
	}
	return method, raw, env
}

func analyzeJSHTTP(sig *codeSignals, path, content string) string {
	if !strings.Contains(content, "etch") && !strings.Contains(content, "equest") && !strings.Contains(content, "axios") && !strings.Contains(content, "://") && !strings.Contains(content, ".env") && !reJSRoute.MatchString(content) {
		return content
	}
	tokens, content := jsTokens(content)
	for i, t := range tokens {
		if t.literal {
			continue
		}
		if i >= 2 && tokens[i-1].value == "." && isHTTPMethod(strings.ToUpper(t.value)) {
			switch tokens[i-2].value {
			case "app", "router", "server", "fastify", "hono", "api":
				// A handler body can be long. Only the opening argument
				// is necessary to recognize a literal route registration.
				args := tokens[i+1:]
				if len(args) > 3 && args[0].value == "(" && args[1].literal && args[2].value == "," && !strings.Contains(args[1].value, "{}") {
					sig.addRoute(strings.ToUpper(t.value), args[1].value, path, t.line)
				}
				continue
			}
		}
		var method string
		switch {
		case strings.HasPrefix(t.value, "request") || strings.HasSuffix(t.value, "Request") || strings.HasPrefix(t.value, "fetch"):
		case i >= 2 && tokens[i-1].value == "." && tokens[i-2].value == "axios" && isHTTPMethod(strings.ToUpper(t.value)):
			method = strings.ToUpper(t.value)
		default:
			continue
		}
		args := jsArguments(tokens[i+1:])
		method, raw, env := jsRequest(args, method)
		if raw != "" {
			sig.addCall(method, raw, env, fmt.Sprintf("%s:%d", path, t.line))
		}
	}
	return content
}
