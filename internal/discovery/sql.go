package discovery

import (
	"bytes"
	"context"
	"go/scanner"
	"go/token"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/sqluse"
)

type SQLCoverage struct {
	Files     int  `json:"files"`
	Skipped   int  `json:"skipped_files,omitempty"`
	Partial   int  `json:"partial_files,omitempty"`
	Truncated bool `json:"truncated,omitempty"`
}

const maxSQLSource = 2 << 20

func skipSQLDir(name string) bool {
	return skipDirs[name] || strings.HasPrefix(name, ".") || name == "tests" || name == "testdata" || name == "test"
}

// SQLSourcePath also filters tracked snapshots before any blobs are read.
func SQLSourcePath(file string) bool {
	switch path.Ext(file) {
	case ".sql", ".go", ".rs", ".java":
	default:
		return false
	}
	dir, base := path.Split(file)
	for part := range strings.SplitSeq(dir, "/") {
		if skipSQLDir(part) {
			return false
		}
	}
	return !isTestFile(file) && !strings.HasSuffix(file, ".pb.go") && !strings.HasPrefix(base, ".") && (path.Ext(file) != ".java" || javaApplicationSource(file))
}

// SQLFiles is on demand only. Database credentials and query text must
// never be part of an AutoDetectResult or travel to a remote service.
func SQLFiles(ctx context.Context, tree fs.FS, visit func(string, []byte) bool) SQLCoverage {
	var c SQLCoverage
	left := 128 << 20
	err := fs.WalkDir(tree, ".", func(file string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil || c.Files+c.Skipped >= 20000 || left <= 0 {
			c.Truncated = true
			return fs.SkipAll
		}
		if err != nil {
			c.Skipped++
			return nil
		}
		if d.IsDir() {
			if file != "." && skipSQLDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !SQLSourcePath(file) {
			return nil
		}
		if !d.Type().IsRegular() {
			c.Skipped++
			return nil
		}
		data, read := readSQLSource(tree, file, left)
		left -= read
		if data == nil {
			c.Skipped++
			return nil
		}
		c.Files++
		if !visit(file, data) {
			c.Partial++
		}
		return nil
	})
	if err != nil {
		c.Truncated = true
	}
	return c
}

func ReadSQLSource(tree fs.FS, file string) []byte {
	data, _ := readSQLSource(tree, file, maxSQLSource+1)
	return data
}

func readSQLSource(tree fs.FS, file string, left int) ([]byte, int) {
	f, err := tree.Open(file)
	if err != nil {
		return nil, 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSQLSource {
		return nil, 0
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(min(left, maxSQLSource+1))))
	if err != nil || len(data) > maxSQLSource || int64(len(data)) != info.Size() || bytes.IndexByte(data, 0) >= 0 {
		return nil, len(data)
	}
	return data, len(data)
}

// SQLReferences preserves physical lines. A literal or annotation by itself
// is evidence in source, without establishing that the query ever runs.
func SQLReferences(file string, data []byte, q sqluse.Target, emit func(sqluse.Site)) bool {
	_, name, qualified := strings.Cut(q.Relation, ".")
	if !qualified {
		name = q.Relation
	}
	if !bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(name))) {
		return true
	}
	if path.Ext(file) == ".sql" {
		return q.Scan(string(data), 1, emit)
	}
	complete := true
	scan := func(s string, line int) {
		lower := strings.ToLower(s)
		if !strings.Contains(lower, strings.ToLower(name)) {
			return
		}
		// A log message mentioning a table may include an apostrophe
		// or an open parenthesis. Do not report it as malformed SQL.
		leading := strings.TrimSpace(lower)
		if !strings.HasPrefix(leading, "--") && !strings.HasPrefix(leading, "/*") && !strings.Contains(leading, ";") {
			word, _, _ := strings.Cut(leading, " ")
			if i := strings.IndexAny(word, "\t\r\n("); i >= 0 {
				word = word[:i]
			}
			switch word {
			case "select", "insert", "replace", "delete", "update", "create", "alter", "drop", "with":
			default:
				return
			}
		}
		if !q.Scan(s, line, emit) {
			complete = false
		}
	}
	switch path.Ext(file) {
	case ".go":
		prefix := func(src string, line int) {
			if !strings.Contains(strings.ToLower(src), strings.ToLower(name)) {
				return
			}
			q.UpdatePrefix(src, line, func(site sqluse.Site) {
				complete = false
				emit(site)
			})
		}
		if !goSQL(data, scan, prefix) {
			complete = false
		}
	case ".rs":
		src := string(data)
		last, line := 0, 1
		rustSource(src, false, func(offset int, s string) {
			line += strings.Count(src[last:offset], "\n")
			last = offset
			if !strings.ContainsAny(s, "\\{}") {
				scan(s, line)
			}
		})
	case ".java":
		return javaSQL(string(data), q, emit)
	}
	return complete
}

func goSQL(src []byte, scan, prefix func(string, int)) bool {
	var lex scanner.Scanner
	f := token.NewFileSet().AddFile("", -1, len(src))
	lex.Init(f, src, func(token.Position, string) {}, 0)
	var prev token.Token
	var pending string
	var line int
	for {
		pos, kind, lit := lex.Scan()
		if pending != "" {
			if kind == token.ADD {
				prefix(pending, line)
			} else {
				scan(pending, line)
			}
		}
		pending = ""
		if kind == token.EOF {
			break
		}
		if kind == token.STRING && prev != token.ADD {
			if value, err := strconv.Unquote(lit); err == nil && (lit[0] == '`' || !strings.Contains(value, "\n")) {
				pending, line = value, f.PositionFor(pos, false).Line
			}
		}
		prev = kind
	}
	return lex.ErrorCount == 0
}
