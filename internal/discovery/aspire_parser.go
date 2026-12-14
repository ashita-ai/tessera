package discovery

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

var aspireName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,127}$`)

type aspireParser struct {
	host, builder string
	projects      aspireProjects
	types         map[string][]string
	aliases       map[string]string
	model         *aspireModel
}

// Restrict interpretation to top-level builder statements. Nested callbacks,
// helpers and conditional branches are not evidence of active resources.
func (p *aspireParser) parse(src string) {
	tokens := aspireTokens(src)
	start, parens, blocks := 0, 0, 0
	for i, t := range tokens {
		if t.literal {
			continue
		}
		switch t.value {
		case "(":
			parens++
		case ")":
			parens--
		case "{":
			if parens == 0 {
				blocks++
			}
		case "}":
			if parens == 0 {
				blocks--
				start = i + 1
			}
		case ";":
			if parens == 0 && blocks == 0 {
				if i-start <= 512 {
					p.statement(tokens[start:i])
				}
				start = i + 1
			}
		}
		if parens < 0 || blocks < 0 {
			return
		}
	}
}

func (p *aspireParser) statement(tokens []jsToken) {
	if len(tokens) < 2 {
		return
	}
	var id string
	if tokens[1].value == "=" {
		id, tokens = tokens[0].value, tokens[2:]
	} else if len(tokens) > 2 && tokens[2].value == "=" {
		id, tokens = tokens[1].value, tokens[3:]
	}
	if id != "" {
		delete(p.aliases, id)
		if id == p.builder {
			p.builder = ""
		}
	}
	if len(tokens) < 4 || tokens[0].literal || tokens[1].value != "." {
		return
	}
	receiver := tokens[0].value
	if receiver == "DistributedApplication" && tokens[2].value == "CreateBuilder" && tokens[3].value == "(" && id != "" {
		p.builder = id
		clear(p.aliases)
		return
	}
	if p.builder == "" {
		return
	}
	target := p.aliases[receiver]
	if receiver != p.builder && target == "" {
		return
	}
	chain := tokens[1:]
	for len(chain) >= 3 && chain[0].value == "." {
		method := chain[1]
		args, rest := jsArguments(chain[2:])
		if rest == nil {
			return
		}
		switch {
		case target == "":
			if receiver != p.builder || method.value == "AddDatabase" {
				return
			}
			target = p.declare(method.value, chain[2:], args)
			if target == "" {
				return
			}
		case method.value == "AddDatabase" && p.model.resources[target].kind == domain.NodeDatabase:
			parent := target
			target = p.declare(method.value, chain[2:], args)
			if target == "" {
				return
			}
			p.link(target, parent, "aspire:database", method.line)
		case method.value == "WithReference":
			if len(args) > 0 && !args[0].literal && (len(args) == 1 || args[1].value == ",") {
				p.link(target, p.aliases[args[0].value], "aspire:reference", method.line)
			}
		default:
			// Do not assume arbitrary helper calls preserve the receiver.
			if !strings.HasPrefix(method.value, "With") && !strings.HasPrefix(method.value, "WaitFor") {
				return
			}
		}
		chain = rest
	}
	if id != "" && len(chain) == 0 {
		p.aliases[id] = target
	}
}

func (p *aspireParser) declare(method string, call, args []jsToken) string {
	if len(args) == 0 || !args[0].literal || !aspireName.MatchString(args[0].value) || len(args) > 1 && args[1].value != "," {
		return ""
	}
	r := aspireResource{name: args[0].value}
	switch method {
	case "AddProject", "AddDotnetProject":
		r.kind = domain.NodeService
		switch {
		case len(call) > 5 && call[0].value == "<" && call[1].value == "Projects" && call[2].value == "." && call[4].value == ">":
			if projects := p.types[call[3].value]; len(projects) == 1 {
				r.project = projects[0]
			}
		case call[0].value == "(" && len(args) >= 3 && args[2].literal && (len(args) == 3 || args[3].value == ","):
			r.project = p.projects.resolve(p.host, args[2].value)
		}
		if r.project == "" {
			return ""
		}
	case "AddPostgres", "AddRedis", "AddSqlServer", "AddMySql", "AddMongoDB", "AddDatabase":
		r.kind = domain.NodeDatabase
	case "AddRabbitMQ", "AddKafka":
		r.kind = domain.NodeQueue
	case "AddYarp":
		r.kind = domain.NodeService
	default:
		return ""
	}
	// Resource names are scoped to an AppHost. Two declarations (even
	// across hosts) cannot be represented unambiguously by a single node.
	if _, exists := p.model.resources[r.name]; exists {
		p.model.resources[r.name] = aspireResource{}
		return ""
	}
	p.model.resources[r.name] = r
	return r.name
}

func (p *aspireParser) link(from, to, source string, line int) {
	if from == "" || to == "" || from == to {
		return
	}
	p.model.deps = append(p.model.deps, domain.InferredDepInfo{
		Consumer: from, Producer: to, OperationKey: "*", Source: source, Evidence: fmt.Sprintf("%s:%d", p.host, line),
	})
}
