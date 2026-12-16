package discovery

import (
	"go/ast"
	"go/token"
	"net/url"
	"path"
	"strings"
)

// Field initializers and request helpers are scoped to an explicit local type.
// A single shallow copy of a receiver retains that type too.
func (v goHTTPValues) fieldName(sel *ast.SelectorExpr) string {
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj == nil || v.mutated[id.Obj] {
		return ""
	}
	typ, _ := localReceiver(id.Obj)
	if typ == "" {
		if d, ok := id.Obj.Decl.(*ast.AssignStmt); ok && len(d.Lhs) == 1 && len(d.Rhs) == 1 {
			if star, ok := d.Rhs[0].(*ast.StarExpr); ok {
				if src, ok := star.X.(*ast.Ident); ok && src.Obj != nil && !v.mutated[src.Obj] {
					typ, _ = localReceiver(src.Obj)
				}
			}
		}
	}
	if typ == "" {
		return ""
	}
	return typ + "." + sel.Sel.Name
}

func (v goHTTPValues) fromPackage(sel *ast.SelectorExpr, pkg string) bool {
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Obj == nil && v.imports[id.Name] == pkg
}

func goConcreteOrigin(raw string) string {
	if strings.HasPrefix(raw, "{") {
		if key, _, ok := strings.Cut(raw[1:], "}"); ok && key != "" {
			return "env:" + key
		}
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			return "host:" + strings.ToLower(u.Hostname())
		}
	}
	return ""
}

// Resolve all constructor/env initializers recorded for Type.Field.
// Reject conflicting concrete hosts/envs (e.g. two constructors targeting
// different domains), while retaining all compatible endpoint patterns.
func (v goHTTPValues) fieldValues(key string, urlMode bool, depth int) ([]string, bool) {
	if key == "" || depth > 12 || v.fieldMutated[key] {
		return nil, false
	}
	exprs := v.fields[key]
	envKey := v.fieldEnv[key]
	if len(exprs) == 0 && envKey == "" {
		return nil, false
	}
	var out []string
	seen := map[string]bool{}
	origin := ""
	add := func(val string) bool {
		if val == "" {
			return false
		}
		o := goConcreteOrigin(val)
		if o != "" {
			if origin != "" && origin != o {
				return false
			}
			origin = o
		}
		if !seen[val] {
			seen[val] = true
			out = append(out, val)
		}
		return true
	}
	if envKey != "" {
		if !add("{" + envKey + "}") {
			return nil, false
		}
	}
	for _, expr := range exprs {
		if expr == nil {
			return nil, false
		}
		var vals []string
		var ok bool
		if urlMode {
			vals, ok = v.urlValues(expr, depth+1)
		} else {
			var single string
			single, ok = v.path(expr, false, depth+1)
			if ok {
				vals = []string{single}
			}
		}
		if !ok || len(vals) == 0 {
			return nil, false
		}
		for _, val := range vals {
			if !add(val) {
				return nil, false
			}
		}
	}
	// If one constructor sets a concrete host/env and another sets an opaque
	// dynamic origin "{}" with no host, keep only when all origins agree.
	if origin != "" {
		for _, val := range out {
			if goConcreteOrigin(val) == "" {
				return nil, false
			}
		}
	}
	return out, len(out) > 0
}

func (v goHTTPValues) isURLParam(obj *ast.Object) bool {
	if obj == nil {
		return false
	}
	field, ok := obj.Decl.(*ast.Field)
	if !ok {
		return false
	}
	typ := field.Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	sel, ok := typ.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "URL" && v.fromPackage(sel, "net/url")
}

// Only interpret String and JoinPath on a URL traceable to net/url.Parse
// (or an explicit *url.URL parameter). Preserve a concrete or environment-based
// origin, including its base path.
func (v goHTTPValues) urlValue(x ast.Expr, depth int) (string, bool) {
	vals, ok := v.urlValues(x, depth)
	if !ok || len(vals) != 1 {
		return "", false
	}
	return vals[0], true
}

func (v goHTTPValues) urlValues(x ast.Expr, depth int) ([]string, bool) {
	if depth > 12 {
		return nil, false
	}
	switch expr := x.(type) {
	case *ast.StarExpr:
		return v.urlValues(expr.X, depth+1)
	case *ast.SelectorExpr:
		fieldKey := v.fieldName(expr)
		if fieldKey != "" && v.curBlock != nil {
			bk := urlFieldBlockKey{block: v.curBlock, field: fieldKey}
			if route := v.urlFieldPaths[bk]; route != nil && !v.urlFieldBlockMutated[bk] && route.End() < expr.Pos() {
				bases := v.fieldOriginBases(fieldKey, depth+1)
				return v.applyURLPathMutation(bases, nil, fieldKey, route, depth+1)
			}
		}
		return v.fieldValues(fieldKey, true, depth+1)
	case *ast.Ident:
		if expr.Obj == nil || v.mutated[expr.Obj] {
			break
		}
		if v.isURLParam(expr.Obj) {
			return []string{"{}"}, true
		}
		var rhs ast.Expr
		switch d := expr.Obj.Decl.(type) {
		case *ast.AssignStmt:
			if len(d.Rhs) == 1 && d.Tok == token.DEFINE {
				if first, ok := d.Lhs[0].(*ast.Ident); ok && first.Obj == expr.Obj {
					rhs = d.Rhs[0]
				}
			}
		case *ast.ValueSpec:
			if len(d.Names) == 1 && len(d.Values) == 1 && d.Names[0].Obj == expr.Obj {
				rhs = d.Values[0]
			}
		}
		if rhs != nil {
			bases, valid := v.urlValues(rhs, depth+1)
			route := v.urlPaths[expr.Obj]
			srcField := goURLCopyFieldName(v, rhs)
			if !valid {
				if route != nil && route.End() < expr.Pos() && isGoURLCopyExpr(rhs) {
					if srcField != "" && !v.fieldOriginMutated[srcField] {
						bases = v.fieldOriginBases(srcField, depth+1)
					} else {
						bases = []string{"{}"}
					}
				} else {
					return nil, false
				}
			}
			if route != nil && route.End() < expr.Pos() {
				return v.applyURLPathMutation(bases, expr.Obj, srcField, route, depth+1)
			}
			return bases, true
		}
	case *ast.CallExpr:
		sel, ok := expr.Fun.(*ast.SelectorExpr)
		if !ok || len(expr.Args) != 1 {
			break
		}
		switch sel.Sel.Name {
		case "Parse":
			if v.fromPackage(sel, "net/url") {
				return v.paths(expr.Args[0], depth+1)
			}
		case "JoinPath":
			if bases, ok := v.urlValues(sel.X, depth+1); ok {
				seg := v.constant(expr.Args[0])
				if seg == "" {
					if dyn, dynOK := v.path(expr.Args[0], false, depth+1); dynOK && strings.HasPrefix(dyn, "/") {
						seg = dyn
					}
				}
				return goJoinAllURLs(bases, seg)
			}
		case "ResolveReference":
			if bases, ok := v.urlValues(sel.X, depth+1); ok {
				return goReplaceAllURLPaths(bases, v.referencePath(expr.Args[0]))
			}
		}
	}
	return nil, false
}

func isGoURLCopyExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StarExpr:
		switch e.X.(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return true
		}
	case *ast.SelectorExpr:
		return true
	}
	return false
}

func goURLCopyFieldName(v goHTTPValues, expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		return v.fieldName(sel)
	}
	return ""
}

// fieldOriginBases extracts unambiguous origin base(s) for a field even when
// another block mutated its Path, falling back to opaque "{}" when unknown.
func (v goHTTPValues) fieldOriginBases(fieldKey string, depth int) []string {
	if fieldKey == "" || depth > 12 || v.fieldOriginMutated[fieldKey] {
		return []string{"{}"}
	}
	var out []string
	seen := map[string]bool{}
	origin := ""
	add := func(val string) bool {
		if val == "" {
			return false
		}
		o := goConcreteOrigin(val)
		if o != "" {
			if origin != "" && origin != o {
				return false
			}
			origin = o
		}
		if !seen[val] {
			seen[val] = true
			out = append(out, val)
		}
		return true
	}
	if envKey := v.fieldEnv[fieldKey]; envKey != "" {
		if !add("{" + envKey + "}") {
			return []string{"{}"}
		}
	}
	for _, expr := range v.fields[fieldKey] {
		if expr == nil {
			continue
		}
		vals, ok := v.urlValues(expr, depth+1)
		if !ok || len(vals) == 0 {
			return []string{"{}"}
		}
		for _, val := range vals {
			if !add(val) {
				return []string{"{}"}
			}
		}
	}
	if len(out) == 0 {
		return []string{"{}"}
	}
	return out
}

func (v goHTTPValues) matchesURLPathSelector(expr ast.Expr, obj *ast.Object, srcField string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Path" {
		return false
	}
	if obj != nil {
		if id, ok := sel.X.(*ast.Ident); ok && id.Obj == obj {
			return true
		}
	}
	if srcField != "" {
		if fieldSel, ok := sel.X.(*ast.SelectorExpr); ok && v.fieldName(fieldSel) == srcField {
			return true
		}
	}
	return false
}

// Handle `u.Path = "/internal/..."`, `u.Path = path.Join(u.Path, "/...")`,
// `u.Path = u.Path + "/..."`, and `u.Path += "/..."`.
func (v goHTTPValues) applyURLPathMutation(bases []string, obj *ast.Object, srcField string, route ast.Expr, depth int) ([]string, bool) {
	if call, ok := route.(*ast.CallExpr); ok && len(call.Args) >= 2 {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" && v.fromPackage(sel, "path") {
			if v.matchesURLPathSelector(call.Args[0], obj, srcField) {
				suffix, ok := v.joinPathArgs(call.Args[1:], depth+1)
				if !ok {
					return nil, false
				}
				if !strings.HasPrefix(suffix, "/") {
					suffix = "/" + suffix
				}
				return goJoinAllURLs(bases, suffix)
			}
		}
	}
	if bin, ok := route.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
		if v.matchesURLPathSelector(bin.X, obj, srcField) {
			suffix, ok := v.path(bin.Y, false, depth+1)
			if !ok {
				return nil, false
			}
			suffix = stripQueryAndFragment(suffix)
			if !strings.HasPrefix(suffix, "/") {
				suffix = "/" + suffix
			}
			return goJoinAllURLs(bases, suffix)
		}
	}
	target := v.constant(route)
	if target == "" {
		if dyn, ok := v.path(route, false, depth+1); ok && strings.HasPrefix(dyn, "/") {
			target = dyn
		}
	}
	return goReplaceAllURLPaths(bases, target)
}

func (v goHTTPValues) extractURLBuilder(fn *ast.FuncDecl, expr ast.Expr) (goURLBuilder, bool) {
	terms := flattenAdd(expr)
	if len(terms) != 2 {
		return goURLBuilder{}, false
	}
	pathID, ok := terms[1].(*ast.Ident)
	if !ok || pathID.Obj == nil || v.mutated[pathID.Obj] {
		return goURLBuilder{}, false
	}
	pidx, isPathParam := goParamIndex(fn, pathID.Obj)
	if !isPathParam {
		return goURLBuilder{}, false
	}
	baseExpr := terms[0]
	if call, ok := baseExpr.(*ast.CallExpr); ok && len(call.Args) == 2 {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok &&
			(sel.Sel.Name == "TrimRight" || sel.Sel.Name == "TrimSuffix") &&
			v.fromPackage(sel, "strings") && goLiteral(call.Args[1]) == "/" {
			baseExpr = call.Args[0]
		}
	}
	if baseID, ok := baseExpr.(*ast.Ident); ok && baseID.Obj != nil && !v.mutated[baseID.Obj] {
		if bidx, isBaseParam := goParamIndex(fn, baseID.Obj); isBaseParam && bidx != pidx {
			return goURLBuilder{baseIdx: bidx, pathIdx: pidx}, true
		}
	}
	if bases, ok := v.paths(baseExpr, 0); ok && len(bases) > 0 {
		for _, b := range bases {
			if b == "" || b == "{}" || strings.HasPrefix(b, "/") {
				return goURLBuilder{}, false
			}
		}
		return goURLBuilder{baseIdx: -1, pathIdx: pidx, bases: bases}, true
	}
	return goURLBuilder{}, false
}

func (v goHTTPValues) evalURLBuilderCall(expr *ast.CallExpr, depth int) ([]string, bool) {
	var builder goURLBuilder
	var ok bool
	switch fun := goUnwrapFun(expr.Fun).(type) {
	case *ast.Ident:
		builder, ok = v.urlBuilders[fun.Name]
	case *ast.SelectorExpr:
		if key := v.fieldName(fun); key != "" {
			builder, ok = v.urlBuilders[key]
		}
	}
	if !ok || builder.pathIdx >= len(expr.Args) {
		return nil, false
	}
	var bases []string
	if builder.baseIdx >= 0 {
		if builder.baseIdx >= len(expr.Args) {
			return nil, false
		}
		var bok bool
		bases, bok = v.paths(expr.Args[builder.baseIdx], depth+1)
		if !bok || len(bases) == 0 {
			return nil, false
		}
	} else {
		bases = builder.bases
	}
	pathVals, pok := v.paths(expr.Args[builder.pathIdx], depth+1)
	if !pok || len(pathVals) == 0 || len(bases)*len(pathVals) > 16 {
		return nil, false
	}
	var out []string
	for _, b := range bases {
		for _, p := range pathVals {
			clean := stripQueryAndFragment(p)
			if !strings.HasPrefix(clean, "/") || strings.Contains(clean, "..") || len(b)+len(clean) > 4096 {
				continue
			}
			out = append(out, strings.TrimSuffix(b, "/")+clean)
		}
	}
	return out, len(out) > 0
}

func (v goHTTPValues) joinPathArgs(args []ast.Expr, depth int) (string, bool) {
	if len(args) == 0 || len(args) > 12 {
		return "", false
	}
	var segs []string
	for _, arg := range args {
		p, ok := v.path(arg, false, depth+1)
		if !ok || p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, "?#%") {
			return "", false
		}
		segs = append(segs, p)
	}
	joined := path.Join(segs...)
	if joined == "" || joined == "." || strings.Contains(joined, "..") {
		return "", false
	}
	return joined, true
}

func goJoinAllURLs(bases []string, route string) ([]string, bool) {
	var out []string
	for _, b := range bases {
		joined, ok := goJoinURL(b, route)
		if !ok {
			return nil, false
		}
		out = append(out, joined)
	}
	return out, len(out) > 0
}

func goReplaceAllURLPaths(bases []string, route string) ([]string, bool) {
	var out []string
	for _, b := range bases {
		replaced, ok := goReplaceURLPath(b, route)
		if !ok {
			return nil, false
		}
		out = append(out, replaced)
	}
	return out, len(out) > 0
}

// ResolveReference(&url.URL{Path: route}) replaces only the path. Any
// additional field could also change the destination.
func (v goHTTPValues) referencePath(x ast.Expr) string {
	addr, ok := x.(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return ""
	}
	lit, ok := addr.X.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return ""
	}
	typ, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || typ.Sel.Name != "URL" || !v.fromPackage(typ, "net/url") {
		return ""
	}
	if pair, ok := lit.Elts[0].(*ast.KeyValueExpr); ok {
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Path" {
			return v.constant(pair.Value)
		}
	}
	return ""
}

func goReplaceURLPath(base, route string) (string, bool) {
	if strings.HasPrefix(base, "{") {
		if key, _, ok := strings.Cut(base, "}"); ok {
			return goJoinURL(key+"}", route)
		}
	}
	if u, err := url.Parse(base); err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") {
		return goJoinURL(u.Scheme+"://"+u.Host, route)
	}
	return "", false
}

func goJoinURL(base, route string) (string, bool) {
	if !strings.HasPrefix(route, "/") || path.Clean(route) != route ||
		strings.ContainsAny(route, "?#%") || strings.ContainsAny(base, "?#") || len(base)+len(route) > 4096 {
		return "", false
	}
	return strings.TrimSuffix(base, "/") + route, true
}

type goRequestHelper struct {
	method     string   // fixed HTTP method, or "" if methodIdx >= 0
	methodIdx  int      // parameter index supplying HTTP method, or -1
	pathIdx    int      // parameter index supplying path/URL, or -1
	pathPrefix string   // literal path prefix prepended to pathIdx arg
	pathSuffix string   // literal path suffix appended to pathIdx arg
	bases      []string // base URL(s) from receiver/client field (empty when path arg carries full URL/path)
	fixedPaths []string // fixed resolved URL(s) when pathIdx < 0
	joinMode   bool     // true for URL.JoinPath / URL.Path replacement semantics
	replaceURL bool     // true for u.Path = param (replaces path on base origin)
}

func (h goRequestHelper) valid() bool {
	return (h.method != "" || h.methodIdx >= 0) && (h.pathIdx >= 0 || len(h.fixedPaths) > 0)
}

func goParamIndex(fn *ast.FuncDecl, obj *ast.Object) (int, bool) {
	if obj == nil || fn.Type.Params == nil {
		return -1, false
	}
	i := 0
	for _, param := range fn.Type.Params.List {
		if len(param.Names) == 0 {
			i++
			continue
		}
		for _, id := range param.Names {
			if id.Obj == obj {
				if typ, ok := param.Type.(*ast.Ident); ok && typ.Name == "string" {
					return i, true
				}
				return -1, false
			}
			i++
		}
	}
	return -1, false
}

// Analyze same-file request helpers (methods and package-level functions,
// including generic wrappers). Supports 1-2 hops, fixed method + path param,
// method param + fixed path, and method param + path param.
func (v goHTTPValues) requestHelpers(file *ast.File) map[string]goRequestHelper {
	out := map[string]goRequestHelper{}
	duplicates := map[string]bool{}
	var funcs []*ast.FuncDecl
	keys := map[*ast.FuncDecl]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		key := fn.Name.Name
		if fn.Recv != nil {
			if len(fn.Recv.List) != 1 {
				continue
			}
			typ := localTypeName(fn.Recv.List[0].Type)
			if typ == "" {
				continue
			}
			key = typ + "." + fn.Name.Name
		}
		if _, seen := keys[fn]; seen {
			continue
		}
		if _, exists := out[key]; exists {
			duplicates[key] = true
			delete(out, key)
			continue
		}
		out[key] = goRequestHelper{methodIdx: -1, pathIdx: -1}
		keys[fn] = key
		funcs = append(funcs, fn)
	}
	// Pass 1: direct http.NewRequest / http.NewRequestWithContext helpers.
	for _, fn := range funcs {
		key := keys[fn]
		if duplicates[key] {
			continue
		}
		var request *ast.CallExpr
		count := 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if name := goCallName(c); name == "NewRequest" || name == "NewRequestWithContext" {
					request, count = c, count+1
				}
			}
			return true
		})
		if count == 1 {
			if h := v.requestHelper(fn, request); h.valid() {
				out[key] = h
			}
		}
	}
	// Pass 2 & Pass 3: up to 2 wrapper hops calling a Pass-1 or Pass-2 helper
	// (e.g. generic listAll calling fetchPage calling c.doJSON, including same-package helpers).
	lookupInner := func(c *ast.CallExpr) goRequestHelper {
		switch fun := goUnwrapFun(c.Fun).(type) {
		case *ast.SelectorExpr:
			if key := v.fieldName(fun); key != "" {
				if h := out[key]; h.valid() {
					return h
				}
				if h, ok := v.index.samePackageRequestHelper(v.file, key); ok && h.valid() {
					return h
				}
			}
		case *ast.Ident:
			if h := out[fun.Name]; h.valid() {
				return h
			}
			if h, ok := v.index.samePackageRequestHelper(v.file, fun.Name); ok && h.valid() {
				return h
			}
		}
		return goRequestHelper{methodIdx: -1, pathIdx: -1}
	}
	for range 2 {
		progress := false
		for _, fn := range funcs {
			key := keys[fn]
			if duplicates[key] || out[key].valid() {
				continue
			}
			var innerCall *ast.CallExpr
			var innerHelper goRequestHelper
			count := 0
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if _, nested := n.(*ast.FuncLit); nested {
					return false
				}
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if h := lookupInner(c); h.valid() {
					innerCall, innerHelper, count = c, h, count+1
				}
				return true
			})
			if count == 1 {
				if composed := v.composeRequestHelper(fn, innerCall, innerHelper); composed.valid() {
					out[key] = composed
					progress = true
				}
			}
		}
		if !progress {
			break
		}
	}
	// Clean out empty entries.
	for k, h := range out {
		if !h.valid() {
			delete(out, k)
		}
	}
	return out
}

func (v goHTTPValues) composeRequestHelper(fn *ast.FuncDecl, call *ast.CallExpr, inner goRequestHelper) goRequestHelper {
	res := goRequestHelper{
		method:     inner.method,
		methodIdx:  -1,
		pathIdx:    -1,
		pathPrefix: inner.pathPrefix,
		pathSuffix: inner.pathSuffix,
		bases:      inner.bases,
		fixedPaths: inner.fixedPaths,
		joinMode:   inner.joinMode,
		replaceURL: inner.replaceURL,
	}
	if inner.method == "" && inner.methodIdx >= 0 {
		if inner.methodIdx >= len(call.Args) {
			return goRequestHelper{methodIdx: -1, pathIdx: -1}
		}
		arg := call.Args[inner.methodIdx]
		if m := v.method(arg); m != "" {
			res.method = m
		} else if id, ok := arg.(*ast.Ident); ok && !v.mutated[id.Obj] {
			if idx, ok := goParamIndex(fn, id.Obj); ok {
				res.methodIdx = idx
			} else {
				return goRequestHelper{methodIdx: -1, pathIdx: -1}
			}
		} else {
			return goRequestHelper{methodIdx: -1, pathIdx: -1}
		}
	}
	if inner.pathIdx >= 0 {
		if inner.pathIdx >= len(call.Args) {
			return goRequestHelper{methodIdx: -1, pathIdx: -1}
		}
		arg := call.Args[inner.pathIdx]
		if pidx, pre, suf, ok := v.extractLinearParam(fn, arg); ok {
			res.pathIdx = pidx
			res.pathPrefix = inner.pathPrefix + pre
			res.pathSuffix = suf + inner.pathSuffix
		} else if vals, ok := v.paths(arg, 0); ok && len(vals) > 0 {
			// Fixed path supplied by outer wrapper!
			var fixed []string
			for _, val := range vals {
				full := inner.pathPrefix + val + inner.pathSuffix
				if len(inner.bases) > 0 {
					for _, b := range inner.bases {
						var u string
						var uok bool
						if inner.replaceURL {
							u, uok = goReplaceURLPath(b, full)
						} else if inner.joinMode {
							u, uok = goJoinURL(b, full)
						} else {
							cleanPath := stripQueryAndFragment(full)
							if strings.HasPrefix(cleanPath, "/") && !strings.Contains(cleanPath, "..") {
								u, uok = strings.TrimSuffix(b, "/")+cleanPath, true
							}
						}
						if uok {
							fixed = append(fixed, u)
						}
					}
				} else if strings.HasPrefix(full, "/") || strings.HasPrefix(full, "http://") || strings.HasPrefix(full, "https://") || strings.HasPrefix(full, "{") {
					fixed = append(fixed, full)
				}
			}
			if len(fixed) == 0 {
				return goRequestHelper{methodIdx: -1, pathIdx: -1}
			}
			res.fixedPaths = fixed
			res.bases = nil
			res.pathPrefix = ""
			res.pathSuffix = ""
		} else {
			return goRequestHelper{methodIdx: -1, pathIdx: -1}
		}
	}
	return res
}

func (v goHTTPValues) requestHelper(fn *ast.FuncDecl, c *ast.CallExpr) goRequestHelper {
	empty := goRequestHelper{methodIdx: -1, pathIdx: -1}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || !v.fromPackage(sel, "net/http") {
		return empty
	}
	index := 0
	if sel.Sel.Name == "NewRequestWithContext" {
		index = 1
	}
	if len(c.Args) != index+3 {
		return empty
	}
	res := goRequestHelper{methodIdx: -1, pathIdx: -1}
	if m := v.method(c.Args[index]); m != "" {
		res.method = m
	} else if id, ok := c.Args[index].(*ast.Ident); ok && !v.mutated[id.Obj] {
		if idx, ok := goParamIndex(fn, id.Obj); ok {
			res.methodIdx = idx
		} else {
			return empty
		}
	} else {
		return empty
	}
	urlArg := c.Args[index+1]
	// Case 1: base.JoinPath(pathParam).String()
	if str, ok := urlArg.(*ast.CallExpr); ok && goCallName(str) == "String" && len(str.Args) == 0 {
		if stringSel, ok := str.Fun.(*ast.SelectorExpr); ok {
			if join, ok := stringSel.X.(*ast.CallExpr); ok && len(join.Args) == 1 {
				if joinSel, ok := join.Fun.(*ast.SelectorExpr); ok && joinSel.Sel.Name == "JoinPath" {
					if bases, ok := v.urlValues(joinSel.X, 0); ok {
						if arg, isID := join.Args[0].(*ast.Ident); isID && arg.Obj != nil && !v.mutated[arg.Obj] {
							if pidx, ok := goParamIndex(fn, arg.Obj); ok {
								res.pathIdx = pidx
								res.bases = bases
								res.joinMode = true
								return res
							}
						}
					}
				}
			}
			// Case 2: u := *base; u.Path = pathParam; u.String()
			if uid, ok := stringSel.X.(*ast.Ident); ok && uid.Obj != nil && !v.mutated[uid.Obj] {
				if route := v.urlPaths[uid.Obj]; route != nil && route.End() < uid.Pos() {
					if d, ok := uid.Obj.Decl.(*ast.AssignStmt); ok && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
						bases, valid := v.urlValues(d.Rhs[0], 0)
						if !valid && isGoURLCopyExpr(d.Rhs[0]) {
							bases, valid = []string{"{}"}, true
						}
						if valid {
							if pidx, pre, suf, ok := v.extractLinearParam(fn, route); ok {
								res.pathIdx = pidx
								res.pathPrefix = pre
								res.pathSuffix = suf
								res.bases = bases
								res.joinMode = true
								res.replaceURL = true
								return res
							}
						}
					}
				}
			}
		}
	}
	// Case 3: base + pathParam / base + "/prefix" + pathParam / bare pathParam / fmt.Sprintf("%s%s", base, pathParam)
	if bases, pidx, pre, suf, ok := v.extractRequestURLParam(fn, urlArg); ok {
		res.pathIdx = pidx
		res.pathPrefix = pre
		res.pathSuffix = suf
		res.bases = bases
		return res
	}
	// Case 4: Fixed path inside helper (only useful when method is a parameter!).
	if res.methodIdx >= 0 {
		if fixed, ok := v.paths(urlArg, 0); ok && len(fixed) > 0 {
			var valid []string
			for _, f := range fixed {
				raw, env := splitOrigin(f)
				if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") || env != "" {
					valid = append(valid, f)
				}
			}
			if len(valid) > 0 {
				res.fixedPaths = valid
				return res
			}
		}
	}
	return empty
}

// Match an expression of the form [base +] [literal +] param [+ literal],
// or bare param, or fmt.Sprintf("%s%s", base, param).
func (v goHTTPValues) extractRequestURLParam(fn *ast.FuncDecl, expr ast.Expr) (bases []string, pathIdx int, prefix, suffix string, ok bool) {
	// Unwrap local `:=` variable holding the URL expression (e.g. `u := c.endpoint + path`).
	if id, isID := expr.(*ast.Ident); isID && id.Obj != nil && !v.mutated[id.Obj] {
		if pidx, isParam := goParamIndex(fn, id.Obj); isParam {
			return nil, pidx, "", "", true
		}
		if d, isDef := id.Obj.Decl.(*ast.AssignStmt); isDef && len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
			expr = d.Rhs[0]
		}
	}
	if call, isCall := expr.(*ast.CallExpr); isCall && goCallName(call) == "Sprintf" && len(call.Args) == 3 {
		if fmtStr := v.constant(call.Args[0]); fmtStr == "%s%s" || fmtStr == "%s/%s" {
			if id, isID := call.Args[2].(*ast.Ident); isID && !v.mutated[id.Obj] {
				if pidx, isParam := goParamIndex(fn, id.Obj); isParam {
					if b, bok := v.paths(call.Args[1], 0); bok && len(b) > 0 {
						pre := ""
						if fmtStr == "%s/%s" {
							pre = "/"
						}
						return b, pidx, pre, "", true
					}
				}
			}
		}
	}
	terms := flattenAdd(expr)
	if len(terms) == 0 || len(terms) > 8 {
		return nil, -1, "", "", false
	}
	paramPos := -1
	pidx := -1
	for i, t := range terms {
		if id, isID := t.(*ast.Ident); isID && !v.mutated[id.Obj] {
			if idx, isParam := goParamIndex(fn, id.Obj); isParam {
				if paramPos >= 0 {
					return nil, -1, "", "", false
				}
				paramPos = i
				pidx = idx
			}
		}
	}
	if paramPos < 0 {
		return nil, -1, "", "", false
	}
	// Resolve terms before paramPos into optional base(s) + literal prefix.
	startIdx := 0
	if paramPos > 0 {
		first := terms[0]
		if c := v.constant(first); c == "" {
			// Leading term is a non-constant base (e.g. c.endpoint or os.Getenv("...")).
			b, bok := v.paths(first, 0)
			if !bok || len(b) == 0 {
				return nil, -1, "", "", false
			}
			bases = b
			startIdx = 1
		}
	}
	var preBuf, sufBuf strings.Builder
	for i := startIdx; i < paramPos; i++ {
		c := v.constant(terms[i])
		if c == "" {
			return nil, -1, "", "", false
		}
		preBuf.WriteString(c)
	}
	for i := paramPos + 1; i < len(terms); i++ {
		c := v.constant(terms[i])
		if c == "" {
			return nil, -1, "", "", false
		}
		sufBuf.WriteString(c)
	}
	return bases, pidx, preBuf.String(), sufBuf.String(), true
}

// Match [literal +] param [+ literal] (no dynamic base), allowing trailing
// query-string concatenations (e.g. `p + "?cursor=" + cursor`) or `fmt.Sprintf("%s?...", p, ...)`.
func (v goHTTPValues) extractLinearParam(fn *ast.FuncDecl, expr ast.Expr) (pathIdx int, prefix, suffix string, ok bool) {
	if id, isID := expr.(*ast.Ident); isID && id.Obj != nil && !v.mutated[id.Obj] {
		if pidx, isParam := goParamIndex(fn, id.Obj); isParam {
			return pidx, "", "", true
		}
		if d, isDef := id.Obj.Decl.(*ast.AssignStmt); isDef && len(d.Lhs) == 1 && len(d.Rhs) == 1 && d.Tok == token.DEFINE {
			expr = d.Rhs[0]
		}
	}
	if call, isCall := expr.(*ast.CallExpr); isCall && goCallName(call) == "Sprintf" && len(call.Args) >= 2 {
		if fmtStr := v.constant(call.Args[0]); strings.HasPrefix(fmtStr, "%s?") || strings.HasPrefix(fmtStr, "%s#") {
			if id, isID := call.Args[1].(*ast.Ident); isID && !v.mutated[id.Obj] {
				if pidx, isParam := goParamIndex(fn, id.Obj); isParam {
					return pidx, "", "", true
				}
			}
		}
	}
	terms := flattenAdd(expr)
	if len(terms) == 0 || len(terms) > 8 {
		return -1, "", "", false
	}
	paramPos := -1
	pidx := -1
	for i, t := range terms {
		if id, isID := t.(*ast.Ident); isID && !v.mutated[id.Obj] {
			if idx, isParam := goParamIndex(fn, id.Obj); isParam {
				if paramPos >= 0 {
					return -1, "", "", false
				}
				paramPos = i
				pidx = idx
			}
		}
	}
	if paramPos < 0 {
		return -1, "", "", false
	}
	var preBuf, sufBuf strings.Builder
	for i := 0; i < paramPos; i++ {
		c := v.constant(terms[i])
		if c == "" {
			return -1, "", "", false
		}
		preBuf.WriteString(c)
	}
	for i := paramPos + 1; i < len(terms); i++ {
		c := v.constant(terms[i])
		if c == "" {
			return -1, "", "", false
		}
		if idx := strings.IndexAny(c, "?#"); idx >= 0 {
			sufBuf.WriteString(c[:idx])
			break
		}
		sufBuf.WriteString(c)
	}
	return pidx, preBuf.String(), sufBuf.String(), true
}

func flattenAdd(expr ast.Expr) []ast.Expr {
	var out []ast.Expr
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		switch x := e.(type) {
		case *ast.ParenExpr:
			walk(x.X)
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				walk(x.X)
				walk(x.Y)
				return
			}
			out = append(out, e)
		default:
			out = append(out, e)
		}
	}
	walk(expr)
	return out
}
