package evaluator

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/standardbeagle/slop/internal/ast"
	"github.com/standardbeagle/slop/internal/limits"
)

// MachineSnapshot is a stopped Machine as plain data. What can be changed or
// shared, such as a list or a scope, is in Objects and referred to by its number
// there, counted from 1. So two variables that hold one list still do after a
// restore, and a list may contain itself.
type MachineSnapshot struct {
	Objects []snapObject         `json:"objects"`
	Frames  []snapFrame          `json:"frames"`
	Root    int                  `json:"root"`
	Last    snapValue            `json:"last"`
	Globals map[string]snapValue `json:"globals,omitempty"` // those the script changed
	Emitted []snapValue          `json:"emitted"`
	Log     []snapOperation      `json:"log,omitempty"`
	NextID  int64                `json:"next_id"`
	Used    snapUsed             `json:"used"`
}

// snapValue is a value. Text holds a scalar or a name, Ref the number of an object.
// The zero snapValue stands for no value.
type snapValue struct {
	Type string `json:"type,omitempty"`
	Text string `json:"text,omitempty"`
	Ref  int    `json:"ref,omitempty"`
}

// snapObject is one object; Kind says which fields it uses.
type snapObject struct {
	Kind  string      `json:"kind"`
	Name  string      `json:"name,omitempty"`
	Names []snapValue `json:"names,omitempty"` // variables or keys, one for each item
	Items []snapValue `json:"items,omitempty"`
	Value snapValue   `json:"value,omitzero"`
	Node  int         `json:"node,omitempty"`
	Scope int         `json:"scope,omitempty"` // of a function or env; the parent of a scope
	Base  int         `json:"base,omitempty"`

	Array int `json:"array,omitempty"` // a list is a part of an array, for lists can share one
	From  int `json:"from,omitempty"`
	Len   int `json:"len,omitempty"`
	Spare int `json:"spare,omitempty"`

	Current int  `json:"current,omitempty"`
	End     int  `json:"end,omitempty"`
	Step    int  `json:"step,omitempty"`
	Return  bool `json:"return,omitempty"`
	Break   bool `json:"break,omitempty"`
	Cont    bool `json:"continue,omitempty"`
	Stop    bool `json:"stop,omitempty"`
	Roll    bool `json:"rollback,omitempty"`
}

type snapFrame struct {
	Node    int         `json:"node"`
	Env     int         `json:"env"`
	Scope   int         `json:"scope"`
	Phase   int         `json:"phase,omitempty"`
	Index   int         `json:"index,omitempty"`
	Value   snapValue   `json:"value,omitzero"`
	Result  snapValue   `json:"result,omitzero"`
	Values  []snapValue `json:"values,omitempty"`
	Key     snapValue   `json:"key,omitzero"`
	Stopped bool        `json:"stopped,omitempty"`
	Iter    snapValue   `json:"iter,omitzero"`
	Loop    *snapLoop   `json:"loop,omitempty"`
	Try     *snapTry    `json:"try,omitempty"`
	Call    *snapCall   `json:"call,omitempty"`
}

type snapLoop struct {
	Limit   int64         `json:"limit,omitempty"`
	Rate    float64       `json:"rate,omitempty"`
	Timeout time.Duration `json:"timeout,omitempty"`
	Begun   bool          `json:"begun,omitempty"`
	Rounds  int64         `json:"rounds,omitempty"`
	Elapsed time.Duration `json:"elapsed,omitempty"`
}

type snapTry struct {
	CallDepth int64   `json:"call_depth"`
	Error     *string `json:"error,omitempty"`
}

type snapCall struct {
	Fn      snapValue            `json:"fn"`
	Args    []snapValue          `json:"args,omitempty"`
	Kwargs  map[string]snapValue `json:"kwargs,omitempty"`
	Env     int                  `json:"env,omitempty"`
	Journal []snapCallback       `json:"journal,omitempty"`
}

type snapCallback struct {
	Fn     snapValue   `json:"fn"`
	Args   []snapValue `json:"args,omitempty"`
	Asked  []snapValue `json:"asked,omitempty"`
	Result snapValue   `json:"result,omitzero"`
}

type snapOperation struct {
	ID         int64                `json:"id"`
	Timestamp  int64                `json:"timestamp,omitempty"`
	Type       string               `json:"type"`
	Service    string               `json:"service"`
	Method     string               `json:"method"`
	Args       []snapValue          `json:"args,omitempty"`
	Kwargs     map[string]snapValue `json:"kwargs,omitempty"`
	Result     snapValue            `json:"result,omitzero"`
	Error      *string              `json:"error,omitempty"`
	Reversible bool                 `json:"reversible,omitempty"`
	UndoMethod string               `json:"undo_method,omitempty"`
	UndoData   map[string]snapValue `json:"undo_data,omitempty"`
}

// snapUsed is what the script has used of its limits. The limits themselves are
// those of the runtime that goes on.
type snapUsed struct {
	Iterations int64   `json:"iterations"`
	LLMCalls   int64   `json:"llm_calls"`
	APICalls   int64   `json:"api_calls"`
	Cost       float64 `json:"cost"`
	CallDepth  int64   `json:"call_depth"`
	Seconds    int64   `json:"seconds"` // -1 before the clock has started
}

// maxSpare bounds the unused room behind the items of an array. It is kept because
// append writes there, which another list on the same array can see.
func maxSpare(items int) int { return 4*items + 64 }

type encoder struct {
	m       *Machine
	nodes   *nodeIndex
	bodies  map[ast.Node]int // the def or lambda of a body
	numbers map[any]int
	objects []snapObject
	todo    []func() error // objects that have a number but no content yet
	arrays  map[*Value]*encodedArray
}

// encodedArray is what lists use of one array. Distances are from its end, which
// all of them share, whatever item they begin with.
type encodedArray struct {
	number   int
	all      []Value // the longest view, up to the end of the array
	from, to int     // distances of the first item and of the end of the last one
	items    map[int]snapValue
}

// Snapshot saves a Machine that Run has stopped. It fails on a value that cannot
// be saved, such as one of a type of the host.
func (m *Machine) Snapshot() (*MachineSnapshot, error) {
	if m.stop == nil {
		return nil, errors.New("only a stopped machine can be saved")
	}
	e := &encoder{m: m, nodes: indexNodes(m.program), numbers: map[any]int{}, arrays: map[*Value]*encodedArray{}}
	e.bodies = e.nodes.bodies()
	s := &MachineSnapshot{Globals: map[string]snapValue{}, Emitted: []snapValue{}}
	var err error
	if s.Root, err = e.env(m.root); err != nil {
		return nil, err
	}
	if s.Last, err = e.value(m.last); err != nil {
		return nil, err
	}
	for name, v := range m.ctx.Globals.store {
		if b, ok := v.(*BuiltinValue); ok && m.ctx.Builtins[name] == b {
			continue
		}
		if svc, ok := v.(*ServiceValue); ok && svc.Name == name {
			continue
		}
		if s.Globals[name], err = e.value(v); err != nil {
			return nil, fmt.Errorf("global %s: %w", name, err)
		}
	}
	for _, f := range m.stack {
		frame, err := e.frame(f)
		if err != nil {
			return nil, err
		}
		s.Frames = append(s.Frames, frame)
	}
	if emitted, err := e.values(m.ctx.Emitted); err != nil {
		return nil, err
	} else if emitted != nil {
		s.Emitted = emitted
	}
	for _, op := range m.ctx.TxLog.GetOperations() {
		saved, err := e.operation(op)
		if err != nil {
			return nil, err
		}
		s.Log = append(s.Log, saved)
	}
	for len(e.todo) > 0 {
		next := e.todo[len(e.todo)-1]
		e.todo = e.todo[:len(e.todo)-1]
		if err := next(); err != nil {
			return nil, err
		}
	}
	e.finishArrays()
	s.Objects = e.objects
	s.NextID = m.ctx.TxLog.nextID
	l := m.ctx.Limits
	s.Used = snapUsed{l.IterationCount, l.LLMCallCount, l.APICallCount, l.TotalCost, l.CallDepth, -1}
	if l.StartTime != 0 {
		s.Used.Seconds = max(0, time.Now().Unix()-l.StartTime)
	}
	return s, nil
}

// bodies maps the body of each def and lambda to the number of that node.
func (x *nodeIndex) bodies() map[ast.Node]int {
	bodies := map[ast.Node]int{}
	for i, n := range x.nodes {
		switch n := n.(type) {
		case *ast.DefStatement:
			bodies[n.Body] = i
		case *ast.LambdaExpression:
			bodies[n.Body] = i
		}
	}
	return bodies
}

// object gives key a number. fill makes its content later, so that objects can
// refer to each other in circles and be nested to any depth.
func (e *encoder) object(key any, fill func() (snapObject, error)) int {
	if n, ok := e.numbers[key]; ok {
		return n
	}
	e.objects = append(e.objects, snapObject{})
	n := len(e.objects)
	e.numbers[key] = n
	e.todo = append(e.todo, func() error {
		o, err := fill()
		e.objects[n-1] = o
		return err
	})
	return n
}

func encodeText(kind, s string) snapValue {
	if utf8.ValidString(s) {
		return snapValue{Type: kind, Text: s}
	}
	return snapValue{Type: kind + "_base64", Text: base64.StdEncoding.EncodeToString([]byte(s))}
}

func (e *encoder) value(v Value) (snapValue, error) {
	ref := func(fill func() (snapObject, error)) (snapValue, error) {
		return snapValue{Type: "ref", Ref: e.object(v, fill)}, nil
	}
	switch v := v.(type) {
	case nil:
		return snapValue{}, nil
	case *NoneValue:
		return snapValue{Type: "none"}, nil
	case *BoolValue:
		return snapValue{Type: "bool", Text: strconv.FormatBool(v.Value)}, nil
	case *IntValue:
		return snapValue{Type: "int", Text: strconv.FormatInt(v.Value, 10)}, nil
	case *FloatValue:
		return snapValue{Type: "float", Text: strconv.FormatFloat(v.Value, 'g', -1, 64)}, nil
	case *StringValue:
		return encodeText("string", v.Value), nil
	case *ServiceValue:
		return snapValue{Type: "service", Text: v.Name}, nil
	case *BuiltinValue:
		if !v.IsMethod {
			if e.m.ctx.Builtins[v.Name] != v {
				return snapValue{}, fmt.Errorf("the builtin %s is not registered under its name", v.Name)
			}
			return snapValue{Type: "builtin", Text: v.Name}, nil
		}
		return ref(func() (o snapObject, err error) {
			o = snapObject{Kind: "method", Name: v.Method}
			o.Value, err = e.value(v.Receiver)
			return o, err
		})
	case *BoundMethodValue:
		return ref(func() (snapObject, error) {
			return snapObject{Kind: "service_method", Name: v.Method, Value: snapValue{Type: "service", Text: v.ServiceName}}, nil
		})
	case *ListValue:
		return ref(func() (snapObject, error) { return e.view("list", v.Elements) })
	case *IteratorValue:
		return ref(func() (snapObject, error) {
			o := snapObject{}
			if v.Items != nil {
				var err error
				if o, err = e.view("", v.Items); err != nil {
					return o, err
				}
			}
			o.Kind, o.Name, o.Current, o.End, o.Step = "iterator", v.Type_, v.Current, v.End, v.Step
			return o, nil
		})
	case *MapValue:
		return ref(func() (snapObject, error) { return e.pairs("map", v.Keys(), v.Pairs) })
	case *SetValue:
		return ref(func() (snapObject, error) { return e.pairs("set", sortedKeys(v.Elements), v.Elements) })
	case *SlopError:
		return ref(func() (o snapObject, err error) {
			o = snapObject{Kind: "error", Names: []snapValue{encodeText("string", v.Message)}}
			o.Value, err = e.value(v.Data)
			return o, err
		})
	case *FunctionValue:
		return ref(func() (snapObject, error) { return e.function(v.Body, v.Env, v.Name) })
	case *LambdaValue:
		return ref(func() (snapObject, error) { return e.function(v.Body, v.Env, "a lambda") })
	}
	return snapValue{}, fmt.Errorf("a value of type %s cannot be saved", v.Type())
}

func (e *encoder) values(vs []Value) ([]snapValue, error) {
	var out []snapValue
	for _, v := range vs {
		s, err := e.value(v)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (e *encoder) named(vs map[string]Value) (map[string]snapValue, error) {
	if len(vs) == 0 {
		return nil, nil
	}
	out := make(map[string]snapValue, len(vs))
	for name, v := range vs {
		s, err := e.value(v)
		if err != nil {
			return nil, err
		}
		out[name] = s
	}
	return out, nil
}

func sortedKeys(m map[string]Value) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (e *encoder) pairs(kind string, keys []string, vs map[string]Value) (snapObject, error) {
	o := snapObject{Kind: kind}
	for _, k := range keys {
		v, err := e.value(vs[k])
		if err != nil {
			return o, fmt.Errorf("%s: %w", k, err)
		}
		o.Names = append(o.Names, encodeText("string", k))
		o.Items = append(o.Items, v)
	}
	return o, nil
}

func (e *encoder) function(body ast.Node, env *Scope, name string) (snapObject, error) {
	node, ok := e.bodies[body]
	if !ok {
		return snapObject{}, fmt.Errorf("%s was not made by this script", name)
	}
	return snapObject{Kind: "function", Node: node, Scope: e.scope(env)}, nil
}

func (e *encoder) scope(s *Scope) int {
	if s == nil {
		return 0
	}
	return e.object(s, func() (snapObject, error) {
		if s == e.m.ctx.Globals {
			return snapObject{Kind: "globals"}, nil
		}
		o, err := e.pairs("scope", sortedKeys(s.store), s.store)
		o.Scope = e.scope(s.parent)
		return o, err
	})
}

func (e *encoder) env(f *evalFrame) (int, error) {
	return e.object(f, func() (snapObject, error) {
		o := snapObject{Kind: "env", Scope: e.scope(f.Scope), Base: e.scope(f.baseScope),
			Return: f.shouldReturn, Break: f.shouldBreak, Cont: f.shouldContinue, Stop: f.shouldStop, Roll: f.rollback}
		var err error
		o.Value, err = e.value(f.returnValue)
		return o, err
	}), nil
}

// view describes the list items as a part of the array they are in.
func (e *encoder) view(kind string, items []Value) (snapObject, error) {
	o := snapObject{Kind: kind, Len: len(items)}
	if cap(items) == 0 {
		return o, nil
	}
	all := items[:cap(items)]
	end := &all[len(all)-1]
	a := e.arrays[end]
	if a == nil {
		e.objects = append(e.objects, snapObject{})
		a = &encodedArray{number: len(e.objects), all: all, from: len(all), to: len(all) - len(items), items: map[int]snapValue{}}
		e.arrays[end] = a
	}
	if len(all) > len(a.all) {
		a.all = all
	}
	a.from = max(a.from, len(all))
	a.to = min(a.to, len(all)-len(items))
	for distance := a.from; distance > a.to; distance-- {
		if _, done := a.items[distance]; done {
			continue
		}
		v, err := e.value(a.all[len(a.all)-distance])
		if err != nil {
			return o, err
		}
		a.items[distance] = v
	}
	o.Array = a.number
	o.From = len(all) // for finishArrays, which knows where the array begins
	return o, nil
}

func (e *encoder) finishArrays() {
	begin := map[int]int{}
	for _, a := range e.arrays {
		o := snapObject{Kind: "array", Spare: min(a.to, maxSpare(a.from-a.to))}
		for distance := a.from; distance > a.to; distance-- {
			o.Items = append(o.Items, a.items[distance])
		}
		e.objects[a.number-1] = o
		begin[a.number] = a.from
	}
	for i := range e.objects {
		if o := &e.objects[i]; o.Array != 0 {
			o.From = begin[o.Array] - o.From
		}
	}
}

func (e *encoder) frame(f *machineFrame) (s snapFrame, err error) {
	node, ok := e.nodes.number[f.node]
	if !ok {
		return s, fmt.Errorf("a node of type %T is not part of the script", f.node)
	}
	s = snapFrame{Node: node, Scope: e.scope(f.scope), Phase: f.phase, Index: f.index, Stopped: f.stopped}
	if f.key != "" {
		s.Key = encodeText("string", f.key)
	}
	if s.Env, err = e.env(f.env); err != nil {
		return s, err
	}
	if s.Value, err = e.value(f.value); err != nil {
		return s, err
	}
	if s.Result, err = e.value(f.result); err != nil {
		return s, err
	}
	if s.Values, err = e.values(f.values); err != nil {
		return s, err
	}
	if f.iter != nil {
		if s.Iter, err = e.value(f.iter); err != nil {
			return s, err
		}
	}
	if f.loop != nil {
		o := f.loop.options
		s.Loop = &snapLoop{Limit: o.Limit, Rate: o.Rate, Timeout: o.Timeout}
		if f.loop.control != nil {
			s.Loop.Begun, s.Loop.Rounds, s.Loop.Elapsed = true, f.loop.control.Iterations(), f.loop.control.Elapsed()
		}
	}
	if f.try != nil {
		s.Try = &snapTry{CallDepth: f.try.callDepth, Error: errorText(f.try.err)}
	}
	if f.call != nil {
		s.Call, err = e.call(f.call)
	}
	return s, err
}

func errorText(err error) *string {
	if err == nil {
		return nil
	}
	text := err.Error()
	return &text
}

func (e *encoder) call(c *machineCall) (s *snapCall, err error) {
	s = &snapCall{}
	if c.journal != nil && c.works.changed() {
		return s, fmt.Errorf("the script is inside %s() and has changed a list or map that %[1]s() works on", c.fn.(*BuiltinValue).Name)
	}
	if s.Fn, err = e.value(c.fn); err != nil {
		return s, err
	}
	if s.Args, err = e.values(c.args); err != nil {
		return s, err
	}
	if s.Kwargs, err = e.named(c.kwargs); err != nil {
		return s, err
	}
	if c.env != nil {
		if s.Env, err = e.env(c.env); err != nil {
			return s, err
		}
	}
	for _, cb := range c.journal {
		var saved snapCallback
		if saved.Fn, err = e.value(cb.fn); err != nil {
			return s, err
		}
		if saved.Args, err = e.values(cb.args); err != nil {
			return s, err
		}
		if saved.Asked, err = e.values(cb.asked); err != nil {
			return s, err
		}
		if saved.Result, err = e.value(cb.result); err != nil {
			return s, err
		}
		s.Journal = append(s.Journal, saved)
	}
	return s, nil
}

func (e *encoder) operation(op Operation) (s snapOperation, err error) {
	s = snapOperation{ID: op.ID, Timestamp: op.Timestamp, Type: op.Type, Service: op.Service, Method: op.Method,
		Error: errorText(op.Error), Reversible: op.Reversible, UndoMethod: op.UndoMethod}
	if s.Args, err = e.values(op.Args); err != nil {
		return s, err
	}
	if s.Kwargs, err = e.named(op.Kwargs); err != nil {
		return s, err
	}
	if s.Result, err = e.value(op.Result); err != nil {
		return s, err
	}
	s.UndoData, err = e.named(op.UndoData)
	return s, err
}

// decoder makes a Machine from a snapshot. Its methods panic with a decodeError.
type decoder struct {
	eval    *Evaluator
	ctx     *Context
	nodes   *nodeIndex
	objects []snapObject
	made    []any // *Scope, *evalFrame, []Value or Value

	services map[string]*ServiceValue
}

type decodeError struct{ error }

func decodeFail(format string, args ...any) {
	panic(decodeError{fmt.Errorf(format, args...)})
}

// RestoreMachine makes the Machine that a snapshot was taken of, in the context
// of eval, which must have the builtins and services the script uses. Nothing in
// that context changes before Install.
func RestoreMachine(eval *Evaluator, program *ast.Program, s *MachineSnapshot) (r *Restored, err error) {
	defer func() {
		if p := recover(); p != nil {
			failed, ok := p.(decodeError)
			if !ok {
				failed = decodeError{fmt.Errorf("%v", p)}
			}
			r, err = nil, fmt.Errorf("malformed snapshot: %w", failed.error)
		}
	}()
	if len(program.Modules) > 0 {
		return nil, ErrModules
	}
	d := &decoder{eval: eval, ctx: eval.ctx, nodes: indexNodes(program), objects: s.Objects, services: map[string]*ServiceValue{}}
	d.allocate()
	for i := range d.objects {
		d.fill(i)
	}
	d.checkScopes()
	m := &Machine{eval: &Evaluator{ctx: eval.ctx}, ctx: eval.ctx, program: program}
	m.root = d.env(s.Root)
	m.eval.frame = m.root
	m.last = d.value(s.Last)
	if len(s.Frames) == 0 {
		decodeFail("no frames")
	}
	for _, f := range s.Frames {
		m.stack = append(m.stack, d.frame(f))
	}
	r = &Restored{Machine: m, used: s.Used, globals: d.named(s.Globals), emitted: append([]Value{}, d.present(s.Emitted)...)}
	r.log = &TransactionLog{Operations: []Operation{}, nextID: s.NextID}
	for _, op := range s.Log {
		r.log.Operations = append(r.log.Operations, d.operation(op))
	}
	return r, nil
}

// Restored is a Machine that is not yet part of its context.
type Restored struct {
	*Machine
	used    snapUsed
	globals map[string]Value
	emitted []Value
	log     *TransactionLog
}

// Emitted is what the script had emitted.
func (r *Restored) Emitted() []Value { return r.emitted }

// Install puts the state of the script into the context and gives the Machine
// that can run there. The time the script was stopped does not count for limits.
func (r *Restored) Install(eval *Evaluator) *Machine {
	ctx := r.ctx
	for name, v := range r.globals {
		ctx.Globals.Set(name, v)
	}
	ctx.Emitted, ctx.TxLog = r.emitted, r.log
	l := ctx.Limits
	l.IterationCount, l.LLMCallCount, l.APICallCount = r.used.Iterations, r.used.LLMCalls, r.used.APICalls
	l.TotalCost, l.CallDepth, l.StartTime = r.used.Cost, r.used.CallDepth, 0
	if r.used.Seconds >= 0 {
		l.StartTime = time.Now().Unix() - r.used.Seconds
	}
	eval.frame = r.root
	eval.syncFrameToCtx()
	return r.Machine
}

// allocate makes every object without its content, so that fill can link them.
func (d *decoder) allocate() {
	d.made = make([]any, len(d.objects))
	for i, o := range d.objects {
		switch o.Kind {
		case "globals":
			d.made[i] = d.ctx.Globals
		case "scope":
			d.made[i] = NewScope()
		case "env":
			d.made[i] = &evalFrame{}
		case "array":
			if o.Spare < 0 || o.Spare > maxSpare(len(o.Items)) {
				decodeFail("object %d: spare %d", i+1, o.Spare)
			}
			d.made[i] = make([]Value, len(o.Items), len(o.Items)+o.Spare)
		case "list":
			d.made[i] = &ListValue{}
		case "iterator":
			d.made[i] = &IteratorValue{}
		case "map":
			d.made[i] = NewMapValue()
		case "set":
			d.made[i] = NewSetValue()
		case "error":
			d.made[i] = &SlopError{}
		case "method":
			d.made[i] = &BuiltinValue{}
		case "service_method":
			d.made[i] = &BoundMethodValue{}
		case "function":
			switch d.node(o.Node).(type) {
			case *ast.DefStatement:
				d.made[i] = &FunctionValue{}
			case *ast.LambdaExpression:
				d.made[i] = &LambdaValue{}
			default:
				decodeFail("object %d: node %d is not a function", i+1, o.Node)
			}
		default:
			decodeFail("object %d: unknown kind %q", i+1, o.Kind)
		}
	}
}

func (d *decoder) fill(i int) {
	o := d.objects[i]
	switch made := d.made[i].(type) {
	case *Scope:
		if o.Kind == "globals" {
			return
		}
		d.eachPair(o, func(name string, v Value) { made.store[name] = v })
		if o.Scope != 0 {
			made.parent = d.scope(o.Scope)
		}
	case *evalFrame:
		*made = evalFrame{Scope: d.scope(o.Scope), baseScope: d.scope(o.Base), returnValue: d.value(o.Value),
			shouldReturn: o.Return, shouldBreak: o.Break, shouldContinue: o.Cont, shouldStop: o.Stop, rollback: o.Roll}
	case []Value:
		copy(made, d.values(o.Items))
	case *ListValue:
		made.Elements = d.view(o)
		if made.Elements == nil {
			made.Elements = []Value{}
		}
	case *IteratorValue:
		*made = IteratorValue{Type_: o.Name, Current: o.Current, End: o.End, Step: o.Step, Items: d.view(o)}
		if made.Items == nil && o.Name != "range" {
			made.Items = []Value{}
		}
		if made.Current < 0 && made.Items != nil || made.Items == nil && made.Step == 0 {
			decodeFail("object %d: impossible iterator", i+1)
		}
	case *MapValue:
		d.eachPair(o, made.Set)
	case *SetValue:
		d.eachPair(o, func(k string, v Value) { made.Elements[k] = v })
	case *SlopError:
		if len(o.Names) != 1 {
			decodeFail("object %d: error without a message", i+1)
		}
		made.Message, made.Data = d.text(o.Names[0]), d.value(o.Value)
	case *BuiltinValue:
		method, err := d.eval.memberValue(d.must(o.Value), o.Name, false)
		b, ok := method.(*BuiltinValue)
		if err != nil || !ok || !b.IsMethod {
			decodeFail("object %d: no method %q", i+1, o.Name)
		}
		*made = *b
	case *BoundMethodValue:
		svc, ok := d.value(o.Value).(*ServiceValue)
		if !ok {
			decodeFail("object %d: no service", i+1)
		}
		*made = BoundMethodValue{ServiceName: svc.Name, Service: svc.Service, Method: o.Name}
	case *FunctionValue:
		n := d.node(o.Node).(*ast.DefStatement)
		*made = FunctionValue{Name: n.Name.Value, Parameters: n.Parameters, Body: n.Body, Env: d.scope(o.Scope)}
	case *LambdaValue:
		n := d.node(o.Node).(*ast.LambdaExpression)
		*made = LambdaValue{Parameters: n.Parameters, Body: n.Body, Env: d.scope(o.Scope),
			TokenLine: n.Token.Line, TokenColumn: n.Token.Column}
	}
}

// checkScopes refuses a scope that encloses itself: a lookup would never end.
func (d *decoder) checkScopes() {
	fine := map[*Scope]bool{nil: true}
	for i, made := range d.made {
		s, ok := made.(*Scope)
		if !ok {
			continue
		}
		path := map[*Scope]bool{}
		for ; !fine[s]; s = s.parent {
			if path[s] {
				decodeFail("object %d: scope encloses itself", i+1)
			}
			path[s] = true
		}
		for s := range path {
			fine[s] = true
		}
	}
}

func (d *decoder) node(n int) ast.Node {
	if n < 0 || n >= len(d.nodes.nodes) {
		decodeFail("no node %d", n)
	}
	return d.nodes.nodes[n]
}

func (d *decoder) object(ref int) any {
	if ref < 1 || ref > len(d.made) {
		decodeFail("no object %d", ref)
	}
	return d.made[ref-1]
}

func (d *decoder) scope(ref int) *Scope {
	s, ok := d.object(ref).(*Scope)
	if !ok {
		decodeFail("object %d is not a scope", ref)
	}
	return s
}

func (d *decoder) env(ref int) *evalFrame {
	f, ok := d.object(ref).(*evalFrame)
	if !ok {
		decodeFail("object %d is not an env", ref)
	}
	return f
}

func (d *decoder) view(o snapObject) []Value {
	if o.Array == 0 {
		return nil
	}
	array, ok := d.object(o.Array).([]Value)
	if !ok || o.From < 0 || o.Len < 0 || o.From > len(array) || o.Len > len(array)-o.From {
		decodeFail("no items %d+%d in object %d", o.From, o.Len, o.Array)
	}
	return array[o.From : o.From+o.Len]
}

func (d *decoder) eachPair(o snapObject, add func(string, Value)) {
	if len(o.Names) != len(o.Items) {
		decodeFail("%d names for %d items", len(o.Names), len(o.Items))
	}
	for i, name := range o.Names {
		add(d.text(name), d.must(o.Items[i]))
	}
}

func (d *decoder) text(s snapValue) string {
	v, ok := d.value(s).(*StringValue)
	if !ok {
		decodeFail("%q is not a string", s.Type)
	}
	return v.Value
}

// must is value where there has to be one.
func (d *decoder) must(s snapValue) Value {
	v := d.value(s)
	if v == nil {
		decodeFail("a value is missing")
	}
	return v
}

func (d *decoder) value(s snapValue) Value {
	var v Value
	var err error
	switch s.Type {
	case "":
		return nil
	case "none":
		return NONE
	case "bool":
		var b bool
		b, err = strconv.ParseBool(s.Text)
		v = NewBool(b)
	case "int":
		var n int64
		n, err = strconv.ParseInt(s.Text, 10, 64)
		v = &IntValue{Value: n}
	case "float":
		var f float64
		f, err = strconv.ParseFloat(s.Text, 64)
		v = &FloatValue{Value: f}
	case "string":
		v = &StringValue{Value: s.Text}
	case "string_base64":
		var b []byte
		b, err = base64.StdEncoding.DecodeString(s.Text)
		v = &StringValue{Value: string(b)}
	case "builtin":
		b, ok := d.ctx.Builtins[s.Text]
		if !ok {
			decodeFail("this runtime has no builtin %s", s.Text)
		}
		return b
	case "service":
		return d.service(s.Text)
	case "ref":
		v, ok := d.object(s.Ref).(Value)
		if !ok {
			decodeFail("object %d is not a value", s.Ref)
		}
		return v
	default:
		decodeFail("unknown type %q", s.Type)
	}
	if err != nil {
		decodeFail("%s: %v", s.Type, err)
	}
	return v
}

// service gives one value for each service: they are equal only to themselves.
func (d *decoder) service(name string) Value {
	if v, ok := d.services[name]; ok {
		return v
	}
	svc, ok := d.ctx.Services[name]
	if !ok {
		decodeFail("this runtime has no service %s", name)
	}
	v, ok := d.ctx.Globals.store[name].(*ServiceValue)
	if !ok || v.Name != name {
		v = &ServiceValue{Name: name, Service: svc}
	}
	d.services[name] = v
	return v
}

func (d *decoder) values(ss []snapValue) []Value {
	var vs []Value
	for _, s := range ss {
		vs = append(vs, d.value(s))
	}
	return vs
}

// present is values where none may be missing.
func (d *decoder) present(ss []snapValue) []Value {
	var vs []Value
	for _, s := range ss {
		vs = append(vs, d.must(s))
	}
	return vs
}

func (d *decoder) named(ss map[string]snapValue) map[string]Value {
	vs := make(map[string]Value, len(ss))
	for name, s := range ss {
		vs[name] = d.must(s)
	}
	return vs
}

func (d *decoder) frame(s snapFrame) *machineFrame {
	f := &machineFrame{node: d.node(s.Node), env: d.env(s.Env), scope: d.scope(s.Scope), phase: s.Phase, index: s.Index,
		value: d.value(s.Value), result: d.value(s.Result), values: d.values(s.Values), stopped: s.Stopped}
	if s.Phase < 0 || s.Phase > lastPhase(f.node, s.Call != nil) || s.Index < 0 {
		decodeFail("impossible phase %d or index %d in a %T", s.Phase, s.Index, f.node)
	}
	if s.Key != (snapValue{}) {
		f.key = d.text(s.Key)
	}
	if s.Iter != (snapValue{}) {
		iter, ok := d.value(s.Iter).(*IteratorValue)
		if !ok {
			decodeFail("iter is not an iterator")
		}
		f.iter = iter
	}
	if s.Loop != nil {
		if s.Loop.Elapsed < 0 || s.Loop.Rounds < 0 || math.IsNaN(s.Loop.Rate) {
			decodeFail("impossible loop")
		}
		f.loop = &machineLoop{options: limits.LoopOptions{Limit: s.Loop.Limit, Rate: s.Loop.Rate, Timeout: s.Loop.Timeout}}
		if s.Loop.Begun {
			f.loop.resume = s.Loop
		}
	}
	if _, isTry := f.node.(*ast.TryStatement); s.Try != nil {
		if !isTry || s.Call != nil {
			decodeFail("try in a node that is none")
		}
		f.try = &machineTry{callDepth: s.Try.CallDepth}
		if s.Try.Error != nil {
			f.try.err = errors.New(*s.Try.Error)
		}
	}
	if s.Call != nil {
		f.call = d.call(s.Call)
	}
	return f
}

// lastPhase is the highest phase the step of a node or call handles. In one above
// it a frame would stay for ever.
func lastPhase(n ast.Node, call bool) int {
	if call {
		return callCallback
	}
	switch n.(type) {
	case *ast.AssignStatement, *ast.ForStatement, *ast.ListComprehension, *ast.MapComprehension:
		return 6
	case *ast.MatchStatement, *ast.MatchExpression:
		return 5
	case *ast.TryStatement:
		return tryCatch
	case *ast.MapLiteral, *ast.PauseStatement:
		return 2
	}
	return 1
}

func (d *decoder) call(s *snapCall) *machineCall {
	c := &machineCall{fn: d.must(s.Fn), args: d.present(s.Args), kwargs: d.named(s.Kwargs)}
	if s.Env != 0 {
		c.env = d.env(s.Env)
	}
	for _, cb := range s.Journal {
		if _, ok := c.fn.(*BuiltinValue); !ok {
			decodeFail("only builtins have a journal")
		}
		was := callback{fn: d.must(cb.Fn), args: d.present(cb.Args), result: d.value(cb.Result)}
		if len(cb.Asked) > 0 {
			was.asked = d.present(cb.Asked)
		}
		c.journal = append(c.journal, was)
	}
	return c
}

func (d *decoder) operation(s snapOperation) Operation {
	op := Operation{ID: s.ID, Timestamp: s.Timestamp, Type: s.Type, Service: s.Service, Method: s.Method,
		Args: d.present(s.Args), Result: d.value(s.Result), Reversible: s.Reversible, UndoMethod: s.UndoMethod}
	if s.Kwargs != nil {
		op.Kwargs = d.named(s.Kwargs)
	}
	if s.UndoData != nil {
		op.UndoData = d.named(s.UndoData)
	}
	if s.Error != nil {
		op.Error = errors.New(*s.Error)
	}
	return op
}

// resumeLoops starts the clocks of the loops a restored Machine is in.
func (m *Machine) resumeLoops(ctx context.Context) {
	for _, f := range m.stack {
		if f.loop != nil && f.loop.resume != nil {
			f.loop.control = limits.ResumeLoopController(ctx, f.loop.options, f.loop.resume.Rounds, f.loop.resume.Elapsed)
			f.loop.resume = nil
		}
	}
}
