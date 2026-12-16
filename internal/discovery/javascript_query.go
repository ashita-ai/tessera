package discovery

// Follow a direct Axios import through an awaited, unmodified response.
// The body location is the access to .data, never .status or .headers.
func jsAxiosRead(path string, tokens []jsToken, i int, args, rest []jsToken, queryHook bool) *ResponseRead {
	if i < 6 || len(args) == 0 || len(rest) == 0 || !startsTokens(tokens[i+1:], "(") {
		return nil
	}
	name := tokens[i-5].value
	if !jsName.MatchString(name) || !startsTokens(tokens[i-6:], "const", name, "=", "await", tokens[i-2].value, ".") {
		return nil
	}
	rest = jsNextStatement(rest, tokens[i+2+len(args)].line)
	if !startsTokens(rest, "return", name, ".", "data") || rest[1].line != rest[0].line {
		return nil
	}
	if startsTokens(rest[4:], ".") {
		return jsReadField(path, rest[3].line, rest[5:])
	}
	if startsTokens(rest[4:], "?", ".") {
		return jsReadField(path, rest[3].line, rest[6:])
	}
	if !queryHook || !startsTokens(rest[4:], "}") && !startsTokens(rest[4:], ";", "}") {
		return nil
	}

	// Only an inline query function returning this exact response can
	// connect the consumer's destructured data to the original request.
	constIdx := i - 6
	for j := constIdx; j >= max(5, i-128); j-- {
		if !startsTokens(tokens[j-5:], "const", "{", "data", "}", "=", "useQuery") {
			continue
		}
		argsStart, argsEnd, restStart, ok := jsArgumentsRange(tokens, j+1)
		if !ok {
			return nil
		}
		args, after := tokens[argsStart:argsEnd], tokens[restStart:]
		if len(args) < 2 || !startsTokens(after, ";") || !startsTokens(args, "{") || !startsTokens(args[len(args)-1:], "}") {
			return nil
		}
		var linked, queryKey bool
		for _, span := range jsCallPartRanges(tokens, argsStart+1, argsEnd-1) {
			option := tokens[span[0]:span[1]]
			switch {
			case startsTokens(option, "queryFn", ":", "async", "(", ")", "=", ">", "{", "const"):
				if linked || span[0]+8 != constIdx {
					return nil
				}
				linked = true
			case startsTokens(option, "queryKey", ":", "["):
				if queryKey || !startsTokens(option[len(option)-1:], "]") {
					return nil
				}
				queryKey = true
			default:
				// select, initialData, spreads and unknown options can replace
				// the value. Never join a transformed query to a property.
				return nil
			}
		}
		if linked && queryKey {
			return jsDataRead(path, rest[3].line, after)
		}
		return nil
	}
	return nil
}

// Inspect the first use in the same block. Permit a simple presence or
// early-return guard. Do not traverse other callbacks, aliases, writes or branches.
func jsDataRead(path string, body int, after []jsToken) *ResponseRead {
	after = after[:min(64, len(after))]
	for i := 0; i < len(after); i++ {
		if after[i].literal || after[i].skipped {
			continue
		}
		if startsTokens(after[i:], "if", "(", "data", ")", "{") {
			i += 4
			continue
		}
		if startsTokens(after[i:], "if", "(", "!", "data", ")") {
			if n, ok := jsSkipDataGuard(after[i+5:]); ok {
				i += 4 + n
				continue
			}
			return nil
		}
		switch after[i].value {
		case "{", "}", "if", "for", "function", "class", "while", "?":
			return nil
		case "=":
			if startsTokens(after[i:], "=", ">") {
				return nil
			}
		case "data":
			if i == 0 {
				return nil
			}
			var field []jsToken
			switch {
			case startsTokens(after[i:], "data", "."):
				field = after[i+2:]
			case startsTokens(after[i:], "data", "?", "."):
				field = after[i+3:]
			default:
				return nil
			}
			prev := after[i-1]
			if prev.literal || prev.skipped {
				return nil
			}
			switch prev.value {
			case "return":
				if prev.line != after[i].line {
					return nil
				}
			case "(":
				if i < 2 || after[i-2].literal || after[i-2].skipped || !jsName.MatchString(after[i-2].value) {
					return nil
				}
			case "=":
			default:
				return nil
			}
			return jsReadField(path, body, field)
		}
	}
	return nil
}

// Skip a single early-return guard `if (!data) return ...;` or
// `if (!data) { return ...; }` without touching data or branching via else.
func jsSkipDataGuard(body []jsToken) (int, bool) {
	if len(body) == 0 {
		return 0, false
	}
	var consumed int
	if startsTokens(body, "{") {
		closeIdx := jsFindGuardBlockEnd(body)
		if closeIdx < 2 || !startsTokens(body[1:], "return") || !jsSimpleDataReturn(body[1:closeIdx]) {
			return 0, false
		}
		consumed = closeIdx + 1
		if startsTokens(body[consumed:], ";") {
			consumed++
		}
	} else if startsTokens(body, "return") {
		if len(body) > 1 && startsTokens(body[1:], ";") {
			consumed = 2
		} else if len(body) > 1 && body[1].line > body[0].line {
			consumed = 1
		} else {
			parens, brackets := 0, 0
			for k := 1; k < len(body); k++ {
				if parens == 0 && brackets == 0 {
					if startsTokens(body[k:], ";") {
						consumed = k + 1
						break
					}
					if k > 1 && body[k].line > body[k-1].line {
						consumed = k
						break
					}
				}
				t := body[k]
				if t.literal || t.skipped {
					continue
				}
				switch t.value {
				case "(":
					parens++
				case ")":
					parens--
					if parens < 0 {
						return 0, false
					}
				case "[":
					brackets++
				case "]":
					brackets--
					if brackets < 0 {
						return 0, false
					}
				case "=":
					if startsTokens(body[k:], "=", ">") {
						return 0, false
					}
				case "{", "}", "if", "else", "for", "while", "switch", "try", "catch", "function", "class", "const", "let", "var", "data":
					return 0, false
				}
			}
			if consumed == 0 || parens != 0 || brackets != 0 {
				return 0, false
			}
		}
	} else {
		return 0, false
	}
	if startsTokens(body[consumed:], "else") {
		return 0, false
	}
	return consumed, true
}

func jsSimpleDataReturn(inner []jsToken) bool {
	if len(inner) == 0 || !startsTokens(inner, "return") {
		return false
	}
	if len(inner) > 1 && startsTokens(inner[len(inner)-1:], ";") {
		inner = inner[:len(inner)-1]
	}
	parens, brackets := 0, 0
	for k := 1; k < len(inner); k++ {
		t := inner[k]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			parens--
			if parens < 0 {
				return false
			}
		case "[":
			brackets++
		case "]":
			brackets--
			if brackets < 0 {
				return false
			}
		case "=":
			if startsTokens(inner[k:], "=", ">") {
				return false
			}
		case ";", "{", "}", "if", "else", "for", "while", "switch", "try", "catch", "function", "class", "const", "let", "var", "data":
			return false
		}
	}
	return parens == 0 && brackets == 0
}
