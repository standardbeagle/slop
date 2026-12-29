package evaluator

import (
	"errors"
	"fmt"
	"iter"
	"reflect"

	"github.com/standardbeagle/slop/internal/ast"
)

// machineCall is a call whose function and arguments have been evaluated.
type machineCall struct {
	fn     Value
	args   []Value
	kwargs map[string]Value

	env *evalFrame // of the body of a script function

	// For a builtin that calls back into the script, such as map:
	running *builtinRun // nil after a restore, until replay
	journal []callback  // the calls it has made, the last one maybe unfinished
	works   contents    // what the builtin has been given
}

type callback struct {
	fn     Value
	args   []Value
	asked  []Value // args as they were, if fn could have changed them since
	result Value
}

// contents holds the lists, maps and sets that some values consist of, each with
// what was in it at the time.
type contents map[Value][]Value

func (c contents) add(values ...Value) {
	todo := append([]Value{}, values...)
	for len(todo) > 0 {
		v := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if _, known := c[v]; known {
			continue
		}
		if inside, ok := inside(v); ok {
			c[v] = inside
			todo = append(todo, inside...)
		}
	}
}

func (c contents) changed() bool {
	for v, then := range c {
		if now, _ := inside(v); !sameValues(now, then) {
			return true
		}
	}
	return false
}

// inside copies the items of a container, those of a map with their keys.
func inside(v Value) ([]Value, bool) {
	switch v := v.(type) {
	case *ListValue:
		return append([]Value{}, v.Elements...), true
	case *MapValue:
		var items []Value
		for _, k := range v.Keys() {
			items = append(items, &StringValue{Value: k}, v.Pairs[k])
		}
		return items, true
	case *SetValue:
		var items []Value
		for _, k := range sortedKeys(v.Elements) {
			items = append(items, v.Elements[k])
		}
		return items, true
	}
	return nil, false
}

// The phases of a call.
const (
	callStart    = iota
	callBind     // give parameter index its value
	callDefault  // have the default of parameter index
	callReturn   // the body is done
	callCallback // the script function a builtin called is done
)

func (m *Machine) stepCallExpression(f *machineFrame, n *ast.CallExpression) {
	names := sortedNames(n.Kwargs)
	parts := append([]ast.Expression{n.Function}, n.Arguments...)
	for _, name := range names {
		parts = append(parts, n.Kwargs[name])
	}
	if m.operands(f, parts...) {
		f.becomeCall(f.values[0], nil, f.values[1:], names)
	}
}

func (m *Machine) stepPipeline(f *machineFrame, n *ast.PipelineExpression) {
	parts := []ast.Expression{n.Left}
	var names []string
	switch r := n.Right.(type) {
	case *ast.CallExpression:
		parts = append(append(parts, r.Function), r.Arguments...)
		names = sortedNames(r.Kwargs)
		for _, name := range names {
			parts = append(parts, r.Kwargs[name])
		}
	case *ast.Identifier:
		parts = append(parts, r)
	default:
		if m.operands(f, n.Left) {
			m.raise(fmt.Errorf("invalid pipeline right-hand side: %T", n.Right))
		}
		return
	}
	if m.operands(f, parts...) {
		f.becomeCall(f.values[1], f.values[:1], f.values[2:], names)
	}
}

// becomeCall makes the frame a call. rest holds the positional arguments after
// first, then the named ones.
func (f *machineFrame) becomeCall(fn Value, first, rest []Value, names []string) {
	positional := len(rest) - len(names)
	call := &machineCall{fn: fn, args: append(append([]Value{}, first...), rest[:positional]...), kwargs: map[string]Value{}}
	for i, name := range names {
		call.kwargs[name] = rest[positional+i]
	}
	f.become(f.node)
	f.call = call
}

func (m *Machine) stepCall(f *machineFrame) {
	c := f.call
	switch f.phase {
	case callStart:
		switch fn := c.fn.(type) {
		case *FunctionValue:
			if err := m.ctx.EnterCall(); err != nil {
				m.raise(err)
				return
			}
			c.env = newEvalFrame(NewEnclosedScope(fn.Env))
			f.phase = callBind
		case *LambdaValue:
			if len(c.args) != len(fn.Parameters) {
				m.raise(fmt.Errorf("lambda expects %d arguments, got %d", len(fn.Parameters), len(c.args)))
				return
			}
			if err := m.ctx.EnterCall(); err != nil {
				m.raise(err)
				return
			}
			c.env = newEvalFrame(NewEnclosedScope(fn.Env))
			for i, param := range fn.Parameters {
				c.env.Scope.Set(param.Value, c.args[i])
			}
			f.phase = callReturn
			m.pushIn(c.env, fn.Body)
		default:
			m.callGo(f)
		}

	case callBind:
		fn := c.fn.(*FunctionValue)
		if f.index == len(fn.Parameters) {
			f.phase = callReturn
			m.pushIn(c.env, fn.Body)
			return
		}
		param := fn.Parameters[f.index]
		val, ok := c.kwargs[param.Name.Value]
		switch {
		case ok:
		case f.index < len(c.args):
			val = c.args[f.index]
		case c.env.Scope.store[param.Name.Value] != nil:
			val = c.env.Scope.store[param.Name.Value] // from SetVariable, after a stop here
		case param.Default != nil:
			f.phase = callDefault
			m.push(param.Default) // in the variables of the caller
			return
		default:
			m.raise(fmt.Errorf("missing argument: %s", param.Name.Value))
			return
		}
		c.env.Scope.Set(param.Name.Value, val)
		f.index++

	case callDefault:
		c.env.Scope.Set(c.fn.(*FunctionValue).Parameters[f.index].Name.Value, m.last)
		f.index++
		f.phase = callBind

	case callReturn:
		m.ctx.ExitCall()
		if v, returned := c.env.GetReturn(); returned {
			m.finish(v)
			return
		}
		if c.env.ShouldStop() {
			f.env.SetStop(c.env.NeedsRollback())
		}
		m.finish(m.last)

	case callCallback:
		c.journal[len(c.journal)-1].result = m.last
		c.works.add(m.last)
		c.running.reply = m.last
		m.advance(f)
	}
}

// callGo calls a service or a builtin.
func (m *Machine) callGo(f *machineFrame) {
	defer m.uncountRefused(*m.ctx.Limits)
	c := f.call
	switch fn := c.fn.(type) {
	case *BoundMethodValue:
		m.done(guard(func() (Value, error) { return m.eval.callServiceMethod(m.run, fn, c.args, c.kwargs) }))
	case *BuiltinValue:
		if !c.takesFunction() {
			m.done(guard(func() (Value, error) { return fn.Fn(c.args, c.kwargs) }))
			return
		}
		c.works = c.given()
		c.running = m.startBuiltin(fn, c.args, c.kwargs)
		m.advance(f)
	default:
		m.raise(fmt.Errorf("not callable: %s", c.fn.Type()))
	}
}

// given is what a builtin works on when it starts.
func (c *machineCall) given() contents {
	works := contents{}
	works.add(c.args...)
	for _, v := range c.kwargs {
		works.add(v)
	}
	if receiver := c.fn.(*BuiltinValue).Receiver; receiver != nil {
		works.add(receiver)
	}
	return works
}

// takesFunction reports whether a builtin may call back. All that do take what
// they call as an argument. It can be a builtin: reduce([f], map, xs) calls f.
func (c *machineCall) takesFunction() bool {
	for _, v := range c.args {
		if isCallable(v) {
			return true
		}
	}
	for _, v := range c.kwargs {
		if isCallable(v) {
			return true
		}
	}
	return false
}

func isCallable(v Value) bool {
	switch v.(type) {
	case *FunctionValue, *LambdaValue, *BuiltinValue, *BoundMethodValue:
		return true
	}
	return false
}

// guard makes an error of a panic in Go code that a script calls.
func guard(call func() (Value, error)) (v Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			v, err = nil, fmt.Errorf("the call panicked: %v", r)
		}
	}()
	return call()
}

// builtinRun is a builtin that runs in turns with the machine: until it calls
// back into the script, then again with the result of that call.
type builtinRun struct {
	next   func() (callback, bool)
	stop   func()
	yield  func(callback) bool
	reply  Value // for the callback it waits for
	result Value
	err    error
}

var errAbandoned = errors.New("the machine stopped")

func (m *Machine) startBuiltin(fn *BuiltinValue, args []Value, kwargs map[string]Value) *builtinRun {
	r := &builtinRun{}
	next, stop := iter.Pull(func(yield func(callback) bool) {
		r.yield = yield
		r.result, r.err = fn.Fn(args, kwargs)
	})
	r.next = next
	r.stop = func() {
		// The builtin runs to its end; whatever it does, no script code may run.
		m.ctx.callback = func(Value, []Value) (Value, error) { return nil, errAbandoned }
		defer func() {
			m.ctx.callback = nil
			_ = recover() // nobody waits for its result
		}()
		stop()
	}
	return r
}

// turn lets the builtin run up to its next callback. ok is false when it is done.
func (m *Machine) turn(r *builtinRun) (cb callback, ok bool) {
	m.ctx.callback = func(fn Value, args []Value) (Value, error) {
		if !r.yield(callback{fn: fn, args: args}) {
			return nil, errAbandoned
		}
		return r.reply, nil
	}
	before := *m.ctx.Limits
	defer func() {
		m.ctx.callback = nil
		m.uncountRefused(before)
		if p := recover(); p != nil {
			r.err = fmt.Errorf("the call panicked: %v", p)
			cb, ok = callback{}, false
		}
	}()
	return r.next()
}

// advance gives a running builtin its turn and then calls what it asks for.
func (m *Machine) advance(f *machineFrame) {
	c := f.call
	cb, ok := m.turn(c.running)
	if !ok {
		result, err := c.running.result, c.running.err
		c.running = nil
		if err != nil {
			f.phase, c.journal = callStart, nil // a retry starts over
		}
		m.done(result, err)
		return
	}
	cb.asked = c.works.keep(cb.args)
	c.journal = append(c.journal, cb)
	f.phase = callCallback
	// The builtins belong to the runtime, so what they call runs as if called from
	// the top level, as in Evaluator. A method belongs to the function it is in.
	env := m.root
	if c.fn.(*BuiltinValue).IsMethod {
		env = f.env
	}
	m.pushIn(env, f.node).call = &machineCall{fn: cb.fn, args: cb.args}
}

// replayBuiltins brings the builtins that a restored machine is in back to where
// they were. It comes before any step, for a step may change what they work on.
func (m *Machine) replayBuiltins() {
	for _, f := range m.stack {
		if c := f.call; c != nil && c.journal != nil && c.running == nil {
			if err := m.replay(c); err != nil {
				m.halt(FailedInterrupted, err)
				return
			}
		}
	}
}

// replay runs a builtin again with the results its callbacks gave before; no
// script code runs twice. That needs a builtin whose only effect is its result, as
// all are that take functions, and that what it works on is still the same, which
// Snapshot makes sure of. It is checked that it asks for the same calls.
func (m *Machine) replay(c *machineCall) error {
	fn := c.fn.(*BuiltinValue)
	counted := m.ctx.Limits.IterationCount
	m.ctx.Limits.IterationCount = 0 // these rounds have been counted
	defer func() { m.ctx.Limits.IterationCount = counted }()

	c.works = c.given()
	run := m.startBuiltin(fn, c.args, c.kwargs)
	cb, ok := m.turn(run)
	for i, was := range c.journal {
		if !ok || !sameCall(cb.args, was) {
			run.stop()
			return fmt.Errorf("cannot go on inside %s(): it does not make the same calls again", fn.Name)
		}
		if i < len(c.journal)-1 {
			c.works.add(was.result)
			run.reply = was.result
			cb, ok = m.turn(run)
		}
	}
	c.running = run
	return nil
}

// sameCall reports whether args are those of the call before. A builtin that loads
// something for its function, as one of the host may, makes a new list or map of it
// each time, so these need only be equal.
func sameCall(args []Value, was callback) bool {
	before := was.asked
	if before == nil {
		before = was.args
	}
	if len(args) != len(before) {
		return false
	}
	for i := range args {
		if args[i] == before[i] {
			continue
		}
		if args[i] == nil || before[i] == nil || args[i].Type() != before[i].Type() || !Equal(args[i], before[i]) {
			return false
		}
	}
	return true
}

// keep copies args with the lists, maps and sets that are not in c, which nobody
// else watches. It returns nil if there are none.
func (c contents) keep(args []Value) []Value {
	copies := map[Value]Value{}
	var copied func(v Value) Value
	copied = func(v Value) Value {
		if _, watched := c[v]; watched {
			return v
		}
		if made, ok := copies[v]; ok {
			return made
		}
		switch v := v.(type) {
		case *ListValue:
			made := &ListValue{Elements: make([]Value, len(v.Elements))}
			copies[v] = made
			for i, item := range v.Elements {
				made.Elements[i] = copied(item)
			}
			return made
		case *MapValue:
			made := NewMapValue()
			copies[v] = made
			for _, k := range v.Keys() {
				made.Set(k, copied(v.Pairs[k]))
			}
			return made
		case *SetValue:
			made := &SetValue{Elements: make(map[string]Value, len(v.Elements))}
			copies[v] = made
			for k, item := range v.Elements {
				made.Elements[k] = copied(item)
			}
			return made
		}
		return v
	}
	kept := make([]Value, len(args))
	for i, v := range args {
		kept[i] = copied(v)
	}
	if len(copies) == 0 {
		return nil
	}
	return kept
}

func sameValues(a, b []Value) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		switch a[i].(type) {
		case *NoneValue, *BoolValue, *IntValue, *FloatValue, *StringValue:
			if a[i].Type() == b[i].Type() && a[i].String() == b[i].String() {
				continue
			}
		}
		return false
	}
	return true
}

// MachineCall is a call to a service or, with an empty Service, to a builtin.
type MachineCall struct {
	Service string
	Method  string
	Args    []Value
	Kwargs  map[string]Value
}

// FailingCall is the service or builtin call on top of the frames, or nil. After
// a stop with FailedCall it is the call that failed.
func (m *Machine) FailingCall() *MachineCall {
	if len(m.stack) == 0 || m.top().call == nil {
		return nil
	}
	c := m.top().call
	call := &MachineCall{Args: c.args, Kwargs: c.kwargs}
	switch fn := c.fn.(type) {
	case *BoundMethodValue:
		call.Service, call.Method = fn.ServiceName, fn.Method
	case *BuiltinValue:
		call.Method = fn.Name
	default:
		return nil
	}
	return call
}

// AcceptResult gives what failed a result, as if it had come to it.
func (m *Machine) AcceptResult(result Value) {
	if c := m.top().call; c != nil && c.env != nil {
		m.ctx.ExitCall() // it failed between entering the function and its body
	}
	m.finish(result)
}

// ReplaceCall changes the failing call before it is made again.
func (m *Machine) ReplaceCall(call MachineCall) error {
	var fn Value
	if old, ok := m.top().call.fn.(*BuiltinValue); ok && call.Service == "" && call.Method == old.Name {
		fn = old // maybe a method, which is found through its value only
	} else if call.Service == "" {
		b, ok := m.ctx.Builtins[call.Method]
		if !ok {
			return fmt.Errorf("unknown builtin: %s", call.Method)
		}
		fn = b
	} else {
		svc, ok := m.ctx.Services[call.Service]
		if !ok {
			return fmt.Errorf("unknown service: %s", call.Service)
		}
		fn = &BoundMethodValue{ServiceName: call.Service, Service: svc, Method: call.Method}
	}
	kwargs := call.Kwargs
	if kwargs == nil {
		kwargs = map[string]Value{}
	}
	m.top().call = &machineCall{fn: fn, args: call.Args, kwargs: kwargs}
	return nil
}

// Restart prepares the step that failed to run again. An operation whose operands
// call nothing takes them anew, so that it sees variables changed since.
func (m *Machine) Restart() {
	if len(m.stack) == 0 || m.top().call != nil {
		return
	}
	f := m.top()
	var again ast.Node
	switch n := f.node.(type) {
	case *ast.InfixExpression, *ast.PrefixExpression, *ast.IndexExpression, *ast.SliceExpression,
		*ast.RangeExpression, *ast.MemberExpression:
		again = n
	case *ast.AssignStatement:
		if f.index == 0 {
			again = n
		}
	case *ast.ForStatement:
		if f.phase == 1 {
			again = n.Iterable
		}
	case *ast.ListComprehension:
		if f.phase == 1 {
			again = n.Iterable
		}
	case *ast.MapComprehension:
		if f.phase == 1 {
			again = n.Iterable
		}
	}
	if again == nil || callsSomething(again) {
		return
	}
	stopped := f.stopped
	f.become(f.node)
	f.stopped = stopped
}

// callsSomething reports whether evaluating n may do more than read variables. A
// comprehension does: it takes the items out of an iterator.
func callsSomething(n ast.Node) bool {
	x := &nodeIndex{number: map[ast.Node]int{}}
	x.walk(reflect.ValueOf(n))
	for _, n := range x.nodes {
		switch n.(type) {
		case *ast.CallExpression, *ast.PipelineExpression, *ast.ListComprehension, *ast.MapComprehension:
			return true
		}
	}
	return false
}
