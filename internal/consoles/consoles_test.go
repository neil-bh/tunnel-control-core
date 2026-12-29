// Package consoles only holds a test over the app's source.
package consoles

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The app has no console, so Windows opens a window (a whole Windows Terminal, where that is the default) for every
// console program it starts, unless the command is hidden. This test fails when a command is started unhidden.

// noConsole are the programs that need no hiding: the app itself and rundll32 have no console, and the last two run
// on Linux only.
var noConsole = []string{"p.Exe()", "s.upd.ExePath", "upd.ExePath", `"rundll32"`, `"xdg-open"`, `"ss"`}

// hiders are the functions that hide the command they are given.
var hiders = []string{"hideWindow", "HideConsole", "hidden", "hide"}

func source(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, n)
	return b.String()
}

func calleeName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// unhidden returns the position of every command in file that is neither hidden nor in noConsole.
func unhidden(fset *token.FileSet, file *ast.File) (bad []string, commands int) {
	for _, decl := range file.Decls {
		hiddenVars := map[string]bool{}        // variables that are hidden somewhere in this declaration
		ok := map[ast.Node]bool{}              // commands hidden where they are made
		assigned := map[*ast.CallExpr]string{} // the variable a command is put in
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if slices.Contains(hiders, calleeName(n)) && len(n.Args) == 1 {
					ok[n.Args[0]] = true
					if v, isVar := n.Args[0].(*ast.Ident); isVar {
						hiddenVars[v.Name] = true
					}
				}
			case *ast.AssignStmt:
				for i, r := range n.Rhs {
					if c, isCall := r.(*ast.CallExpr); isCall && len(n.Lhs) == len(n.Rhs) {
						assigned[c] = source(fset, n.Lhs[i])
					}
					if l, isSel := n.Lhs[min(i, len(n.Lhs)-1)].(*ast.SelectorExpr); isSel && l.Sel.Name == "SysProcAttr" &&
						strings.Contains(source(fset, r), "HideWindow: true") {
						hiddenVars[source(fset, l.X)] = true
					}
				}
			}
			return true
		})
		ast.Inspect(decl, func(n ast.Node) bool {
			if lit, isLit := n.(*ast.CompositeLit); isLit && lit.Type != nil && source(fset, lit.Type) == "exec.Cmd" {
				bad = append(bad, fset.Position(n.Pos()).String()+": make it with exec.Command, so this test can follow it")
			}
			c, isCall := n.(*ast.CallExpr)
			if !isCall {
				return true
			}
			name := source(fset, c.Fun)
			arg := 0
			switch name {
			case "exec.Command":
			case "exec.CommandContext":
				arg = 1
			case "os.StartProcess", "syscall.StartProcess", "syscall.CreateProcess", "windows.CreateProcess":
				bad = append(bad, fset.Position(n.Pos()).String()+": "+name)
				return true
			default:
				return true
			}
			commands++
			if ok[c] || hiddenVars[assigned[c]] || slices.Contains(noConsole, source(fset, c.Args[arg])) {
				return true
			}
			bad = append(bad, fset.Position(n.Pos()).String()+": "+source(fset, c))
			return true
		})
	}
	return bad, commands
}

func TestEveryConsoleProgramIsStartedHidden(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	commands := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		bad, n := unhidden(fset, file)
		commands += n
		for _, b := range bad {
			t.Errorf("opens a console window on Windows: %s", b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if commands < 10 {
		t.Fatalf("found only %d commands; is this test still looking at the app's source?", commands)
	}
}

func TestUnhiddenCommandsAreFound(t *testing.T) {
	for body, want := range map[string]int{
		`out, _ := exec.Command(sshExe, "-G", host).Output(); _ = out`:                             1,
		`cmd := exec.CommandContext(ctx, sshExe); cmd.Run()`:                                       1,
		`cmd := exec.Command(sshExe); hideWindow(cmd); cmd.Run()`:                                  0,
		`hidden(exec.Command("powershell.exe")).Run()`:                                             0,
		`cmd := exec.Command("cmd.exe"); cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}`: 0,
		`cmd := exec.Command("cmd.exe"); cmd.SysProcAttr = &syscall.SysProcAttr{}`:                 1,
		`exec.Command(p.Exe()).Start()`:                                                            0,
		`a := exec.Command("x"); b := exec.Command("y"); hideWindow(b); _ = a`:                     1,
		`cmd := &exec.Cmd{Path: "x"}; _ = cmd`:                                                     1,
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "x.go", "package x\nfunc f() {"+body+"}", 0)
		if err != nil {
			t.Fatal(err)
		}
		if bad, _ := unhidden(fset, file); len(bad) != want {
			t.Errorf("%s\n got %v, want %d", body, bad, want)
		}
	}
}
