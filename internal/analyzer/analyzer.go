// Package analyzer provides semantic analysis for SLOP programs.
// It verifies that programs are well-formed, will terminate, and
// have valid bounds.
package analyzer

import (
	"fmt"
	"math"
	"slices"

	"github.com/standardbeagle/slop/internal/ast"
)

// Analyzer performs semantic analysis on SLOP programs.
type Analyzer struct {
	program *ast.Program
	errors  []AnalysisError

	// Function definitions for call graph analysis
	functions map[string]*ast.DefStatement

	// Analysis results
	bounds *BoundsInfo
}

// AnalysisError represents a semantic analysis error.
type AnalysisError struct {
	Line    int
	Column  int
	Message string
	Kind    ErrorKind
}

// ErrorKind categorizes analysis errors.
type ErrorKind string

const (
	ErrorRecursion     ErrorKind = "recursion"
	ErrorCycle         ErrorKind = "cycle"
	ErrorUnbounded     ErrorKind = "unbounded"
	ErrorType          ErrorKind = "type"
	ErrorUndefined     ErrorKind = "undefined"
	ErrorInvalidBounds ErrorKind = "invalid_bounds"
)

func (e AnalysisError) Error() string {
	return fmt.Sprintf("%d:%d: %s", e.Line, e.Column, e.Message)
}

// BoundsInfo contains computed bounds for the program.
type BoundsInfo struct {
	MaxIterations int64   // Total maximum loop iterations
	MaxLLMCalls   int64   // Maximum LLM calls possible
	MaxAPICalls   int64   // Maximum API calls possible
	MaxCost       float64 // Estimated max cost (if estimable)
}

// New creates a new Analyzer.
func New() *Analyzer {
	return &Analyzer{
		functions: make(map[string]*ast.DefStatement),
		bounds:    &BoundsInfo{},
	}
}

// Analyze performs all semantic analysis passes on a program.
func (a *Analyzer) Analyze(program *ast.Program) []AnalysisError {
	a.program = program
	a.errors = nil

	// Pass 1: Collect function definitions
	a.collectFunctions(program)

	// Pass 2: Check for recursion and cycles
	a.checkTermination(program)

	// Pass 3: Compute bounds
	*a.bounds = boundsFor(program)

	return a.errors
}

// Bounds returns the computed bounds for the program.
func (a *Analyzer) Bounds() *BoundsInfo {
	return a.bounds
}

// collectFunctions extracts all function definitions.
func (a *Analyzer) collectFunctions(program *ast.Program) {
	for _, stmt := range program.Statements {
		if fn, ok := stmt.(*ast.DefStatement); ok {
			a.functions[fn.Name.Value] = fn
		}
	}
}

// checkTermination verifies the program will terminate.
func (a *Analyzer) checkTermination(program *ast.Program) {
	// Build call graph
	callGraph := buildCallGraph(a.functions)

	// Check for cycles (recursion)
	cycles := findCycles(callGraph)
	for _, cycle := range cycles {
		a.addError(0, 0, ErrorCycle,
			fmt.Sprintf("recursive call cycle detected: %s", formatCycle(cycle)))
	}

	// Check for direct self-recursion
	for name, fn := range a.functions {
		if slices.Contains(callGraph[name], name) {
			a.addError(fn.Token.Line, fn.Token.Column, ErrorRecursion,
				fmt.Sprintf("function %q calls itself (recursion not allowed)", name))
		}
	}
}

// children passes each child evaluated once to visit and each repeated one to loop, with the names bound for it.
func children(node ast.Node, visit func(ast.Node, ...*ast.Identifier), loop func(int64, *ast.Identifier, *ast.Identifier, ...ast.Node)) {
	var statements []ast.Statement
	var expressions []ast.Expression
	var named map[string]ast.Expression
	var arms []*ast.MatchArm
	switch n := node.(type) {
	case *ast.Program:
		statements = n.Statements
	case *ast.Block:
		statements = n.Statements
	case *ast.DefStatement:
		visit(n.Body)
	case *ast.ExpressionStatement:
		visit(n.Expression)
	case *ast.AssignStatement:
		expressions = n.Targets
		visit(n.Value)
	case *ast.ReturnStatement:
		visit(n.Value)
	case *ast.IfStatement:
		visit(n.Condition)
		visit(n.Consequence)
		visit(n.Alternative)
	case *ast.ForStatement:
		visit(n.Iterable)
		loop(extractLimit(n), n.Variable, n.Index, n.Body)
	case *ast.ListComprehension:
		visit(n.Iterable)
		loop(iterableLimit(n.Iterable), n.Variable, n.Index, n.Filter, n.Element)
	case *ast.MapComprehension:
		visit(n.Iterable)
		loop(iterableLimit(n.Iterable), n.KeyVar, n.ValueVar, n.Filter, n.Key, n.Value)
	case *ast.MatchStatement:
		visit(n.Subject)
		arms = n.Arms
	case *ast.MatchExpression:
		visit(n.Subject)
		arms = n.Arms
	case *ast.TryStatement:
		visit(n.Body)
		for _, c := range n.Catches {
			visit(c.Body)
		}
	case *ast.EmitStatement:
		expressions, named = n.Values, n.Named
	case *ast.PauseStatement:
		visit(n.Message)
	case *ast.CallExpression:
		visit(n.Function)
		expressions, named = n.Arguments, n.Kwargs
	case *ast.InfixExpression:
		visit(n.Left)
		visit(n.Right)
	case *ast.PrefixExpression:
		visit(n.Right)
	case *ast.IndexExpression:
		visit(n.Left)
		visit(n.Index)
	case *ast.SliceExpression:
		visit(n.Left)
		visit(n.Start)
		visit(n.End)
		visit(n.Step)
	case *ast.RangeExpression:
		visit(n.Start)
		visit(n.End)
		visit(n.Step)
	case *ast.MemberExpression:
		visit(n.Object)
	case *ast.ListLiteral:
		expressions = n.Elements
	case *ast.SetLiteral:
		expressions = n.Elements
	case *ast.MapLiteral:
		for k, v := range n.Pairs {
			visit(k)
			visit(v)
		}
	case *ast.PipelineExpression:
		visit(n.Left)
		visit(n.Right)
	case *ast.TernaryExpression:
		visit(n.Condition)
		visit(n.Consequence)
		visit(n.Alternative)
	case *ast.LambdaExpression:
		visit(n.Body)
	case *ast.SchemaExpression:
		for _, field := range n.Fields {
			visit(field.Type)
		}
	case *ast.TypeExpression:
		visit(n.Inner)
		named = n.Constraints
	}
	for _, stmt := range statements {
		visit(stmt)
	}
	for _, expr := range expressions {
		visit(expr)
	}
	for _, expr := range named {
		visit(expr)
	}
	for _, arm := range arms {
		// A bare name as pattern takes the subject's value; nil for any other pattern.
		name, _ := arm.Pattern.(*ast.Identifier)
		visit(arm.Pattern)
		visit(arm.Guard, name)
		visit(arm.Body, name)
	}
}

func boundsFor(node ast.Node) BoundsInfo {
	var total BoundsInfo
	if call, ok := node.(*ast.CallExpression); ok {
		if member, ok := call.Function.(*ast.MemberExpression); ok {
			if ident, ok := member.Object.(*ast.Identifier); ok {
				if ident.Value == "llm" && member.Property.Value == "call" {
					total.MaxLLMCalls++
				} else {
					total.MaxAPICalls++
				}
			}
		}
	}
	children(node, func(child ast.Node, _ ...*ast.Identifier) {
		total.add(boundsFor(child), 1)
	}, func(rounds int64, _, _ *ast.Identifier, body ...ast.Node) {
		perRound := BoundsInfo{MaxIterations: 1}
		for _, child := range body {
			perRound.add(boundsFor(child), 1)
		}
		total.add(perRound, rounds)
	})
	return total
}

func (b *BoundsInfo) add(other BoundsInfo, rounds int64) {
	scaled := func(total, count int64) int64 {
		if count > 0 && rounds > (math.MaxInt64-total)/count {
			return math.MaxInt64
		}
		return total + rounds*count
	}
	b.MaxIterations = scaled(b.MaxIterations, other.MaxIterations)
	b.MaxLLMCalls = scaled(b.MaxLLMCalls, other.MaxLLMCalls)
	b.MaxAPICalls = scaled(b.MaxAPICalls, other.MaxAPICalls)
}

// addError adds an analysis error.
func (a *Analyzer) addError(line, column int, kind ErrorKind, message string) {
	a.errors = append(a.errors, AnalysisError{
		Line:    line,
		Column:  column,
		Kind:    kind,
		Message: message,
	})
}

// buildCallGraph builds a graph of function calls.
func buildCallGraph(functions map[string]*ast.DefStatement) map[string][]string {
	graph := make(map[string][]string)

	for name, fn := range functions {
		var calls []string
		var visit func(ast.Node, []*ast.Identifier)
		visit = func(node ast.Node, bound []*ast.Identifier) {
			switch n := node.(type) {
			case *ast.DefStatement:
				for _, p := range n.Parameters {
					bound = append(bound, p.Name)
				}
			case *ast.LambdaExpression:
				bound = append(bound, n.Parameters...)
			case *ast.CallExpression:
				if id, ok := n.Function.(*ast.Identifier); ok {
					if !slices.ContainsFunc(bound, func(b *ast.Identifier) bool {
						return b != nil && b.Value == id.Value
					}) {
						calls = append(calls, id.Value)
					}
				}
			}
			children(node, func(child ast.Node, names ...*ast.Identifier) {
				visit(child, append(bound, names...))
			}, func(_ int64, first, second *ast.Identifier, body ...ast.Node) {
				local := append(bound, first, second)
				for _, child := range body {
					visit(child, local)
				}
			})
		}
		visit(fn, nil)
		graph[name] = calls
	}
	return graph
}

// findCycles detects cycles in the call graph using DFS.
func findCycles(graph map[string][]string) [][]string {
	var cycles [][]string
	visited := make(map[string]bool)
	recStack := make(map[string]bool)
	path := []string{}

	var dfs func(node string) bool
	dfs = func(node string) bool {
		visited[node] = true
		recStack[node] = true
		path = append(path, node)

		for _, neighbor := range graph[node] {
			if !visited[neighbor] {
				if dfs(neighbor) {
					return true
				}
			} else if recStack[neighbor] {
				// Found a cycle
				cycleStart := -1
				for i, n := range path {
					if n == neighbor {
						cycleStart = i
						break
					}
				}
				if cycleStart >= 0 {
					cycle := make([]string, len(path)-cycleStart)
					copy(cycle, path[cycleStart:])
					cycle = append(cycle, neighbor)
					cycles = append(cycles, cycle)
				}
				return true
			}
		}

		path = path[:len(path)-1]
		recStack[node] = false
		return false
	}

	for node := range graph {
		if !visited[node] {
			dfs(node)
		}
	}

	return cycles
}

func formatCycle(cycle []string) string {
	if len(cycle) == 0 {
		return ""
	}
	result := cycle[0]
	for i := 1; i < len(cycle); i++ {
		result += " -> " + cycle[i]
	}
	return result
}

// extractLimit extracts the limit from a for statement.
func extractLimit(forStmt *ast.ForStatement) int64 {
	if limit, ok := knownLimit(forStmt.Iterable); ok {
		return limit
	}

	// Check for limit modifier
	for _, mod := range forStmt.Modifiers {
		if mod.Type == "limit" {
			if intLit, ok := mod.Value.(*ast.IntegerLiteral); ok {
				return intLit.Value
			}
		}
	}

	return defaultLimit
}

// defaultLimit is the bound of a loop whose length is unknown: large but finite.
const defaultLimit = 1000

// iterableLimit returns the number of rounds over an iterable.
func iterableLimit(iterable ast.Expression) int64 {
	if limit, ok := knownLimit(iterable); ok {
		return limit
	}
	return defaultLimit
}

func literalInt(expr ast.Expression) (int64, bool) {
	if n, ok := expr.(*ast.IntegerLiteral); ok {
		return n.Value, true
	}
	if prefix, ok := expr.(*ast.PrefixExpression); ok && prefix.Operator == "-" {
		if n, ok := prefix.Right.(*ast.IntegerLiteral); ok {
			return -n.Value, true
		}
	}
	return 0, false
}

func knownLimit(iterable ast.Expression) (int64, bool) {
	var start, end, step ast.Expression
	switch n := iterable.(type) {
	case *ast.RangeExpression:
		start, end, step = n.Start, n.End, n.Step
	case *ast.CallExpression:
		if id, ok := n.Function.(*ast.Identifier); !ok || id.Value != "range" {
			return 0, false
		}
		switch len(n.Arguments) {
		case 1:
			end = n.Arguments[0]
		case 2, 3:
			start, end = n.Arguments[0], n.Arguments[1]
			if len(n.Arguments) == 3 {
				step = n.Arguments[2]
			}
		default:
			return 0, false
		}
	default:
		return 0, false
	}
	lo, stride := int64(0), int64(1)
	hi, ok := literalInt(end)
	if !ok {
		return 0, false
	}
	if start != nil {
		lo, ok = literalInt(start)
		if !ok {
			return 0, false
		}
	}
	if step != nil {
		stride, ok = literalInt(step)
		if !ok || stride == 0 {
			return 0, false
		}
	}
	width := uint64(stride)
	if stride < 0 {
		lo, hi = hi, lo
		width = -width
	}
	if lo >= hi {
		return 0, true
	}
	// Opposite-signed endpoints can span more than MaxInt64.
	distance := uint64(hi) - uint64(lo)
	return int64(min(1+(distance-1)/width, math.MaxInt64)), true
}
