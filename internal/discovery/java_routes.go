package discovery

import (
	"path"
	"regexp"
	"strings"
	"text/scanner"
)

// Spring annotations can occur on client interfaces and abstract helpers.
// Only index concrete methods directly inside a Spring controller. Import
// resolution and class prefixes stay local to the compilation unit.
func analyzeJavaRoutes(sig *codeSignals, relPath, content string) {
	sig.rest.observe(relPath, content, func(route javaRoute, _ HandlerSpan) {
		sig.addRoute(route.method, route.path, relPath, route.line)
	})
	if !strings.Contains(content, "org.springframework.") || !strings.Contains(content, "Mapping") ||
		!strings.Contains(content, "Controller") || !javaApplicationSource(relPath) {
		return
	}
	imports := springImports{}
	var controller springMapping
	start, depth, parens := 0, 0, 0
	budget := 1024 // Bound expansion of class paths × method paths × verbs.
	tokens := javaTokens(content)
	for i, t := range tokens {
		if t.literal {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			parens--
		case ";":
			if parens == 0 && depth == 0 {
				imports.read(tokens[start:i])
			}
			if parens == 0 {
				start = i + 1
			}
		case "{":
			if parens != 0 { // e.g. annotation argument arrays
				continue
			}
			header := tokens[start:i]
			depth++
			start = i + 1
			if depth == 1 {
				controller = imports.mapping(header, true)
				continue
			}
			if depth != 2 || controller.paths == nil {
				continue
			}
			m := imports.mapping(header, false)
			if len(m.methods) == 0 {
				m.methods = controller.methods
			}
			count := len(controller.paths) * len(m.paths) * len(m.methods)
			if count == 0 || count > budget {
				continue
			}
			budget -= count
			for _, base := range controller.paths {
				for _, suffix := range m.paths {
					for _, verb := range m.methods {
						sig.addRoute(verb, "/"+base+"/"+suffix, relPath, m.line)
					}
				}
			}
		case "}":
			if parens == 0 {
				depth--
				start = i + 1
			}
		}
	}
}

func javaApplicationSource(file string) bool {
	file = strings.ReplaceAll(file, "\\", "/")
	dir, name := path.Split(file)
	if strings.HasPrefix(name, "Test") || strings.HasSuffix(name, "Test.java") ||
		strings.HasSuffix(name, "Tests.java") || strings.HasSuffix(name, "IT.java") {
		return false
	}
	// Package names such as com.example are common under src/main/java.
	inPackage := false
	for _, part := range strings.Split(strings.ToLower(dir), "/") {
		switch part {
		case "java":
			inPackage = true
		case "example", "samples":
			if !inPackage {
				return false
			}
		case "test", "tests", "testdata", "testfixtures", "integrationtest", "fixtures",
			"examples", "docs", "generated", "generated-sources":
			return false
		}
	}
	return true
}

// The Java lexer shares argument handling with the JS scanner, but needs
// Java text blocks and raw string spelling. Unicode escapes are translated
// before Java tokenization, even in comments, so don't guess their effects.
func javaTokens(src string) []jsToken {
	if strings.Contains(src, `\u`) {
		return nil
	}
	var s scanner.Scanner
	s.Init(strings.NewReader(src))
	s.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanChars | scanner.ScanComments | scanner.SkipComments
	s.Error = func(*scanner.Scanner, string) {}
	// Reserve a typical token stream once. Bound the initial allocation
	// for text blocks, long comments and invalid input.
	tokens := make([]jsToken, 0, min(len(src)/6, 4096))
	for kind := s.Scan(); kind != scanner.EOF; kind = s.Scan() {
		if s.ErrorCount != 0 || len(tokens) >= 65536 {
			return nil
		}
		t := jsToken{value: s.TokenText(), line: s.Line}
		if kind == scanner.String && t.value == `""` && s.Peek() == '"' {
			// Keep a single non-path token so a text block can't turn
			// into an empty path or expose annotations in sample code.
			if !skipJavaTextBlock(&s) {
				return nil
			}
		} else if kind == scanner.String {
			t.literal = true
			t.value = t.value[1 : len(t.value)-1]
		}
		tokens = append(tokens, t)
	}
	return tokens
}

func skipJavaTextBlock(s *scanner.Scanner) bool {
	s.Next() // third opening quote
	for quotes := 0; quotes < 3; {
		switch s.Next() {
		case scanner.EOF:
			return false
		case '"':
			quotes++
		case '\\':
			s.Next()
			quotes = 0
		default:
			quotes = 0
		}
	}
	return true
}

const springWeb = "org.springframework.web.bind.annotation."

type springImports map[string]string

func (imports springImports) read(ts []jsToken) {
	if len(ts) < 2 || ts[0].value != "import" {
		return
	}
	ts = ts[1:]
	if ts[0].value == "static" {
		ts = ts[1:]
	}
	name := javaName(ts)
	short := name[strings.LastIndexByte(name, '.')+1:]
	if short == "*" {
		imports[name] = name
	} else {
		imports[short] = name
	}
}

func (imports springImports) matches(name, qualified string) bool {
	if name == qualified {
		return true
	}
	i := strings.LastIndexByte(qualified, '.') + 1
	if name != qualified[i:] {
		return false
	}
	if explicit, ok := imports[name]; ok {
		return explicit == qualified
	}
	return imports[qualified[:i]+"*"] != ""
}

func javaName(ts []jsToken) string {
	var b strings.Builder
	for _, t := range ts {
		if t.literal {
			return ""
		}
		b.WriteString(t.value)
	}
	return b.String()
}

type springMapping struct {
	paths, methods []string
	line           int
}

// Return zero for unresolved mappings. An unprefixed controller is
// different: it contributes one empty prefix to every method.
func (imports springImports) mapping(header []jsToken, class bool) springMapping {
	var m springMapping
	controller := false
	for i := 0; i < len(header); i++ {
		t := header[i]
		switch t.value {
		case "=", "abstract", "interface", "enum", "record", "static":
			return springMapping{}
		case "class":
			if class && controller {
				if m.paths == nil {
					m.paths = []string{""}
				}
				return m
			}
			return springMapping{}
		case "(":
			if !class && i > 1 && jsName.MatchString(header[i-1].value) {
				return m
			}
			return springMapping{}
		case "@":
			start := i + 1
			i = start
			for i+2 < len(header) && header[i+1].value == "." {
				i += 2
			}
			if i >= len(header) {
				return springMapping{}
			}
			name, short := javaName(header[start:i+1]), header[i].value
			var args []jsToken
			if i+1 < len(header) && header[i+1].value == "(" {
				args, _ = jsArguments(header[i+1:])
				if args == nil {
					return springMapping{}
				}
				i += len(args) + 2
			}
			switch short {
			case "Controller":
				controller = imports.matches(name, "org.springframework.stereotype.Controller")
			case "RestController":
				controller = imports.matches(name, springWeb+short)
			case "RequestMapping", "GetMapping", "PostMapping", "PutMapping", "PatchMapping", "DeleteMapping":
				if m.line != 0 || !imports.matches(name, springWeb+short) || class && short != "RequestMapping" {
					return springMapping{}
				}
				m.line = t.line
				if short != "RequestMapping" {
					m.methods = []string{strings.ToUpper(strings.TrimSuffix(short, "Mapping"))}
				}
				if !imports.arguments(&m, args) {
					return springMapping{}
				}
			case "Test", "SpringBootTest", "WebMvcTest", "TestConfiguration", "Generated":
				return springMapping{}
			}
		}
	}
	return springMapping{}
}

// Match only plain literal paths and simple Spring URI variables. SpEL,
// property placeholders, wildcard patterns and regex constraints cannot
// safely be normalized into a concrete operation key.
var springPath = regexp.MustCompile(`^(?:[a-zA-Z0-9/_~.-]|\{[a-zA-Z_][a-zA-Z0-9_]*\})*$`)

func (imports springImports) arguments(m *springMapping, args []jsToken) bool {
	for _, arg := range jsCallParts(args) {
		key := "value"
		if len(arg) >= 2 && !arg[0].literal && arg[1].value == "=" {
			key, arg = arg[0].value, arg[2:]
		}
		values := [][]jsToken{arg}
		if len(arg) >= 2 && !arg[0].literal && arg[0].value == "{" && arg[len(arg)-1].value == "}" {
			values = jsCallParts(arg[1 : len(arg)-1])
		}
		switch key {
		case "value", "path":
			if m.paths != nil || len(values) == 0 {
				return false
			}
			for _, v := range values {
				if len(v) != 1 || !v[0].literal || len(v[0].value) > 2048 || !springPath.MatchString(v[0].value) ||
					strings.Contains(v[0].value, "//") {
					return false
				}
				m.paths = append(m.paths, strings.Trim(v[0].value, "/"))
			}
		case "method":
			if m.methods != nil || len(values) == 0 {
				return false
			}
			for _, v := range values {
				name := javaName(v)
				verb := name[strings.LastIndexByte(name, '.')+1:]
				if !isHTTPMethod(verb) {
					return false
				}
				if prefix, ok := strings.CutSuffix(name, "."+verb); ok {
					if !imports.matches(prefix, springWeb+"RequestMethod") {
						return false
					}
				} else if !imports.matches(verb, springWeb+"RequestMethod."+verb) {
					return false
				}
				m.methods = append(m.methods, verb)
			}
		case "name", "params", "headers", "consumes", "produces", "version":
			// These conditions don't specify a path or an HTTP verb.
		default:
			return false
		}
	}
	if m.paths == nil {
		m.paths = []string{""}
	}
	return true
}
