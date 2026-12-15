package discovery

// Follow a direct Axios import through an awaited, unmodified response.
// The body location is the access to .data, never .status or .headers.
func jsAxiosRead(path string, tokens []jsToken, i int, args, rest []jsToken, queryHook bool) *ResponseRead {
	if i < 6 || len(args) == 0 || len(rest) == 0 || tokens[i+1].value != "(" {
		return nil
	}
	name := tokens[i-5].value
	if !jsName.MatchString(name) || !jsSequence(tokens[i-6:], "const", name, "=", "await", tokens[i-2].value, ".") {
		return nil
	}
	rest = jsNextStatement(rest, tokens[i+2+len(args)].line)
	if !jsSequence(rest, "return", name, ".", "data") || rest[1].line != rest[0].line {
		return nil
	}
	if jsSequence(rest[4:], ".") {
		return jsReadField(path, rest[3].line, rest[5:])
	}
	if !queryHook || !jsSequence(rest[4:], "}") && !jsSequence(rest[4:], ";", "}") {
		return nil
	}

	// Only an inline query function returning this exact response can
	// connect the consumer's destructured data to the original request.
	for j := i - 6; j >= max(5, i-128); j-- {
		if !jsSequence(tokens[j-5:], "const", "{", "data", "}", "=", "useQuery") {
			continue
		}
		args, after := jsArguments(tokens[j+1:])
		if len(args) < 2 || !jsSequence(after, ";") || !jsSequence(args, "{") || !jsSequence(args[len(args)-1:], "}") {
			return nil
		}
		var linked, queryKey bool
		for _, option := range jsCallParts(args[1 : len(args)-1]) {
			switch {
			case jsSequence(option, "queryFn", ":", "async", "(", ")", "=", ">", "{", "const"):
				if linked || &option[8] != &tokens[i-6] {
					return nil
				}
				linked = true
			case jsSequence(option, "queryKey", ":", "["):
				if queryKey || !jsSequence(option[len(option)-1:], "]") {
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

// Inspect the first use in the same block. Permit a simple presence
// guard. Do not traverse other callbacks, aliases, writes or branches.
func jsDataRead(path string, body int, after []jsToken) *ResponseRead {
	after = after[:min(64, len(after))]
	for i := 0; i < len(after); i++ {
		if after[i].literal {
			continue
		}
		if jsSequence(after[i:], "if", "(", "data", ")", "{") {
			i += 4
			continue
		}
		switch after[i].value {
		case "{", "}", "if", "for", "function", "class", "while", "?":
			return nil
		case "=":
			if jsSequence(after[i:], "=", ">") {
				return nil
			}
		case "data":
			if i == 0 || !jsSequence(after[i:], "data", ".") {
				return nil
			}
			prev := after[i-1]
			if prev.literal {
				return nil
			}
			switch prev.value {
			case "return":
				if prev.line != after[i].line {
					return nil
				}
			case "(":
				if i < 2 || !jsName.MatchString(after[i-2].value) {
					return nil
				}
			case "=":
			default:
				return nil
			}
			return jsReadField(path, body, after[i+2:])
		}
	}
	return nil
}
