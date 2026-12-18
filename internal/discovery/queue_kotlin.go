package discovery

import "strings"

// Follow a byte-array KafkaConsumer through poll, a local record iteration
// and Message.parseFrom(record.value()). A matching message name alone
// cannot tie an arbitrary parse call to the subscribed stream.
func (p *QueuePayload) kotlinDecoder(file string, ts []jsToken, sites map[string]bool, forward func(*QueueDecoder, []jsToken, string)) *QueueDecoder {
	if queueSubscription(file, ts, sites, "subscribe") < 0 || p.Schema.java == "" {
		return nil
	}
	imports := springImports{}
	var consumer string
	apply := -1
	binding := -1
	for i := range ts {
		if startsTokens(ts[i:], "import") {
			name := queueQualifiedName(ts[i+1:])
			short := name[strings.LastIndexByte(name, '.')+1:]
			if short == "*" {
				short = name
			}
			imports[short] = name
		}
		if startsTokens(ts[i:], "KafkaConsumer", "<", "String", ",", "ByteArray", ">", "(") {
			if consumer != "" || i < 3 || !startsTokens(ts[i-3:], "val") || !queueIdent(ts[i-2]) || !startsTokens(ts[i-1:], "=") {
				return nil
			}
			consumer = ts[i-2].value
			binding = i - 2
			end := javaMatchParen(ts, i+6)
			if end > 0 && startsTokens(ts[end+1:], ".", "apply", "{") {
				apply = end + 4
			}
		}
	}
	if consumer == "" || !imports.matches("KafkaConsumer", "org.apache.kafka.clients.consumer.KafkaConsumer") || !imports.matches(p.Message, p.Schema.java+"."+p.Message) {
		return nil
	}
	poll := -1
	var records string
	for i := range ts {
		if i != binding && (startsTokens(ts[i:], consumer, "=") || startsTokens(ts[i:], consumer, ":") || startsTokens(ts[i:], consumer, "-", ">")) {
			return nil
		}
		if startsTokens(ts[i:], "subscribe", "(") {
			if i < 2 || !startsTokens(ts[i+2:], "listOf", "(") || len(ts) < i+7 || !startsTokens(ts[i+5:], ")", ")") {
				return nil
			}
			if !startsTokens(ts[i-2:], consumer, ".") && i != apply {
				return nil
			}
		}
		if !startsTokens(ts[i:], consumer, ".", "poll", "(") {
			continue
		}
		end := javaMatchParen(ts, i+3)
		if end < 0 || end+1 >= len(ts) {
			return nil
		}
		start := i
		if i >= 2 && startsTokens(ts[i-2:], "try", "{") {
			if !startsTokens(ts[end+1:], "}", "catch", "(") {
				return nil
			}
			clause := javaMatchParen(ts, end+3)
			if clause < 0 || !startsTokens(ts[clause+1:], "{") {
				return nil
			}
			close := javaMatchBrace(ts, clause+1)
			if close < clause+4 || !startsTokens(ts[close-2:], "throw") || !queueIdent(ts[close-1]) {
				return nil
			}
			end = close
			start -= 2
		}
		if !kotlinStatementEnd(ts, end) {
			return nil
		}
		if poll >= 0 || start < 3 || !startsTokens(ts[start-3:], "val") || !queueIdent(ts[start-2]) || !startsTokens(ts[start-1:], "=") {
			return nil
		}
		records = ts[start-2].value
		poll = i
	}
	if poll < 0 {
		return nil
	}
	var body []jsToken
	var record string
	for i := poll + 4; i < len(ts); i++ {
		if startsTokens(ts[i:], records, "=") {
			return nil
		}
		switch {
		case startsTokens(ts[i:], records, ".", "fold", "("):
			end := javaMatchParen(ts, i+3)
			if end < 0 || len(ts) <= end+6 || !startsTokens(ts[end+1:], "{") || !startsTokens(ts[end+3:], ",") || !queueIdent(ts[end+4]) || !startsTokens(ts[end+5:], "-", ">") {
				return nil
			}
			record = ts[end+4].value
			body = queueRest(ts[end+7:])
		case startsTokens(ts[i:], records, ".", "forEach", "{") && len(ts) > i+6 && queueIdent(ts[i+4]) && startsTokens(ts[i+5:], "-", ">"):
			record = ts[i+4].value
			body = queueRest(ts[i+7:])
		case startsTokens(ts[i:], "for", "(") && len(ts) > i+6 && queueIdent(ts[i+2]) && startsTokens(ts[i+3:], "in", records, ")", "{"):
			record = ts[i+2].value
			body = queueRest(ts[i+7:])
		default:
			continue
		}
		break
	}
	for i := range body {
		if startsTokens(body[i:], record, "=") {
			return nil
		}
		if len(body)-i < 13 || !startsTokens(body[i:], "val") || !queueIdent(body[i+1]) || !startsTokens(body[i+2:], "=", p.Message, ".", "parseFrom", "(", record, ".", "value", "(", ")", ")") {
			continue
		}
		if !kotlinStatementEnd(body, i+12) {
			return nil
		}
		d := &QueueDecoder{Receive: ts[poll].line, Decode: body[i].line}
		name := body[i+1].value
		fields := map[string]string{}
		for member, key := range p.Schema.memberNames() {
			if member != "" {
				fields[strings.ToLower(member[:1])+member[1:]] = key
			}
		}
		for j := i + 13; j < len(body); j++ {
			if startsTokens(body[j:], name, "=") {
				break
			}
			if startsTokens(body[j:], name, ".") && j+2 < len(body) && queueIdent(body[j+2]) {
				d.add(QueueRead{Field: fields[body[j+2].value], Line: body[j+2].line})
			}
		}
		if forward != nil {
			forward(d, body[i+13:], name)
		}
		return d
	}
	return nil
}

// A transform chained on a fresh line still belongs to the expression.
func kotlinStatementEnd(ts []jsToken, end int) bool {
	if end+1 >= len(ts) || startsTokens(ts[end+1:], ";") {
		return true
	}
	next := ts[end+1]
	return next.line > ts[end].line && queueIdent(next)
}
