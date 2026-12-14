package discovery

import (
	"strconv"
	"strings"
)

// Aspire uses the same identifiers and fluent argument boundaries as the JS
// call scanner. C# strings, particularly verbatim paths and raw multiline
// literals, require different tokenization. Never infer names from interpolation.
func aspireTokens(src string) []jsToken {
	src = strings.TrimPrefix(src, "\ufeff")
	var tokens []jsToken
	line, conditional := 1, 0
	for i := 0; i < len(src); {
		start := i
		tok := jsToken{line: line}
		switch {
		case src[i] <= ' ':
			i++
		case src[i] == '#' || strings.HasPrefix(src[i:], "//"):
			end, _, _ := strings.Cut(src[i:], "\n")
			if src[i] == '#' {
				fields := strings.Fields(end[1:])
				if len(fields) > 0 {
					switch fields[0] {
					case "if":
						conditional++
					case "endif":
						conditional--
					}
				}
			}
			i += len(end)
		case strings.HasPrefix(src[i:], "/*"):
			n := strings.Index(src[i+2:], "*/")
			if n < 0 {
				return nil
			}
			i += n + 4
		case src[i] == '"' || src[i] == '\'' || strings.HasPrefix(src[i:], `@"`):
			tok.literal = true
			tok.value, i = aspireLiteral(src, i)
			if i <= start {
				return nil
			}
		case jsIdentifier(src[i]):
			for i < len(src) && jsIdentifier(src[i]) {
				i++
			}
			tok.value = src[start:i]
		default:
			i++
			tok.value = src[start:i]
		}
		if conditional == 0 && (tok.literal || tok.value != "") {
			tokens = append(tokens, tok)
		}
		if conditional < 0 || len(tokens) > 65536 {
			return nil
		}
		line += strings.Count(src[start:i], "\n")
	}
	if conditional != 0 {
		return nil
	}
	return tokens
}

func aspireLiteral(src string, start int) (string, int) {
	if strings.HasPrefix(src[start:], `"""`) {
		// A raw string's closing delimiter matches its opening quote count.
		i := start + 3
		for i < len(src) && src[i] == '"' {
			i++
		}
		if n := strings.Index(src[i:], src[start:i]); n >= 0 {
			return "", i + n + i - start
		}
		return "", -1
	}
	if src[start] == '@' {
		for i := start + 2; i < len(src); i++ {
			if src[i] != '"' {
				continue
			}
			if i+1 < len(src) && src[i+1] == '"' {
				i++
				continue
			}
			return strings.ReplaceAll(src[start+2:i], `""`, `"`), i + 1
		}
		return "", -1
	}
	_, end := jsString(src, start, 0)
	value, err := strconv.Unquote(src[start:end])
	if err != nil {
		return "", -1
	}
	if src[start] == '\'' {
		return "", end
	}
	return value, end
}
