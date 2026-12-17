package discovery

import "strings"

// Some Java REST handlers enumerate their registrations in routes() and
// implement a single prepareRequest method for the entire list. A standalone
// Route constructor in a client, helper or test is not a registration.
type javaRoute struct {
	method, path string
	line         int
}

func javaRestHandlers(file string, tokens []jsToken, emit func(javaRoute, HandlerSpan)) {
	// Only inspect top-level concrete classes. Skip nested classes and method
	// bodies as units so a literal inside an unrelated method cannot leak in.
	start := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case ";":
			start = i + 1
		case "{":
			end := javaMatchBrace(tokens, i)
			if end < 0 {
				return
			}
			header := tokens[start:i]
			if restClass(header) {
				routes, span := restMethods(file, tokens[i+1:end])
				for _, r := range routes {
					emit(r, span)
				}
			}
			i, start = end, end+1
		}
	}
}

func restClass(header []jsToken) bool {
	class := -1
	for i, t := range header {
		if t.literal {
			continue
		}
		switch t.value {
		case "abstract":
			return false
		case "class":
			class = i
		case "extends", "implements":
			if class >= 0 && i == class+2 && i+1 < len(header) && (header[i+1].value == "BaseRestHandler" || header[i+1].value == "RestHandler") {
				return true
			}
		}
	}
	return false
}

func restMethods(file string, tokens []jsToken) ([]javaRoute, HandlerSpan) {
	var span HandlerSpan
	var routes []javaRoute
	start := 0
	handlers := 0
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case ";":
			start = i + 1
		case "{":
			end := javaMatchBrace(tokens, i)
			if end < 0 {
				return nil, HandlerSpan{}
			}
			header := tokens[start:i]
			signature := javaName(header)
			switch {
			case strings.HasSuffix(signature, "publicList<Route>routes()"):
				routes = append(routes, restRouteList(tokens[i+1:end])...)
			case strings.Contains(signature, "RestChannelConsumerprepareRequest(") && strings.Contains(signature, "RestRequest"):
				handlers++
				span = HandlerSpan{File: file, Name: "prepareRequest", Start: header[0].line, End: tokens[end].line}
			}
			i, start = end, end+1
		}
	}
	if handlers != 1 {
		span = HandlerSpan{}
	}
	return routes, span
}

func restRouteList(body []jsToken) []javaRoute {
	if len(body) < 7 || javaName(body[:5]) != "returnList.of(" || javaMatchParen(body, 4) != len(body)-2 || body[len(body)-1].value != ";" {
		return nil
	}
	var routes []javaRoute
	for _, arg := range jsCallParts(body[5 : len(body)-2]) {
		if len(arg) < 7 || javaName(arg[:3]) != "newRoute(" || javaMatchParen(arg, 2) != len(arg)-1 {
			continue
		}
		parts := jsCallParts(arg[3 : len(arg)-1])
		if len(parts) != 2 || len(parts[1]) != 1 || !parts[1][0].literal {
			continue
		}
		verb := strings.TrimPrefix(javaName(parts[0]), "RestRequest.Method.")
		path := parts[1][0].value
		if !isHTTPMethod(verb) || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\ \n\t") {
			continue
		}
		routes = append(routes, javaRoute{verb, path, arg[0].line})
	}
	return routes
}
