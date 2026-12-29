package evaluator

import (
	"fmt"
	"reflect"
	"sort"

	"github.com/standardbeagle/slop/internal/ast"
	"github.com/standardbeagle/slop/internal/lexer"
)

// nodeIndex numbers the nodes of a program. Parsing the same source again gives
// the same numbers, so a snapshot can name a node by its number.
type nodeIndex struct {
	nodes  []ast.Node
	number map[ast.Node]int
}

func indexNodes(program *ast.Program) *nodeIndex {
	x := &nodeIndex{number: map[ast.Node]int{}}
	x.walk(reflect.ValueOf(program))
	return x
}

// walk finds nodes by reflection, so that a new kind of node cannot be missed.
func (x *nodeIndex) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			x.walk(v.Elem())
		}
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		if n, ok := v.Interface().(ast.Node); ok {
			if _, seen := x.number[n]; seen {
				return
			}
			x.number[n] = len(x.nodes)
			x.nodes = append(x.nodes, n)
		}
		if m, ok := v.Interface().(*ast.MapLiteral); ok {
			for _, key := range m.Order {
				x.walk(reflect.ValueOf(key))
				x.walk(reflect.ValueOf(m.Pairs[key]))
			}
			return
		}
		x.walk(v.Elem())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				x.walk(v.Field(i))
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			x.walk(v.Index(i))
		}
	case reflect.Map: // of named arguments
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		for _, key := range keys {
			x.walk(v.MapIndex(key))
		}
	}
}

// nodePosition is where a node begins in the source; the line is 0 if it is unknown.
func nodePosition(n ast.Node) Position {
	first := tokenPosition(n)
	switch n.(type) {
	case ast.Expression, *ast.ExpressionStatement:
		// The token of these can be in the middle or at the end: a + b, f(x).
		x := &nodeIndex{number: map[ast.Node]int{}}
		x.walk(reflect.ValueOf(n))
		for _, part := range x.nodes[1:] {
			p := tokenPosition(part)
			if p.Line > 0 && (first.Line == 0 || p.Line < first.Line || p.Line == first.Line && p.Column < first.Column) {
				first = p
			}
		}
	}
	return first
}

func tokenPosition(n ast.Node) Position {
	v := reflect.ValueOf(n)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return Position{}
	}
	if f := v.Elem().FieldByName("Token"); f.IsValid() {
		if token, ok := f.Interface().(lexer.Token); ok {
			return Position{Line: token.Line, Column: token.Column}
		}
	}
	if f := v.Elem().FieldByName("Pos"); f.IsValid() {
		if pos, ok := f.Interface().(ast.Position); ok {
			return Position{Line: pos.Line, Column: pos.Column}
		}
	}
	return Position{}
}

// Breakpoint stops a Machine before the first statement that begins on Line, each
// time it gets there, if Condition is nil or true.
type Breakpoint struct {
	Line      int
	Condition ast.Expression
}

// SetBreakpoints replaces the breakpoints.
func (m *Machine) SetBreakpoints(breakpoints []Breakpoint) error {
	first := map[int]ast.Node{}
	for _, n := range indexNodes(m.program).nodes {
		var candidates []ast.Node
		switch n := n.(type) {
		case *ast.Block:
		case ast.Statement:
			candidates = []ast.Node{n}
		case *ast.MatchExpression:
			candidates = armBodies(n.Arms)
		}
		if match, ok := n.(*ast.MatchStatement); ok {
			candidates = append(candidates, armBodies(match.Arms)...)
		}
		for _, c := range candidates {
			line := nodePosition(c).Line
			if _, taken := first[line]; !taken {
				first[line] = c
			}
		}
	}
	stops := make(map[ast.Node]ast.Expression, len(breakpoints))
	for _, b := range breakpoints {
		n, ok := first[b.Line]
		if !ok {
			return fmt.Errorf("no statement begins on line %d, so nothing can stop there%s", b.Line, nextLine(first, b.Line))
		}
		stops[n] = b.Condition
	}
	m.stops = stops
	return nil
}

func armBodies(arms []*ast.MatchArm) []ast.Node {
	bodies := make([]ast.Node, len(arms))
	for i, arm := range arms {
		bodies[i] = arm.Body
	}
	return bodies
}

func nextLine(first map[int]ast.Node, after int) string {
	next := 0
	for line := range first {
		if line > after && (next == 0 || line < next) {
			next = line
		}
	}
	if next == 0 {
		return ""
	}
	return fmt.Sprintf("; the next one begins on line %d", next)
}

// StackEntry is one running function of a stopped Machine.
type StackEntry struct {
	Function  string // empty for the top level
	Position  Position
	Variables map[string]Value
}

// Stack lists the running functions, the innermost first.
func (m *Machine) Stack() []StackEntry {
	var entries []StackEntry
	var pos Position
	for i := len(m.stack) - 1; i >= 0; i-- {
		f := m.stack[i]
		// Of the frames of one function the innermost that has a position counts.
		if pos.Line == 0 {
			pos = nodePosition(f.node)
		}
		switch {
		case f.call != nil && f.call.env != nil:
			name := "<lambda>"
			if fn, ok := f.call.fn.(*FunctionValue); ok {
				name = fn.Name
			}
			entries = append(entries, StackEntry{name, pos, m.locals(f.call.env)})
			pos = nodePosition(f.node) // the call, which is in the caller
		case i == 0:
			entries = append(entries, StackEntry{"", pos, m.locals(f.env)})
		}
	}
	return entries
}

// locals are the variables of env, without those of an enclosing function.
func (m *Machine) locals(env *evalFrame) map[string]Value {
	vars := map[string]Value{}
	for s := env.Scope; s != nil && s != m.ctx.Globals; s = s.parent {
		for name, v := range s.store {
			if _, hidden := vars[name]; !hidden {
				vars[name] = v
			}
		}
		if s == env.baseScope {
			break
		}
	}
	return vars
}

// SetVariable changes a variable as the innermost running function sees it, or
// makes a new one there.
func (m *Machine) SetVariable(name string, v Value) {
	env := m.root
	if len(m.stack) > 0 {
		top := m.top()
		env = top.env
		if top.call != nil && top.call.env != nil {
			env = top.call.env
		}
	}
	for s := env.Scope; s != nil && s != m.ctx.Globals; s = s.parent {
		if _, ok := s.store[name]; ok {
			s.Set(name, v)
			return
		}
	}
	env.Scope.Set(name, v)
}
