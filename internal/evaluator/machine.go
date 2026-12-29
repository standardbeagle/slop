package evaluator

import (
	"context"
	"errors"
	"fmt"

	"github.com/standardbeagle/slop/internal/ast"
	"github.com/standardbeagle/slop/internal/limits"
)

// Machine evaluates a program like Evaluator does, but keeps what is still to be
// done in a list of frames instead of on the Go stack. So it can stop at any
// point, also within loops, functions and half-evaluated expressions, and
// Snapshot can save that point.
//
// It holds only the order of evaluation. What an operator, an index or a call
// means is in the functions it shares with Evaluator; add new meaning there.
type Machine struct {
	eval    *Evaluator // its frame is the env of the innermost machineFrame
	ctx     *Context
	run     context.Context
	program *ast.Program
	root    *evalFrame
	stack   []*machineFrame
	last    Value                       // the value of the frame that finished last
	stops   map[ast.Node]ast.Expression // breakpoints; the condition may be nil
	stop    *MachineStop
}

// StopReason says why a Machine stopped before the end of the program.
type StopReason string

const (
	StopBreakpoint StopReason = "breakpoint"
	StopPause      StopReason = "pause" // the script's own pause statement
	StopError      StopReason = "error"
)

// FailureKind says what failed when a Machine stopped with StopError.
type FailureKind string

const (
	FailedCall        FailureKind = "call" // of a service or builtin; it may have had effects
	FailedEvaluation  FailureKind = "evaluation"
	FailedCondition   FailureKind = "breakpoint_condition"
	FailedInterrupted FailureKind = "interrupted" // the context ended
)

// MachineStop describes a stop before the end of the program.
type MachineStop struct {
	Reason  StopReason
	Message string // of a pause statement
	Kind    FailureKind
	Err     error
}

// machineFrame is one node or call whose evaluation has begun. phase says how far
// it is; its meaning belongs to the step function of the node.
//
// A step must leave its frame as it was when it fails, for a resume runs it again.
type machineFrame struct {
	node  ast.Node
	env   *evalFrame // variables and control flow of the running function
	scope *Scope     // env.Scope when the frame began; restored when it ends

	phase   int
	index   int
	value   Value   // an operand that waits for the others
	result  Value   // what the frame has made so far
	values  []Value // operands in order
	key     string  // key of the map entry being made
	stopped bool    // the breakpoint here has been dealt with

	iter *IteratorValue
	loop *machineLoop
	try  *machineTry
	call *machineCall // set when the frame is a call, not the node itself
}

type machineLoop struct {
	options limits.LoopOptions
	control *limits.LoopController
	resume  *snapLoop // how far a restored loop is, until Run starts its clock
}

type machineTry struct {
	callDepth int64
	err       error // what the body failed with
}

// ErrModules is returned for programs that a Machine cannot run.
var ErrModules = errors.New("a script with modules cannot be run resumably")

// NewMachine prepares program to run in the context of eval.
func NewMachine(eval *Evaluator, program *ast.Program) (*Machine, error) {
	if len(program.Modules) > 0 {
		return nil, ErrModules
	}
	m := &Machine{eval: &Evaluator{ctx: eval.ctx}, ctx: eval.ctx, program: program, root: eval.frame}
	m.pushIn(m.root, program)
	return m, nil
}

// Run goes on until the program ends or stops. After a stop the Machine can be
// saved with Snapshot, and only RestoreMachine goes on from there.
func (m *Machine) Run(ctx context.Context) (Value, *MachineStop) {
	m.run = ctx
	m.resumeLoops(ctx)
	defer func() {
		for _, f := range m.stack {
			f.release()
		}
		m.eval.frame = m.root
		m.eval.syncFrameToCtx()
	}()
	m.replayBuiltins()
	for len(m.stack) > 0 && m.stop == nil {
		m.steps()
	}
	if m.stop != nil {
		return nil, m.stop
	}
	return m.last, nil
}

// Emitted is what the script has emitted.
func (m *Machine) Emitted() []Value { return m.ctx.Emitted }

func (m *Machine) steps() {
	defer func() {
		if r := recover(); r != nil {
			m.halt(FailedEvaluation, fmt.Errorf("internal error: %v", r))
		}
	}()
	for len(m.stack) > 0 && m.stop == nil {
		if err := m.run.Err(); err != nil {
			m.halt(FailedInterrupted, err)
			return
		}
		f := m.top()
		m.eval.frame = f.env
		if f.call != nil {
			m.stepCall(f)
		} else if !m.breakHere(f) {
			m.stepNode(f)
		}
	}
}

func (m *Machine) top() *machineFrame { return m.stack[len(m.stack)-1] }

func (m *Machine) push(n ast.Node) { m.pushIn(m.top().env, n) }

func (m *Machine) pushIn(env *evalFrame, n ast.Node) *machineFrame {
	f := &machineFrame{node: n, env: env, scope: env.Scope}
	m.stack = append(m.stack, f)
	return f
}

// become makes the frame evaluate n instead: the value of n is its value.
func (f *machineFrame) become(n ast.Node) {
	*f = machineFrame{node: n, env: f.env, scope: f.scope}
}

func (m *Machine) finish(v Value) {
	if v == nil {
		v = NONE // a service or builtin of the host may give nil
	}
	f := m.top()
	f.release()
	f.env.Scope = f.scope
	m.stack = m.stack[:len(m.stack)-1]
	m.last = v
}

// release ends what a frame holds outside the frames.
func (f *machineFrame) release() {
	if f.loop != nil && f.loop.control != nil {
		f.loop.control.Done()
	}
	if f.call != nil && f.call.running != nil {
		f.call.running.stop()
		f.call.running = nil
	}
}

// done finishes the frame with v, or raises err.
func (m *Machine) done(v Value, err error) {
	if err != nil {
		m.raise(err)
		return
	}
	m.finish(v)
}

// halt stops with an error that the script cannot catch.
func (m *Machine) halt(kind FailureKind, err error) {
	m.stop = &MachineStop{Reason: StopError, Kind: kind, Err: err}
}

// raise hands err to the innermost catch clause that has not been tried. Without
// one it stops with every frame still in place.
func (m *Machine) raise(err error) {
	kind := FailedEvaluation
	if m.FailingCall() != nil {
		kind = FailedCall
	}
	if m.run.Err() != nil { // the run was ended, which is not for the script to catch
		if kind != FailedCall {
			kind = FailedInterrupted
		}
		m.halt(kind, err)
		return
	}
	for i := len(m.stack) - 1; i >= 0; i-- {
		f := m.stack[i]
		if f.try == nil {
			continue
		}
		if f.phase == tryCatch {
			err = f.try.err // a catch clause that fails does not replace the error
		}
		if f.index < len(f.node.(*ast.TryStatement).Catches) {
			m.unwind(i)
			f.try.err = err
			m.enterCatch(f)
			return
		}
		if limitErr := m.ctx.CheckDuration(); limitErr != nil {
			err = limitErr
		}
	}
	m.halt(kind, err)
}

// unwind drops the frames above i, which has a try.
func (m *Machine) unwind(i int) {
	for j := len(m.stack) - 1; j > i; j-- {
		f := m.stack[j]
		f.release()
		f.env.Scope = f.scope
	}
	m.stack = m.stack[:i+1]
	m.ctx.Limits.CallDepth = m.stack[i].try.callDepth
	m.eval.frame = m.stack[i].env
}

// breakHere stops at a breakpoint on the node of f, once.
func (m *Machine) breakHere(f *machineFrame) bool {
	condition, ok := m.stops[f.node]
	if !ok || f.stopped {
		return false
	}
	f.stopped = true
	if condition != nil {
		value, err := m.eval.childEval(f.env.Scope).Eval(condition)
		if err != nil {
			m.halt(FailedCondition, fmt.Errorf("condition of the breakpoint at line %d: %w", nodePosition(f.node).Line, err))
			return true
		}
		if !value.IsTruthy() {
			return false
		}
	}
	m.stop = &MachineStop{Reason: StopBreakpoint}
	return true
}

func (m *Machine) stepNode(f *machineFrame) {
	switch n := f.node.(type) {
	case *ast.Program:
		m.stepStatements(f, n.Statements)
	case *ast.Block:
		m.stepStatements(f, n.Statements)
	case *ast.ExpressionStatement:
		f.become(n.Expression)
	case *ast.AssignStatement:
		m.stepAssign(f, n)
	case *ast.IfStatement:
		m.stepIf(f, n)
	case *ast.ForStatement:
		m.stepFor(f, n)
	case *ast.MatchStatement:
		m.stepMatch(f, n.Subject, n.Arms, true)
	case *ast.MatchExpression:
		m.stepMatch(f, n.Subject, n.Arms, false)
	case *ast.TryStatement:
		m.stepTry(f, n)
	case *ast.ReturnStatement:
		m.stepReturn(f, n)
	case *ast.EmitStatement:
		m.stepEmit(f, n)
	case *ast.PauseStatement:
		m.stepPause(f, n)
	case *ast.ListLiteral:
		if m.operands(f, n.Elements...) {
			m.finish(&ListValue{Elements: append([]Value{}, f.values...)})
		}
	case *ast.SetLiteral:
		if m.operands(f, n.Elements...) {
			set := NewSetValue()
			for _, v := range f.values {
				set.Add(v)
			}
			m.finish(set)
		}
	case *ast.MapLiteral:
		m.stepMap(f, n)
	case *ast.PrefixExpression:
		if m.operands(f, n.Right) {
			m.done(prefixOp(n.Operator, f.values[0]))
		}
	case *ast.InfixExpression:
		m.stepInfix(f, n)
	case *ast.TernaryExpression:
		if f.phase == 0 {
			f.phase = 1
			m.push(n.Condition)
		} else if m.last.IsTruthy() {
			f.become(n.Consequence)
		} else {
			f.become(n.Alternative)
		}
	case *ast.IndexExpression:
		if m.operands(f, n.Left, n.Index) {
			m.done(indexValue(f.values[0], f.values[1], n.Optional))
		}
	case *ast.SliceExpression:
		m.stepSlice(f, n)
	case *ast.RangeExpression:
		if m.operands(f, n.Start, n.End, n.Step) {
			m.done(rangeValue(f.values[0], f.values[1], f.values[2]))
		}
	case *ast.MemberExpression:
		if m.operands(f, n.Object) {
			m.done(m.eval.memberValue(f.values[0], n.Property.Value, n.Optional))
		}
	case *ast.CallExpression:
		m.stepCallExpression(f, n)
	case *ast.PipelineExpression:
		m.stepPipeline(f, n)
	case *ast.ListComprehension:
		m.stepComprehension(f, n.Iterable, n.Filter)
	case *ast.MapComprehension:
		m.stepComprehension(f, n.Iterable, n.Filter)
	default:
		// A leaf: nothing within it can stop.
		m.done(evalNode(m.eval, f.node))
	}
}

// operands evaluates nodes in order into f.values, nil for a node that is nil. It
// reports whether all are there; until then the step has nothing else to do.
func (m *Machine) operands(f *machineFrame, nodes ...ast.Expression) bool {
	if f.phase == 1 {
		f.values = append(f.values, m.last)
		f.phase = 0
	}
	for len(f.values) < len(nodes) {
		if next := nodes[len(f.values)]; next != nil {
			f.phase = 1
			m.push(next)
			return false
		}
		f.values = append(f.values, nil)
	}
	return true
}

func (m *Machine) stepStatements(f *machineFrame, statements []ast.Statement) {
	if f.phase == 1 {
		f.phase = 0
		f.index++
		f.result = m.last
		if _, isProgram := f.node.(*ast.Program); !isProgram {
			if f.env.ShouldInterrupt() {
				m.finish(f.result)
				return
			}
		} else if v, returned := f.env.GetReturn(); returned {
			m.finish(v)
			return
		} else if f.env.ShouldStop() {
			m.finish(f.result)
			return
		}
	}
	if f.index == len(statements) {
		m.finish(f.result)
		return
	}
	f.phase = 1
	m.push(statements[f.index])
}

func (m *Machine) stepAssign(f *machineFrame, n *ast.AssignStatement) {
	compound := n.Operator != "="
	switch f.phase {
	case 0:
		f.phase = 1
		m.push(n.Value)
	case 1: // have the right side
		f.value = m.last
		f.phase = 3
		if compound {
			f.phase = 2
			m.push(n.Targets[0])
		}
	case 2: // have the old value of target f.index
		val, err := m.eval.compoundValue(n.Operator, m.last, f.value)
		if err != nil {
			m.raise(err)
			return
		}
		f.value = val
		f.index++
		if f.index < len(n.Targets) {
			m.push(n.Targets[f.index])
			return
		}
		f.index = 0
		f.phase = 3
	case 3: // store into target f.index
		if f.index == len(n.Targets) {
			m.finish(f.value)
			return
		}
		switch t := n.Targets[f.index].(type) {
		case *ast.Identifier:
			m.eval.assignName(t, f.value, compound)
			f.index++
		case *ast.IndexExpression:
			f.phase = 4
			m.push(t.Left)
		case *ast.MemberExpression:
			f.phase = 6
			m.push(t.Object)
		default:
			m.raise(fmt.Errorf("invalid assignment target: %T", t))
		}
	case 4: // have what is indexed
		f.result = m.last
		f.phase = 5
		m.push(n.Targets[f.index].(*ast.IndexExpression).Index)
	case 5: // have the index
		m.stored(f, assignIndex(f.result, m.last, f.value))
	case 6: // have the map
		m.stored(f, assignMember(m.last, n.Targets[f.index].(*ast.MemberExpression).Property.Value, f.value))
	}
}

func (m *Machine) stored(f *machineFrame, err error) {
	if err != nil {
		m.raise(err)
		return
	}
	f.index++
	f.phase = 3
}

func (m *Machine) stepIf(f *machineFrame, n *ast.IfStatement) {
	switch {
	case f.phase == 0:
		f.phase = 1
		m.push(n.Condition)
	case m.last.IsTruthy():
		f.become(n.Consequence)
	case n.Alternative != nil:
		// An elif is a statement of its own, with its own breakpoint.
		f.become(n.Alternative)
	default:
		m.finish(NONE)
	}
}

func (m *Machine) stepFor(f *machineFrame, n *ast.ForStatement) {
	switch f.phase {
	case 0:
		f.phase = 1
		m.push(n.Iterable)
	case 1: // have what to loop over
		iter, err := m.eval.makeIterator(m.last)
		if err != nil {
			m.raise(err)
			return
		}
		f.iter = iter
		f.loop = &machineLoop{}
		f.phase = 2
	case 2: // evaluate modifier f.index
		if f.index < len(n.Modifiers) {
			f.phase = 3
			m.push(n.Modifiers[f.index].Value)
			return
		}
		f.loop.control = limits.NewLoopController(m.run, f.loop.options)
		f.result = NONE
		f.index = 0 // from here on the number of the round
		f.phase = 4
	case 3: // have the value of modifier f.index
		if err := setLoopOption(&f.loop.options, n.Modifiers[f.index].Type, m.last); err != nil {
			m.raise(err)
			return
		}
		f.index++
		f.phase = 2
	case 4: // is there another round?
		if err := f.loop.control.BeforeIteration(); err != nil {
			switch {
			case m.run.Err() != nil: // the whole run ended, not the loop
				m.halt(FailedInterrupted, m.run.Err())
			case err == limits.ErrLimitExceeded, err == context.DeadlineExceeded:
				m.finish(f.result)
			default:
				m.raise(err)
			}
			return
		}
		val, ok := f.iter.Next()
		if !ok {
			m.finish(f.result)
			return
		}
		f.value = val
		f.phase = 5
	case 5: // begin the round
		if err := m.countRound(); err != nil {
			m.raise(err)
			return
		}
		f.env.Scope = NewEnclosedScope(f.scope)
		if n.Index != nil {
			f.env.Scope.Set(n.Index.Value, &IntValue{Value: int64(f.index)})
		}
		f.env.Scope.Set(n.Variable.Value, f.value)
		f.phase = 6
		m.push(n.Body)
	case 6: // the round is over
		f.result = m.last
		f.env.Scope = f.scope
		if f.env.ShouldBreak() {
			f.env.ClearBreak()
			m.finish(f.result)
			return
		}
		f.env.ClearContinue()
		if f.env.ShouldInterrupt() {
			m.finish(f.result)
			return
		}
		f.index++
		f.phase = 4
	}
}

func (m *Machine) countRound() error {
	defer m.uncountRefused(*m.ctx.Limits)
	return m.ctx.IncrementIterations()
}

// uncountRefused takes back what a limit refused since before: it was not used, and
// a runtime with a higher limit may do it. Execute, which cannot go on, does count it.
func (m *Machine) uncountRefused(before ExecutionLimits) {
	l := m.ctx.Limits
	for _, c := range []struct {
		count       *int64
		before, max int64
	}{
		{&l.IterationCount, before.IterationCount, l.MaxIterations},
		{&l.APICallCount, before.APICallCount, l.MaxAPICalls},
		{&l.LLMCallCount, before.LLMCallCount, l.MaxLLMCalls},
	} {
		if c.max > 0 && *c.count > c.max && *c.count > c.before {
			*c.count--
		}
	}
}

func (m *Machine) stepMatch(f *machineFrame, subject ast.Expression, arms []*ast.MatchArm, statement bool) {
	matches := false
	switch f.phase {
	case 0:
		f.phase = 1
		m.push(subject)
		return
	case 1:
		f.value = m.last
		f.phase = 2
		return
	case 2: // try arm f.index
		if f.index == len(arms) {
			m.finish(NONE)
			return
		}
		var known bool
		if matches, known = m.eval.matchSimple(arms[f.index].Pattern, f.value); !known {
			f.phase = 3
			m.push(arms[f.index].Pattern)
			return
		}
	case 3: // have the value of the pattern
		matches = Equal(m.last, f.value)
	case 4: // have the guard
		if m.last.IsTruthy() {
			f.phase = 5
			m.push(arms[f.index].Body)
			return
		}
	case 5: // have the value of the arm
		if ident, ok := arms[f.index].Body.(*ast.Identifier); ok && statement {
			switch ident.Value {
			case "continue":
				f.env.SetContinue()
			case "break":
				f.env.SetBreak()
			}
		}
		m.finish(m.last)
		return
	}

	switch arm := arms[f.index]; {
	case !matches:
		f.index++
		f.phase = 2
	case arm.Guard != nil:
		f.phase = 4
		m.push(arm.Guard)
	default:
		f.phase = 5
		m.push(arm.Body)
	}
}

const (
	tryBody  = 1
	tryCatch = 2
)

func (m *Machine) stepTry(f *machineFrame, n *ast.TryStatement) {
	if f.phase == 0 {
		f.try = &machineTry{callDepth: m.ctx.Limits.CallDepth}
		f.phase = tryBody
		m.push(n.Body)
		return
	}
	m.finish(m.last)
}

func (m *Machine) enterCatch(f *machineFrame) {
	clause := f.node.(*ast.TryStatement).Catches[f.index]
	f.index++
	f.phase = tryCatch
	if clause.Variable != nil {
		f.env.Scope.Set(clause.Variable.Value, &SlopError{Message: f.try.err.Error()})
	}
	m.push(clause.Body)
}

func (m *Machine) stepReturn(f *machineFrame, n *ast.ReturnStatement) {
	if m.operands(f, n.Value) {
		var v Value = NONE
		if f.values[0] != nil {
			v = f.values[0]
		}
		f.env.SetReturn(v)
		m.finish(v)
	}
}

func (m *Machine) stepEmit(f *machineFrame, n *ast.EmitStatement) {
	if f.phase == 1 {
		f.phase = 0
		if f.index < len(n.Values) {
			m.ctx.Emit(m.last)
		} else {
			f.values = append(f.values, m.last)
		}
		f.index++
	}
	names := sortedNames(n.Named)
	switch {
	case f.index < len(n.Values):
		f.phase = 1
		m.push(n.Values[f.index])
	case f.index < len(n.Values)+len(names):
		f.phase = 1
		m.push(n.Named[names[f.index-len(n.Values)]])
	default:
		if len(names) > 0 {
			named := NewMapValue()
			for i, name := range names {
				named.Set(name, f.values[i])
			}
			m.ctx.Emit(named)
		}
		m.finish(NONE)
	}
}

func (m *Machine) stepPause(f *machineFrame, n *ast.PauseStatement) {
	if f.phase == 2 { // resumed
		m.finish(NONE)
		return
	}
	if m.operands(f, n.Message) {
		m.stop = &MachineStop{Reason: StopPause}
		if f.values[0] != nil {
			m.stop.Message = f.values[0].String()
		}
		f.phase = 2
	}
}

func (m *Machine) stepMap(f *machineFrame, n *ast.MapLiteral) {
	switch f.phase {
	case 0: // begin entry f.index
		if f.result == nil {
			f.result = NewMapValue()
		}
		if f.index == len(n.Order) {
			m.finish(f.result)
			return
		}
		if ident, ok := n.Order[f.index].(*ast.Identifier); ok { // {a: 1} means {"a": 1}
			f.key = ident.Value
			f.phase = 2
			m.push(n.Pairs[ident])
			return
		}
		f.phase = 1
		m.push(n.Order[f.index])
	case 1: // have the key
		f.key = mapKey(m.last)
		f.phase = 2
		m.push(n.Pairs[n.Order[f.index]])
	case 2: // have the value
		f.result.(*MapValue).Set(f.key, m.last)
		f.index++
		f.phase = 0
	}
}

func (m *Machine) stepInfix(f *machineFrame, n *ast.InfixExpression) {
	if n.Operator != "and" && n.Operator != "or" {
		if m.operands(f, n.Left, n.Right) {
			m.done(m.eval.binaryOp(n.Operator, f.values[0], f.values[1]))
		}
		return
	}
	if m.operands(f, n.Left) {
		if left := f.values[0]; left.IsTruthy() == (n.Operator == "or") {
			m.finish(left)
		} else {
			f.become(n.Right)
		}
	}
}

func (m *Machine) stepSlice(f *machineFrame, n *ast.SliceExpression) {
	if f.phase == 1 && len(f.values) == 0 {
		if _, err := sliceLength(m.last); err != nil {
			m.raise(err)
			return
		}
	}
	if m.operands(f, n.Left, n.Start, n.End, n.Step) {
		m.done(sliceValue(f.values[0], f.values[1], f.values[2], f.values[3]))
	}
}

// stepComprehension runs a list or map comprehension. As in a for loop, each
// round has a scope of its own.
func (m *Machine) stepComprehension(f *machineFrame, iterable, filter ast.Expression) {
	list, isList := f.node.(*ast.ListComprehension)
	mapping, _ := f.node.(*ast.MapComprehension)
	element := func() {
		f.phase = 5
		if isList {
			m.push(list.Element)
		} else {
			m.push(mapping.Key)
		}
	}
	nextRound := func() {
		f.env.Scope = f.scope
		f.index++
		f.phase = 2
	}
	switch f.phase {
	case 0:
		f.phase = 1
		m.push(iterable)
	case 1: // have what to go through
		iter, err := m.eval.makeIterator(m.last)
		if err != nil {
			m.raise(err)
			return
		}
		f.iter = iter
		f.phase = 2
		if !isList {
			f.result = NewMapValue()
		}
	case 2: // is there another round?
		val, ok := f.iter.Next()
		switch {
		case ok:
			f.value = val
			f.phase = 3
		case isList:
			m.finish(&ListValue{Elements: append([]Value{}, f.values...)})
		default:
			m.finish(f.result)
		}
	case 3: // begin the round
		scope := NewEnclosedScope(f.scope)
		if isList {
			if list.Index != nil {
				scope.Set(list.Index.Value, &IntValue{Value: int64(f.index)})
			}
			scope.Set(list.Variable.Value, f.value)
		} else if err := bindMapItem(mapping, scope, f.value); err != nil {
			m.raise(err)
			return
		}
		if err := m.countRound(); err != nil {
			m.raise(err)
			return
		}
		f.env.Scope = scope
		if filter == nil {
			element()
			return
		}
		f.phase = 4
		m.push(filter)
	case 4: // have the filter
		if m.last.IsTruthy() {
			element()
		} else {
			nextRound()
		}
	case 5: // have the element or the key
		if isList {
			f.values = append(f.values, m.last)
			nextRound()
			return
		}
		f.key = mapKey(m.last)
		f.phase = 6
		m.push(mapping.Value)
	case 6: // have the value of the key
		f.result.(*MapValue).Set(f.key, m.last)
		nextRound()
	}
}
