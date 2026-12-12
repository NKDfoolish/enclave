// Command doccheck reports every Go function and method whose doc comment is missing or does
// not start with the function's name.
//
// The repo rule (docs/conventions.md) is that every function, exported or not, starts with a
// short comment saying what it does, in the Go form "Name does X". golangci-lint only checks
// exported names, so this small tool covers the rest. Test files and generated code are skipped.
//
// Usage: go run ./scripts/doccheck [dir ...]   (default: .)
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// skippedDirs are directories whose Go files are generated or vendored, not written by hand.
var skippedDirs = map[string]bool{".git": true, "gen": true, "db": true, "node_modules": true, "testdata": true}

// main walks the given directories and exits with status 1 if any function is badly documented.
func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}

	var missing []string
	for _, root := range roots {
		found, err := undocumentedFuncs(root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "doccheck:", err)
			os.Exit(2)
		}
		missing = append(missing, found...)
	}

	for _, line := range missing {
		fmt.Println(line)
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "doccheck: %d functions need a doc comment that starts with their name\n", len(missing))
		os.Exit(1)
	}
}

// undocumentedFuncs returns "file:line: name: problem" for each badly documented function under root.
func undocumentedFuncs(root string) ([]string, error) {
	var missing []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if skippedDirs[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !isHandWrittenGo(path) {
			return nil
		}
		found, err := undocumentedInFile(path)
		if err != nil {
			return err
		}
		missing = append(missing, found...)
		return nil
	})
	return missing, err
}

// isHandWrittenGo reports whether path is a non-test, non-generated Go source file.
func isHandWrittenGo(path string) bool {
	return strings.HasSuffix(path, ".go") &&
		!strings.HasSuffix(path, "_test.go") &&
		!strings.HasSuffix(path, ".pb.go")
}

// undocumentedInFile parses one file and lists its functions with a missing or misnamed doc comment.
func undocumentedInFile(path string) ([]string, error) {
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, path, nil, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if ast.IsGenerated(file) {
		return nil, nil
	}

	var missing []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		problem := docProblem(fn)
		if problem == "" {
			continue
		}
		position := fileSet.Position(fn.Pos())
		missing = append(missing, fmt.Sprintf("%s:%d: %s: %s", path, position.Line, funcName(fn), problem))
	}
	return missing, nil
}

// docProblem describes what is wrong with fn's doc comment, or returns "" if it is fine.
// The comment must exist and start with the function name, optionally after "A", "An" or "The".
func docProblem(fn *ast.FuncDecl) string {
	if fn.Doc == nil {
		return "no doc comment"
	}
	words := strings.Fields(fn.Doc.Text())
	if len(words) > 1 && (words[0] == "A" || words[0] == "An" || words[0] == "The") {
		words = words[1:]
	}
	if len(words) == 0 || words[0] != fn.Name.Name {
		return "doc comment must start with " + fn.Name.Name
	}
	return ""
}

// funcName returns "Name" for a function or "Type.Name" for a method.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiverType := fn.Recv.List[0].Type
	if star, ok := receiverType.(*ast.StarExpr); ok {
		receiverType = star.X
	}
	if generic, ok := receiverType.(*ast.IndexExpr); ok {
		receiverType = generic.X
	}
	if ident, ok := receiverType.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}
