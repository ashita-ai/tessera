package discovery

import "strings"

// Follow one Confluent consumer to a direct decode or a local method that
// receives the record's Message. Require the same receiver throughout.
func (p *QueuePayload) csharpDecoder(file string, ts []jsToken, sites map[string]bool) *QueueDecoder {
	at := queueSubscription(file, ts, sites, "Subscribe")
	if len(sites) != 1 || at < 2 || len(ts) < at+4 || !startsTokens(ts[at+3:], ")") || ts[at-1].value != "." || !queueIdent(ts[at-2]) {
		return nil
	}
	receiver := ts[at-2].value
	ns := p.Schema.csharp
	if ns == "" {
		return nil
	}
	using, typed := false, false
	consume := -1
	assignments := 0
	for i := range ts {
		if startsTokens(ts[i:], "var", receiver) || startsTokens(ts[i:], "out", receiver) || startsTokens(ts[i:], "ref", receiver) {
			return nil
		}
		if startsTokens(ts[i:], receiver, "=") {
			assignments++
			if assignments > 1 || i > at {
				return nil
			}
		}
		if startsTokens(ts[i:], "using") {
			if end := queueQualifiedName(ts[i+1:]); end == ns {
				using = true
			}
		}
		if startsTokens(ts[i:], "class", p.Message) || startsTokens(ts[i:], "using", p.Message, "=") {
			return nil
		}
		if startsTokens(ts[i:], "IConsumer", "<", "string", ",", "byte", "[", "]", ">", receiver, ";") {
			if typed {
				return nil
			}
			typed = true
		}
		if startsTokens(ts[i:], receiver, ".", "Consume", "(") {
			if consume >= 0 || i < 3 || ts[i-1].value != "=" || !queueIdent(ts[i-2]) || ts[i-3].value != "var" {
				return nil
			}
			consume = i
		}
	}
	if !using || !typed || consume < 0 {
		return nil
	}
	end := javaMatchParen(ts, consume+3)
	if end < 0 || !startsTokens(ts[end+1:], ";") {
		return nil
	}
	d := &QueueDecoder{Receive: ts[consume].line}
	result := ts[consume-2].value
	body := queueRest(ts[end+2:])
	source := []string{result, ".", "Message", ".", "Value"}
	if len(body) >= 7 && queueIdent(body[0]) && startsTokens(body[1:], "(", result, ".", "Message", ")", ";") {
		d.Forward = body[0].line
		method := body[0].value
		found := -1
		for i := range ts {
			if !startsTokens(ts[i:], "void", method, "(") {
				continue
			}
			if found >= 0 || !startsTokens(ts[i+3:], "Message", "<", "string", ",", "byte", "[", "]", ">") || len(ts) < i+14 || !queueIdent(ts[i+11]) || !startsTokens(ts[i+12:], ")", "{") {
				return nil
			}
			found = i
		}
		if found < 0 {
			return nil
		}
		source = []string{ts[found+11].value, ".", "Value"}
		body = queueRest(ts[found+14:])
	}
	for i := range body {
		if startsTokens(body[i:], source[0], "=") || startsTokens(body[i:], "ref", source[0]) || startsTokens(body[i:], "out", source[0]) {
			return nil
		}
		if startsTokens(body[i:], source...) && startsTokens(body[i+len(source):], "=") {
			return nil
		}
		if len(body) < i+10 || !startsTokens(body[i:], "var") || !queueIdent(body[i+1]) || !startsTokens(body[i+2:], "=", p.Message, ".", "Parser", ".", "ParseFrom", "(") {
			continue
		}
		if !startsTokens(body[i+9:], source...) || !startsTokens(body[i+9+len(source):], ")", ";") {
			continue
		}
		d.Decode = body[i].line
		local := body[i+1].value
		rest := queueRest(body[i+11+len(source):])
		if rest == nil {
			rest = body[i+11+len(source):]
		}
		fields := p.Schema.memberNames()
		for j := range rest {
			if startsTokens(rest[j:], local, "=") || startsTokens(rest[j:], "out", local) || startsTokens(rest[j:], "ref", local) {
				break
			}
			if !startsTokens(rest[j:], local, ".") || len(rest) < j+3 || !queueIdent(rest[j+2]) || j > 0 && rest[j-1].value == "." {
				continue
			}
			if startsTokens(rest[j+3:], "=") && !startsTokens(rest[j+3:], "=", "=") {
				continue
			}
			d.add(QueueRead{Field: fields[rest[j+2].value], Line: rest[j+2].line})
		}
		return d
	}
	return nil
}

func queueQualifiedName(ts []jsToken) string {
	var b strings.Builder
	for i, t := range ts {
		if t.literal || i > 64 {
			return ""
		}
		if i%2 == 1 {
			if t.value != "." {
				return b.String()
			}
		} else if !queueIdent(t) && t.value != "*" {
			return ""
		}
		b.WriteString(t.value)
	}
	return b.String()
}

func (s *QueueSchema) memberNames() map[string]string {
	m := map[string]string{}
	for _, field := range s.Fields {
		key := queueMemberName(field.Name)
		if _, exists := m[key]; exists {
			m[key] = ""
		} else {
			m[key] = field.Name
		}
	}
	return m
}
