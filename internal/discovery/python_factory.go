package discovery

func pyMainGuard(ts []jsToken) bool {
	return len(ts) == 6 && ts[0].value == "if" && !ts[1].literal && ts[1].value == "__name__" &&
		ts[2].value == "=" && ts[3].value == "=" && ts[4].literal && ts[4].value == "__main__" && ts[5].value == ":"
}

func (s *pyScope) shadowFlask(name string) {
	if b, _ := s.lookup(name); b.module == "flask" || b.factory != nil || b.router != nil && b.router.flask {
		s.names[name] = pyBinding{}
	}
}

// Require the entire expression to be one call, excluding wrappers, chained
// methods and conditional expressions.
func pyDirectCall(ts []jsToken) bool {
	if len(ts) < 3 || ts[0].literal || ts[1].value != "(" || ts[len(ts)-1].value != ")" {
		return false
	}
	args, _ := jsArguments(ts[1:])
	return len(args)+3 == len(ts)
}

func (s *pyScope) flaskConstructor(ts []jsToken) bool {
	if len(ts) == 0 || ts[0].literal {
		return false
	}
	b, _ := s.lookup(ts[0].value)
	if b.module != "flask" {
		return false
	}
	if b.name == "Flask" {
		return pyDirectCall(ts)
	}
	return b.name == "" && len(ts) > 2 && ts[1].value == "." && ts[2].value == "Flask" && pyDirectCall(ts[2:])
}

// Unpacked options can replace the default GET. A method mentioned inside
// a function call or conditional expression does not prove registration.
func knownFlaskMethods(method string, args [][]jsToken) bool {
	for _, arg := range args {
		if len(arg) > 0 && arg[0].value == "*" {
			return false
		}
	}
	methods := pyArg(args, "methods", false)
	if methods == nil {
		return method != "api_route"
	}
	if method != "route" || len(methods) < 3 {
		return false
	}
	switch methods[0].value + methods[len(methods)-1].value {
	case "[]", "{}":
	case "()":
		if len(methods) == 3 {
			return false
		}
	default:
		return false
	}
	for _, part := range jsCallParts(methods[1 : len(methods)-1]) {
		if len(part) != 1 || !part[0].literal || !isHTTPMethod(part[0].value) {
			return false
		}
	}
	return true
}

// Accept either a direct factory().run() or a call through the very same
// instance assigned in the main block. A mount elsewhere can add a prefix.
func (s *pyScope) flaskRun(ts []jsToken) *pyRouter {
	b, _ := s.lookup(ts[0].value)
	app := b.router
	if b.factory != nil && len(ts) > 1 && ts[1].value == "(" {
		_, ts = jsArguments(ts[1:])
		app = b.factory
	} else {
		ts = ts[1:]
	}
	if app != nil && app.flask && len(ts) >= 4 && ts[0].value == "." && ts[1].value == "run" && pyDirectCall(ts[1:]) {
		return app
	}
	return nil
}
