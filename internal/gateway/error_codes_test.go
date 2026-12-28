package gateway

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// consoleCodes are sent by /admin/api, /portal/api and /auth only.
var consoleCodes = []string{"fixed_names_changed", "model_name_taken", "slot_name_conflict", "session_not_ended", "origin_mismatch"}

// codeTypes tells for each struct with a Code field whether a client gets it.
// A new type has to be added here with the answer.
var codeTypes = map[string]bool{
	"RoutingPolicyError":        true,
	"RequestError":              true,
	"ResponsesTranslationError": true,
	"IRStrictField":             true,
	"":                          true,  // an entry of []IRStrictField
	"DecisionValidationError":   false, // chooses a sentence, the code is invalid_request
	"ProviderError":             false, // what a provider said, for the records
	"EmbeddedError":             false, // what a provider said
	"FailureSignal":             false, // what a provider said
	"AuthzDecision":             false, // tools: chooses a sentence
	"catalogErrorBody":          false, // filled by writeActionableError
}

// codeSource finds the error codes in the source, so that a new one cannot be
// forgotten. It fails on an expression that it cannot follow.
type codeSource struct {
	t     *testing.T
	fset  *token.FileSet
	pkgs  map[string][]*ast.File
	seen  map[ast.Expr]bool
	found map[string]string // code -> first place
}

func (s *codeSource) add(code string, at ast.Node) {
	if _, ok := s.found[code]; !ok {
		p := s.fset.Position(at.Pos())
		s.found[code] = filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
	}
}

func (s *codeSource) function(pkg, name string) *ast.FuncDecl {
	for _, f := range s.pkgs[pkg] {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
				return fn
			}
		}
	}
	return nil
}

func (s *codeSource) constant(pkg, name string) ast.Expr {
	for _, f := range s.pkgs[pkg] {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				v := spec.(*ast.ValueSpec)
				for i, n := range v.Names {
					if n.Name == name && i < len(v.Values) {
						return v.Values[i]
					}
				}
			}
		}
	}
	return nil
}

func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// follow adds every text that e can have. result selects a value of a call.
func (s *codeSource) follow(pkg string, fn *ast.FuncDecl, e ast.Expr, result int) {
	if s.seen[e] {
		return
	}
	s.seen[e] = true
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if code, err := strconv.Unquote(e.Value); err == nil && code != "" {
				s.add(code, e)
			}
		}
		return
	case *ast.SelectorExpr:
		// x.Code was found where the struct was made, http.StatusX is Gemini's number.
		if e.Sel.Name == "Code" || strings.HasPrefix(e.Sel.Name, "Status") {
			return
		}
		if e.Sel.Name == "IncompleteReason" {
			s.eachField("IncompleteReason", func(p string, f *ast.FuncDecl, _ string, v ast.Expr) {
				if id, ok := v.(*ast.Ident); ok && id.Name == "errCode" { // the others are reasons to stop
					s.follow(p, f, v, 0)
				}
			})
			return
		}
	case *ast.CallExpr:
		if calledName(e) == "firstNonEmpty" {
			for _, a := range e.Args {
				s.follow(pkg, fn, a, 0)
			}
			return
		}
		if callee := s.function(pkg, calledName(e)); callee != nil {
			ast.Inspect(callee.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if r, ok := n.(*ast.ReturnStmt); ok && result < len(r.Results) {
					s.follow(pkg, callee, r.Results[result], 0)
				}
				return true
			})
			return
		}
	case *ast.Ident:
		if v := s.constant(pkg, e.Name); v != nil {
			s.follow(pkg, fn, v, 0)
			return
		}
		if s.assigned(pkg, fn, e.Name) || s.passed(pkg, fn, e.Name) {
			return
		}
	}
	s.t.Errorf("%s: cannot tell which error code this is; name it here", s.fset.Position(e.Pos()))
}

func (s *codeSource) assigned(pkg string, fn *ast.FuncDecl, name string) (ok bool) {
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		a, is := n.(*ast.AssignStmt)
		if !is {
			return true
		}
		for i, l := range a.Lhs {
			if id, is := l.(*ast.Ident); is && id.Name == name {
				ok = true
				if len(a.Rhs) == len(a.Lhs) {
					s.follow(pkg, fn, a.Rhs[i], 0)
				} else {
					s.follow(pkg, fn, a.Rhs[0], i)
				}
			}
		}
		return true
	})
	return ok
}

// passed follows a parameter to every call of its function.
func (s *codeSource) passed(pkg string, fn *ast.FuncDecl, name string) bool {
	i := 0
	for _, field := range fn.Type.Params.List {
		for _, n := range field.Names {
			if n.Name == name {
				s.eachCall(fn.Name.Name, func(p string, caller *ast.FuncDecl, call *ast.CallExpr) { s.follow(p, caller, call.Args[i], 0) })
				return true
			}
			i++
		}
	}
	return false
}

func (s *codeSource) eachNode(visit func(pkg string, fn *ast.FuncDecl, n ast.Node)) {
	for pkg, files := range s.pkgs {
		for _, f := range files {
			for _, d := range f.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
					ast.Inspect(fn.Body, func(n ast.Node) bool { visit(pkg, fn, n); return true })
				}
			}
		}
	}
}

func (s *codeSource) eachCall(name string, visit func(string, *ast.FuncDecl, *ast.CallExpr)) {
	s.eachNode(func(pkg string, fn *ast.FuncDecl, n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok && calledName(call) == name {
			visit(pkg, fn, call)
		}
	})
}

func (s *codeSource) eachField(name string, visit func(pkg string, fn *ast.FuncDecl, typ string, v ast.Expr)) {
	s.eachNode(func(pkg string, fn *ast.FuncDecl, n ast.Node) {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return
		}
		typ := ""
		switch t := lit.Type.(type) {
		case *ast.Ident:
			typ = t.Name
		case *ast.SelectorExpr:
			typ = t.Sel.Name
		}
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == name {
					visit(pkg, fn, typ, kv.Value)
				}
			}
		}
	})
}

// eachErrorObject visits "code" in the maps that are written as an error.
func (s *codeSource) eachErrorObject(visit func(pkg string, fn *ast.FuncDecl, v ast.Expr)) {
	s.eachNode(func(pkg string, fn *ast.FuncDecl, n ast.Node) {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return
		}
		if _, ok := lit.Type.(*ast.MapType); !ok && lit.Type != nil {
			return
		}
		var code ast.Expr
		message := false
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.BasicLit); ok {
					switch key.Value {
					case `"code"`:
						code = kv.Value
					case `"message"`:
						message = true
					}
				}
			}
		}
		if code != nil && message {
			visit(pkg, fn, code)
		}
	})
}

func TestEveryErrorCodeIsListed(t *testing.T) {
	s := &codeSource{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}, seen: map[ast.Expr]bool{}, found: map[string]string{}}
	for _, dir := range []string{"gateway", "model", "provider"} {
		err := filepath.WalkDir("../"+dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(s.fset, path, nil, 0)
			s.pkgs[filepath.Dir(path)] = append(s.pkgs[filepath.Dir(path)], f)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	s.eachCall("writeActionableError", func(pkg string, fn *ast.FuncDecl, call *ast.CallExpr) {
		calls++
		s.follow(pkg, fn, call.Args[2], 0)
	})
	for code, place := range s.found {
		if errorCatalog[code] == nil {
			t.Errorf("%s sends %q without a message", place, code)
		}
	}
	s.eachField("Code", func(pkg string, fn *ast.FuncDecl, typ string, v ast.Expr) {
		sent, known := codeTypes[typ]
		if !known {
			t.Errorf("%s: does a client get the code of %q? Say so in codeTypes", s.fset.Position(v.Pos()), typ)
		}
		if sent {
			s.follow(pkg, fn, v, 0)
		}
	})
	s.eachErrorObject(func(pkg string, fn *ast.FuncDecl, v ast.Expr) { s.follow(pkg, fn, v, 0) })
	if calls < 30 || len(s.found) < 50 {
		t.Fatalf("the search finds too little: %d calls, %d codes", calls, len(s.found))
	}
	for code, place := range s.found {
		if _, ok := modelErrorCodes[code]; !ok && !slices.Contains(consoleCodes, code) {
			t.Errorf("%s sends %q, which modelErrorCodes does not have", place, code)
		}
	}
	for code := range modelErrorCodes {
		if s.found[code] == "" {
			t.Errorf("no source sends %q any more", code)
		}
	}
}
