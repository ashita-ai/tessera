package discovery

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// MessageCodec records a literal entry in a Java protocol enum. It says
// nothing about versions, reachability, or even whether a codec is supported.
type MessageCodec struct {
	Name       string `json:"name"`
	Opcode     int    `json:"opcode"`
	Direction  string `json:"direction"`
	Codec      string `json:"codec"`
	Definition string `json:"codec_declaration,omitempty"`
}

type MessageSite struct {
	Service, Location string
	Message           MessageCodec
}

type javaMessages struct {
	sites       []MessageSite
	keys        []string
	overflow    bool
	definitions map[string]string
}

var javaIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,95}$`)

// Use only files already read under the scanner's project and service
// boundaries. No source file is opened based on the text of an import.
func (j *javaMessages) observe(service, file, src string) {
	table := strings.Contains(src, "enum") && strings.Contains(src, "opcode") && strings.Contains(src, "REQUEST") && strings.Contains(src, "RESPONSE")
	if !table && (!strings.Contains(src, "Codec") || !strings.Contains(src, "static")) {
		return
	}
	ts := javaTokens(src)
	pkg := ""
	imports := map[string]string{}
	class := strings.TrimSuffix(path.Base(file), ".java")
	depth := 0
	for i := 0; i < len(ts); i++ {
		if ts[i].literal || ts[i].skipped {
			continue
		}
		switch ts[i].value {
		case "{":
			depth++
		case "}":
			depth--
		case "package", "import":
			end := i + 1
			for end < len(ts) && ts[end].value != ";" {
				end++
			}
			if end == len(ts) {
				return
			}
			name := javaName(ts[i+1 : end])
			if ts[i].value == "package" {
				pkg = name
			} else if ts[i+1].value != "static" {
				short := name[strings.LastIndexByte(name, '.')+1:]
				if _, dup := imports[short]; dup {
					name = ""
				}
				imports[short] = name
			}
			i = end
		case "class":
			if depth == 0 && i+1 < len(ts) && ts[i+1].value == class && pkg != "" && !j.overflow {
				j.fields(service, file, pkg+"."+class, ts[i+2:])
			}
		case "enum":
			if !table || i+2 >= len(ts) || ts[i+2].value != "{" || !javaIdentifier.MatchString(ts[i+1].value) {
				continue
			}
			end := javaMatchBrace(ts, i+2)
			if end < 0 {
				return
			}
			for _, site := range javaMessageTable(service, file, ts[i+3:end]) {
				if len(j.sites) >= 4096 {
					return
				}
				class, member, _ := strings.Cut(site.Message.Codec, ".")
				qualified, explicit := imports[class]
				if !explicit && pkg != "" {
					qualified = pkg + "." + class
				}
				j.sites = append(j.sites, site)
				j.keys = append(j.keys, service+"\x00"+qualified+"."+member)
			}
			i = end
		}
	}
}

func javaMessageTable(service, file string, body []jsToken) []MessageSite {
	end := slices.IndexFunc(body, func(t jsToken) bool { return !t.literal && t.value == ";" })
	if end < 0 {
		return nil
	}
	// Require fields for all three dimensions, not just enum-like syntax.
	flags := map[string]bool{}
	for i := end + 2; i < len(body); i++ {
		if body[i].value == "{" && !body[i].literal {
			break
		}
		if body[i].value == ";" && !body[i].literal && !body[i-1].literal {
			flags[body[i-1].value] = true
		}
	}
	if !flags["opcode"] || !flags["direction"] || !flags["codec"] {
		return nil
	}
	var sites []MessageSite
	seen := map[int]bool{}
	for _, row := range jsCallParts(body[:end]) {
		if len(row) < 12 || row[0].literal || !javaIdentifier.MatchString(row[0].value) || row[1].value != "(" || javaMatchParen(row, 1) != len(row)-1 {
			return nil
		}
		args := jsCallParts(row[2 : len(row)-1])
		if len(args) != 3 || len(args[1]) != 3 || len(args[2]) != 3 {
			return nil
		}
		op, err := strconv.ParseUint(javaName(args[0]), 0, 31)
		if err != nil || seen[int(op)] {
			return nil
		}
		seen[int(op)] = true
		direction, codec := args[1], args[2]
		if javaName(direction) == "" || javaName(codec) == "" || direction[1].value != "." || codec[1].value != "." ||
			(direction[2].value != "REQUEST" && direction[2].value != "RESPONSE") ||
			!javaIdentifier.MatchString(direction[0].value) || !javaIdentifier.MatchString(codec[0].value) || !javaIdentifier.MatchString(codec[2].value) {
			return nil
		}
		m := MessageCodec{Name: row[0].value, Opcode: int(op), Direction: direction[2].value, Codec: javaName(codec)}
		sites = append(sites, MessageSite{service, fmt.Sprintf("%s:%d", file, row[0].line), m})
	}
	return sites
}

// A unique static codec field in the declared class can provide a second
// source coordinate. Skip inner classes, methods and initializer bodies.
func (j *javaMessages) fields(service, file, qualified string, ts []jsToken) {
	start := slices.IndexFunc(ts, func(t jsToken) bool { return !t.literal && t.value == "{" })
	if start < 0 {
		return
	}
	static, codec := false, false
	for i := start + 1; i < len(ts); i++ {
		t := ts[i]
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "}":
			return
		case "{":
			i = javaMatchBrace(ts, i)
			if i < 0 {
				return
			}
			static, codec = false, false
		case ";", "(":
			static, codec = false, false
		case "static":
			static = true
		case "=":
			field := ts[i-1]
			if static && codec && javaIdentifier.MatchString(field.value) {
				if len(j.definitions) >= 8192 {
					// A later duplicate may make any earlier field ambiguous.
					j.overflow = true
					j.definitions = nil
					return
				}
				if j.definitions == nil {
					j.definitions = map[string]string{}
				}
				key := service + "\x00" + qualified + "." + field.value
				loc := fmt.Sprintf("%s:%d", file, field.line)
				if _, dup := j.definitions[key]; dup {
					loc = ""
				}
				j.definitions[key] = loc
			}
			static, codec = false, false
		default:
			codec = codec || strings.HasSuffix(t.value, "Codec")
		}
	}
}

func (j *javaMessages) resolve() []MessageSite {
	for i, k := range j.keys {
		j.sites[i].Message.Definition = j.definitions[k]
	}
	return j.sites
}
