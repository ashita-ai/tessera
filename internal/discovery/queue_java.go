package discovery

import (
	"io/fs"
	"path"
	"strings"
)

// Resolve one Kotlin-to-Java forwarding step within an already scanned
// service. A file is eligible only if its class name is unique in that
// service and the package, method and message import all match.
type queueJavaKey struct{ service, class string }

func (idx *queueContractIndex) indexJava(service, file string) {
	if len(idx.javaFiles) > 4096 {
		return
	}
	if idx.javaFiles == nil {
		idx.javaFiles = map[queueJavaKey]string{}
	}
	key := queueJavaKey{service, strings.TrimSuffix(path.Base(file), ".java")}
	if prev, seen := idx.javaFiles[key]; seen && prev != file {
		file = ""
	}
	idx.javaFiles[key] = file
}

type queueHelper struct {
	file, method, pkg string
	line              int
}

func (idx *queueContractIndex) javaForward(service string, ts, body []jsToken, decoded string) *queueHelper {
	if len(idx.javaFiles) > 4096 {
		return nil
	}
	var pkg string
	constructors := map[string]string{}
	for i := range ts {
		if startsTokens(ts[i:], "package") {
			pkg = queueQualifiedName(ts[i+1:])
		}
		if len(ts)-i < 5 || !startsTokens(ts[i:], "val") || !queueIdent(ts[i+1]) || !startsTokens(ts[i+2:], "=") || !queueIdent(ts[i+3]) || !startsTokens(ts[i+4:], "(") {
			continue
		}
		name := ts[i+1].value
		key := queueJavaKey{service, ts[i+3].value}
		if _, dup := constructors[name]; dup {
			constructors[name] = ""
		} else {
			constructors[name] = idx.javaFiles[key]
		}
	}
	if pkg == "" {
		return nil
	}
	for i := range body {
		if startsTokens(body[i:], decoded, "=") {
			return nil
		}
		if len(body)-i < 6 || !queueIdent(body[i]) || !startsTokens(body[i+1:], ".") || !queueIdent(body[i+2]) || !startsTokens(body[i+3:], "(", decoded, ")") {
			continue
		}
		if file := constructors[body[i].value]; file != "" {
			return &queueHelper{file, body[i+2].value, pkg, body[i].line}
		}
	}
	return nil
}

func (p *QueuePayload) javaReads(tree fs.FS, remaining *int, d *QueueDecoder, helper *queueHelper) {
	if helper == nil || !pythonSourceFile(tree, helper.file) {
		return
	}
	data, ok := readCandidate(tree, helper.file, int64(min(*remaining, 1<<20)))
	if !ok {
		return
	}
	*remaining -= len(data)
	ts := javaTokens(string(data))
	imported, owned, class := false, false, false
	var name string
	var body []jsToken
	for i := range ts {
		if startsTokens(ts[i:], "package") {
			owned = queueQualifiedName(ts[i+1:]) == helper.pkg
		}
		if startsTokens(ts[i:], "import") && queueQualifiedName(ts[i+1:]) == p.Schema.java+"."+p.Message {
			imported = true
		}
		if startsTokens(ts[i:], "class") {
			if class || !startsTokens(ts[i+1:], strings.TrimSuffix(path.Base(helper.file), ".java")) {
				return
			}
			class = true
		}
		if len(ts)-i < 6 || !startsTokens(ts[i:], helper.method, "(", p.Message) || !queueIdent(ts[i+3]) || !startsTokens(ts[i+4:], ")", "{") {
			continue
		}
		if name != "" {
			return
		}
		name = ts[i+3].value
		body = queueRest(ts[i+6:])
	}
	if !owned || !imported || !class || name == "" {
		return
	}
	getters := map[string]string{}
	for member, key := range p.Schema.memberNames() {
		if key == "" {
			continue
		}
		getters["get"+member] = key
		if p.Schema.repeated[key] {
			getters["get"+member+"List"] = key
		}
	}
	for i := range body {
		if startsTokens(body[i:], name, "=") {
			return
		}
		if len(body)-i < 5 || !startsTokens(body[i:], name, ".") || !queueIdent(body[i+2]) || !startsTokens(body[i+3:], "(", ")") || i > 0 && body[i-1].value == "." {
			continue
		}
		d.add(QueueRead{Field: getters[body[i+2].value], Line: body[i+2].line, File: helper.file, Via: helper.line})
	}
}
