// Package sqluse finds candidate database dependencies in literal SQL.
// It does not execute SQL, resolve a search path or infer database identity.
package sqluse

import (
	"strings"
	"unicode/utf8"
)

type token struct {
	value  string
	line   int
	quoted bool
}

func start(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_'
}
func digit(c byte) bool { return '0' <= c && c <= '9' }
func part(c byte) bool  { return start(c) || digit(c) || c == '$' }

func plain(s string) bool {
	if len(s) == 0 || len(s) > 128 || !start(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !part(s[i]) {
			return false
		}
	}
	return true
}

// Preserve quoted case. Keep delimiters inside a quoted name, value, comment
// or dollar-quoted function body out of the token stream entirely.
func lex(src string, line int, statement func([]token)) bool {
	return statements(src, line, completeSQL, statement)
}

type scanMode int

const (
	completeSQL scanMode = iota
	forwardMigration
	literalPrefix
)

func statements(src string, line int, mode scanMode, statement func([]token)) bool {
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		return false
	}
	var ts []token
	depth := 0
	flush := func() {
		if len(ts) > 0 {
			statement(ts)
			ts = ts[:0]
		}
	}
	for len(src) > 0 {
		if len(ts) >= 32768 {
			return false
		}
		n := 1
		t := token{line: line}
		switch c := src[0]; {
		case c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f':
		case strings.HasPrefix(src, "--"):
			n = strings.IndexByte(src, '\n')
			if n < 0 {
				n = len(src)
			}
			comment := strings.TrimSpace(src[2:n])
			if mode == forwardMigration && depth == 0 && len(ts) == 0 {
				switch strings.ToLower(comment) {
				case "+goose down", "+migrate down", "migrate:down", "down":
					return true
				}
			}
			if depth == 0 && strings.HasPrefix(comment, "name:") {
				flush()
			}
		case strings.HasPrefix(src, "/*"):
			n = 2
			for level := 1; level > 0; {
				if n >= len(src) {
					return false
				}
				switch {
				case strings.HasPrefix(src[n:], "/*"):
					level++
					n += 2
				case strings.HasPrefix(src[n:], "*/"):
					level--
					n += 2
				default:
					n++
				}
			}
		case c == '$':
			for n < len(src) && (start(src[n]) || digit(src[n])) {
				n++
			}
			if n < len(src) && src[n] == '$' && (n == 1 || start(src[1])) {
				delim := src[:n+1]
				end := strings.Index(src[len(delim):], delim)
				if end < 0 {
					return false
				}
				n = 2*len(delim) + end
			}
			t.value = "?"
		case c == '\'' || c == '"' || c == '`':
			for {
				if n >= len(src) {
					return false
				}
				n++
				if src[n-1] == '\\' && n < len(src) && src[n] == c {
					// Escape handling depends on the session and dialect.
					return false
				}
				if src[n-1] != c {
					continue
				}
				if n >= len(src) || src[n] != c {
					break
				}
				n++
			}
			t.value = "?"
			if c != '\'' && plain(src[1:n-1]) {
				t.value, t.quoted = src[1:n-1], true
			}
		case start(c) || digit(c) || c >= 128:
			for n < len(src) && (part(src[n]) || src[n] >= 128) {
				n++
			}
			t.value = "?"
			if plain(src[:n]) {
				t.value = strings.ToLower(src[:n])
			}
		case c == ';':
			if depth != 0 {
				return false
			}
			flush()
		default:
			if c == '(' {
				depth++
			}
			if c == ')' {
				depth--
			}
			if depth < 0 || depth > 64 {
				return false
			}
			t.value = src[:1]
		}
		if t.value != "" {
			ts = append(ts, t)
		}
		line += strings.Count(src[:n], "\n")
		src = src[n:]
	}
	if depth != 0 && mode != literalPrefix {
		return false
	}
	flush()
	return true
}

type tokens []token

func (ts tokens) at(i int) string {
	if i < 0 || i >= len(ts) || ts[i].quoted {
		return ""
	}
	return ts[i].value
}
func (ts tokens) name(i int) string {
	if i < 0 || i >= len(ts) || !plain(ts[i].value) {
		return ""
	}
	return ts[i].value
}
func (ts tokens) after(i int, words ...string) int {
	for j, s := range words {
		if ts.at(i+j) != s {
			return i
		}
	}
	return i + len(words)
}
func (ts tokens) relation(i int) (string, int) {
	first := ts.name(i)
	if first == "" {
		return "", i
	}
	if ts.at(i+1) != "." {
		return first, i + 1
	}
	if second := ts.name(i + 2); second != "" && ts.at(i+3) != "." {
		return first + "." + second, i + 3
	}
	return "", i
}
func (ts tokens) close(i int) int {
	for depth := 0; i < len(ts); i++ {
		switch ts.at(i) {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(ts)
}
