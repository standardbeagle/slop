package slop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardbeagle/slop/internal/evaluator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stepContext ends when Err has been asked steps times, which a run does before
// each step. So a test can stop a script anywhere.
type stepContext struct {
	context.Context
	left atomic.Int64
}

func afterSteps(n int) *stepContext {
	c := &stepContext{Context: context.Background()}
	c.left.Store(int64(n))
	return c
}

func (c *stepContext) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// recorder is a service that logs its calls and fails when told to.
type recorder struct {
	log  *[]string
	fail map[string]int // method: how many calls fail
}

func (s recorder) Call(method string, args []Value, kwargs map[string]Value) (Value, error) {
	*s.log = append(*s.log, fmt.Sprintf("%s%v%v", method, NewListValue(args), len(kwargs)))
	switch {
	case s.fail[method] > 0:
		s.fail[method]--
		return nil, errors.New(method + " is down")
	case method == "refuse":
		return nil, errors.New("refused")
	case method == "crash":
		panic("crashed")
	case len(args) > 0:
		return args[0], nil
	}
	return NewIntValue(int64(len(*s.log))), nil
}

func testRuntime(log *[]string) *Runtime {
	rt := NewRuntimeWithConfig(Config{MaxIterations: 5000, MaxCallDepth: 100})
	rt.RegisterService("svc", recorder{log: log})
	return rt
}

type outcome struct {
	Result, Err string
	Emitted     string
	Calls       []string
	Iterations  int64
	Depth       int64
}

func outcomeOf(rt *Runtime, v Value, err error, emitted []Value, log []string) outcome {
	o := outcome{Emitted: text(NewListValue(emitted), &evaluator.Walk{}), Calls: log,
		// Execute counts the round that a limit refused, too.
		Iterations: min(rt.Context().Limits.IterationCount, 5000), Depth: rt.Context().Limits.CallDepth}
	if err != nil {
		o.Err, o.Depth = err.Error(), 0
	} else {
		o.Result = v.Type() + " " + text(v, &evaluator.Walk{})
	}
	return o
}

// text is String with the items of sets in order, which change place at each print.
func text(v Value, walk *evaluator.Walk) string {
	var parts []string
	switch v := v.(type) {
	case *evaluator.SetValue:
		for _, e := range v.Elements {
			parts = append(parts, text(e, walk))
		}
		sort.Strings(parts)
	case *ListValue:
		if walk.Enter(v) != nil {
			return "[...]"
		}
		defer walk.Leave(v)
		for _, e := range v.Elements {
			parts = append(parts, text(e, walk))
		}
	case *MapValue:
		if walk.Enter(v) != nil {
			return "{...}"
		}
		defer walk.Leave(v)
		for _, k := range v.Keys() {
			parts = append(parts, k+": "+text(v.Pairs[k], walk))
		}
	default:
		return v.String()
	}
	return v.Type() + "(" + strings.Join(parts, ", ") + ")"
}

func resultOutcome(rt *Runtime, r *ExecutionResult, log []string) outcome {
	var err error
	if r.Status == StatusFailed {
		err = r.Checkpoint.Failure.Err
	}
	return outcomeOf(rt, r.Result, err, r.Emitted, log)
}

// throughJSON gives the checkpoint another process would read.
func throughJSON(t *testing.T, c *Checkpoint) *Checkpoint {
	t.Helper()
	data, err := MarshalCheckpoint(c)
	require.NoError(t, err)
	read, err := UnmarshalCheckpoint(data)
	require.NoError(t, err)
	return read
}

var scripts = map[string]string{
	"nested loops": `
total = 0
for i, x in [1, 2, 3]:
    for y in range(4):
        if y == 1:
            continue
        elif x == 2 and y == 3:
            break
        else:
            total += x * y
        emit(total)
    emit(i: i, total: total)
total
`,
	"functions": `
def fact(n):
    if n <= 1:
        return 1
    return n * fact(n - 1)
def outer(a, b = fact(3), c = 1):
    def inner(x):
        return x + a + b
    out = []
    for v in [1, 2]:
        out.append(inner(v) * c)
    return out
emit(outer(1), outer(1, c: 5), outer(b: 2, a: 7))
fact(6)
`,
	"return from nested loops": `
def find(rows, want):
    for i, row in rows:
        for j, v in row:
            if v == want:
                return [i, j]
    return none
[find([[1, 2], [3, 4]], 3), find([], 1)]
`,
	"closures": `
def make(n):
    return x -> x + n
fs = []
for i in range(3):
    fs.append(make(i * 10))
emit(fs[0](1), fs[1](1), fs[2](1))
g = (a, b) -> a * b
g(6, 7)
`,
	"shared lists": `
a = [1, 2, 3]
b = a
m = {"xs": a, self: none}
m["self"] = m
def grow(xs):
    xs.append(len(xs))
    return xs
for i in range(3):
    c = grow(b)
    c[0] = i
m.xs[1] = "changed"
emit(a, b, m.xs, m.self.self.xs == a)
a
`,
	"list changed while looped over": `
xs = [1, 2, 3, 4]
seen = []
for x in xs:
    seen.append(x)
    if x < 4:
        xs[x] = xs[x] * 10
    xs.append(0)
[seen, xs]
`,
	"appending to a shared array": `
a = [1, 2, 3, 4, 5]
a.pop()
b = take(a, 2)
b.append(9)
a.append(7)
[a, b]
`,
	"try": `
def risky(n):
    for i in range(3):
        if i == n:
            svc.refuse(i)
    return "fine"
out = []
for n in range(4):
    try:
        out.append(risky(n))
        out.append(1 / (n - 3))
    catch error:
        out.append("caught")
try:
    try:
        nothing_here
    catch error:
        also_missing
catch error:
    out.append("outer")
out
`,
	"error in a function": `
def f(xs):
    for x in xs:
        emit(x)
        y = xs[x]
f([1, 5])
`,
	"service errors": `
svc.ok(1)
svc.refuse(2)
svc.ok(3)
`,
	"match": `
def big(v):
    return is_int(v) and v > 100
def kind(v):
    large = big(v)
    match v:
        0 -> "zero"
        n if large -> "big"
        "a" -> "letter"
        none -> "nothing"
        _ -> "other"
out = []
for v in [0, 5, 500, "a", none]:
    out.append(kind(v))
out
`,
	"callbacks": `
def slow(x):
    n = 0
    for i in range(x):
        n += svc.echo(i)
    return n
xs = [3, 1, 2]
emit(map(xs, slow), xs | filter(x -> x > 1) | map(x -> x * 2))
emit(reduce(xs, (a, b) -> a + slow(b), 0))
emit(sorted(xs, slow), any(xs, x -> x == 2), all(xs, x -> svc.echo(x) > 1))
xs.sort(x -> 0 - slow(x))
emit(map(xs, x -> map([1, 2], y -> x * y)))
xs | map(slow) | sum
`,
	"callback that fails": `
def bad(x):
    if x == 2:
        return x.missing.field
    return x
try:
    map([1, 2, 3], bad)
catch error:
    emit("caught")
map([1, 2, 3], x -> svc.refuse(x))
`,
	"callback that changes its list": `
xs = [1, 2, 3]
def f(x):
    ys.append(x)
    return len(ys)
ys = []
[map(xs, f), ys]
`,
	"comprehensions": `
def twice(x):
    return svc.echo(x) * 2
squares = [twice(x) + i for i, x in range(6) if x % 2 == 0]
index = {str(k): [v, twice(k)] for k, v in [[1, "a"], [2, "b"]]}
rows = [[x * y for y in [1, 2, 3]] for x in [1, 2]]
[squares, index, rows]
`,
	"expressions": `
m = {"a": {"b": [1, 2, 3, 4]}, c: 1.5}
s = {1, 2, 3}
n = none
emit(m.a.b[1:3], m?.zzz, n?.x, m["c"], "text"[1:], 3 in s, not true)
emit(1 if m.c > 1 else 2, n or "default", 0 and nothing, -m.c, "abc".upper())
m.a.b[0] += 5
m.new = m.a.b[-1:]
x = 3
y = x
x -= 1
[m, x, y, 1 / 4, 7 % 3, 2 ** 5, "a" + "b"]
`,
	"loop limits": `
n = 0
for i in range(100) with limit(4):
    n += 1
for i in range(3) with rate(1000/s), timeout(60):
    n += 10
n
`,
	"iteration limit": `
def spin(x):
    for i in range(3000):
        for j in [1]:
            n = i
    return x
try:
    spin(1)
catch error:
    emit("limit")
1
`,
	"recursion limit": `
def down(n):
    return down(n + 1)
try:
    down(0)
catch error:
    emit("too deep")
2
`,
	"stop in a function": `
def quit(n):
    for i in range(5):
        emit(i)
        if i == n:
            stop
quit(2)
emit("not reached")
`,
	"method that calls back": `
def f():
    local = 10
    def key(x, b = local):
        if x == 3:
            stop
        return svc.echo(b - x)
    xs = [1, 2]
    xs.sort(key)
    emit(xs)
    ys = [2, 3]
    ys.sort(key)
    emit("not reached")
f()
emit("nor this")
`,
	"services as values": `
a = svc
def same(b):
    return [a == svc, svc in [b], b.echo(1)]
same(a)
`,
	"stop in a callback": `
def quit(x):
    if x == 2:
        stop
    return x
emit(map([1, 2, 3], quit))
emit("after")
`,
	"methods and builtins as values": `
biggest = max
up = "abc".upper
call = svc.echo
xs = [1]
push = xs.append
for i in range(2):
    push(i)
[biggest(1, 5), up(), call(9), xs]
`,
	"changed builtin": `
def f():
    return len([1, 2])
len = x -> 42
[f(), len([1])]
`,
	"odd values": `
big = 9007199254740993
[big, 0.1 + 0.2, 1e300 * 1e300, "é\n\"", {}, [], "", {1, 2} == {2, 1}]
`,
}

func resumableScripts(t *testing.T) map[string]string {
	all := map[string]string{}
	for name, s := range scripts {
		all[name] = s
	}
	for _, name := range []string{"loop.slop", "hello.slop"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "examples", name))
		require.NoError(t, err)
		all[name] = string(data)
	}
	return all
}

func TestExecuteResumable_SameAsExecute(t *testing.T) {
	for name, script := range resumableScripts(t) {
		t.Run(name, func(t *testing.T) {
			var log []string
			rt := testRuntime(&log)
			v, err := rt.Execute(script)
			want := outcomeOf(rt, v, err, rt.Emitted(), log)

			var log2 []string
			rt2 := testRuntime(&log2)
			r, err := rt2.ExecuteResumable(context.Background(), script, ExecuteOptions{})
			require.NoError(t, err)
			require.NoError(t, r.CheckpointErr)
			assert.Equal(t, want, resultOutcome(rt2, r, log2))
		})
	}
}

// Stops each script before each of its steps, and goes on in a new runtime.
func TestResume_FromEveryStep(t *testing.T) {
	const evenly = 200 // so many of the steps of a long script
	for name, script := range resumableScripts(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var log []string
			rt := testRuntime(&log)
			ctx := afterSteps(1 << 30)
			r, err := rt.ExecuteResumable(ctx, script, ExecuteOptions{})
			require.NoError(t, err)
			want := resultOutcome(rt, r, log)
			steps := 1<<30 - int(ctx.left.Load())

			stops := 0
			for n := 0; n < steps; n += max(1, steps/evenly) {
				var log []string
				first, err := testRuntime(&log).ExecuteResumable(afterSteps(n), script, ExecuteOptions{})
				require.NoError(t, err)
				if first.Status == StatusCompleted || first.Checkpoint.Failure.Kind == FailureCall {
					continue // the run ended while a call failed, which is not made again
				}
				require.NoError(t, first.CheckpointErr, "step %d", n)
				require.Equal(t, FailureInterrupted, first.Checkpoint.Failure.Kind, "step %d", n)
				stops++

				rt := testRuntime(&log)
				second, err := rt.Resume(context.Background(), throughJSON(t, first.Checkpoint), ResumeOptions{})
				require.NoError(t, err, "step %d", n)
				require.Equal(t, want, resultOutcome(rt, second, log), "step %d, line %d", n, first.Checkpoint.Location.Line)
			}
			assert.Greater(t, stops, 3)
		})
	}
}

// Stops after every few steps, so that each checkpoint is of a restored script.
func TestResume_ManyTimes(t *testing.T) {
	for name, script := range resumableScripts(t) {
		if strings.Contains(name, "limit") && name != "loop limits" {
			continue // thousands of steps with a growing state
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var log []string
			rt := testRuntime(&log)
			v, err := rt.Execute(script)
			want := outcomeOf(rt, v, err, rt.Emitted(), log)

			log = nil
			rt = testRuntime(&log)
			r, err := rt.ExecuteResumable(afterSteps(3), script, ExecuteOptions{})
			require.NoError(t, err)
			for r.Status == StatusFailed && r.Checkpoint.Failure.Kind == FailureInterrupted {
				require.NoError(t, r.CheckpointErr)
				rt = testRuntime(&log)
				// 5 steps: a replay or a raised error asks the context as well.
				r, err = rt.Resume(afterSteps(5), throughJSON(t, r.Checkpoint), ResumeOptions{})
				require.NoError(t, err)
			}
			if r.Status == StatusFailed && r.Checkpoint.Failure.Kind == FailureCall && want.Err == "" {
				t.Skip("a failing call met the end of the context")
			}
			assert.Equal(t, want, resultOutcome(rt, r, log))
		})
	}
}

func run(t *testing.T, script string, log *[]string, breakpoints ...Breakpoint) *ExecutionResult {
	t.Helper()
	r, err := testRuntime(log).ExecuteResumable(context.Background(), script, ExecuteOptions{Breakpoints: breakpoints})
	require.NoError(t, err)
	require.NoError(t, r.CheckpointErr)
	return r
}

func resume(t *testing.T, r *ExecutionResult, log *[]string, opts ResumeOptions) *ExecutionResult {
	t.Helper()
	next, err := testRuntime(log).Resume(context.Background(), throughJSON(t, r.Checkpoint), opts)
	require.NoError(t, err)
	require.NoError(t, next.CheckpointErr)
	return next
}

const nested = `def work(rows):
    total = 0
    for row in rows:
        for v in row:
            total += v
    return total
result = work([[1, 2], [3]])
result * 2
`

func TestBreakpoint_EveryLineItBeginsOn(t *testing.T) {
	stops := map[int]int{1: 1, 2: 1, 3: 1, 4: 2, 5: 3, 6: 1, 7: 1, 8: 1}
	for line, want := range stops {
		var log []string
		r, got := run(t, nested, &log, Breakpoint{Line: line}), 0
		for r.Status == StatusPaused {
			assert.Equal(t, ReasonBreakpoint, r.Checkpoint.Reason)
			assert.Equal(t, line, r.Checkpoint.Location.Line)
			got++
			r = resume(t, r, &log, ResumeOptions{})
		}
		assert.Equal(t, want, got, "line %d", line)
		assert.Equal(t, "12", r.Result.String())
	}
}

func TestBreakpoint_ConditionSeesTheInnerScope(t *testing.T) {
	var log []string
	r := run(t, nested, &log, Breakpoint{Line: 5, Condition: "v == 3 and total == 3"})
	require.Equal(t, StatusPaused, r.Status)

	in, err := testRuntime(&log).Inspect(r.Checkpoint)
	require.NoError(t, err)
	require.Len(t, in.Stack, 2)
	assert.Equal(t, "work", in.Stack[0].Function)
	assert.Equal(t, []string{"row", "rows", "total", "v"}, in.Stack[0].Names())
	assert.Equal(t, "[3]", in.Stack[0].Variables["row"].String())
	assert.Equal(t, 7, in.Stack[1].Location.Line)
	assert.Equal(t, []string{"work"}, in.Stack[1].Names())

	r = resume(t, r, &log, ResumeOptions{Set: map[string]Value{"total": NewIntValue(100)}})
	assert.Equal(t, "206", r.Result.String())
}

func TestBreakpoint_Refused(t *testing.T) {
	var log []string
	for _, c := range []struct {
		b    Breakpoint
		want string
	}{
		{Breakpoint{Line: 99}, "no statement begins on line 99"},
		{Breakpoint{Line: 0}, "the next one begins on line 1"},
		{Breakpoint{Line: 2, Condition: "x ="}, "condition of the breakpoint at line 2"},
		{Breakpoint{Line: 2, Condition: "x = 1"}, "must be one expression"},
	} {
		_, err := testRuntime(&log).ExecuteResumable(context.Background(), nested, ExecuteOptions{Breakpoints: []Breakpoint{c.b}})
		assert.ErrorContains(t, err, c.want)
	}
}

func TestBreakpoint_BadConditionStopsOnce(t *testing.T) {
	var log []string
	r := run(t, nested, &log, Breakpoint{Line: 6, Condition: "missing > 1"})
	require.Equal(t, StatusFailed, r.Status)
	assert.Equal(t, FailureCondition, r.Checkpoint.Failure.Kind)
	assert.Equal(t, "12", resume(t, r, &log, ResumeOptions{}).Result.String())
}

func TestBreakpoints_CanBeReplaced(t *testing.T) {
	var log []string
	r := run(t, nested, &log, Breakpoint{Line: 5})
	r = resume(t, r, &log, ResumeOptions{Breakpoints: []Breakpoint{{Line: 8}}})
	assert.Equal(t, 8, r.Checkpoint.Location.Line)
	r = resume(t, r, &log, ResumeOptions{Breakpoints: []Breakpoint{}})
	assert.Equal(t, StatusCompleted, r.Status)
}

func TestPauseStatement_InsideLoopAndFunction(t *testing.T) {
	var log []string
	r := run(t, `
def f(xs):
    for x in xs:
        emit(x)
        pause "after " + str(x)
        emit(x * 10)
    return "done"
f([1, 2])
`, &log)
	assert.Equal(t, "after 1", r.Checkpoint.Message)
	r = resume(t, r, &log, ResumeOptions{})
	assert.Equal(t, "after 2", r.Checkpoint.Message)
	r = resume(t, r, &log, ResumeOptions{})
	assert.Equal(t, "done", r.Result.String())
	assert.Equal(t, "[1, 10, 2, 20]", NewListValue(r.Emitted).String())
}

const failing = `
def load(id):
    return svc.refuse(id, mode: "x")
out = []
for id in [1, 2]:
    out.append(load(id))
out
`

func TestFailedCall_AcceptResult(t *testing.T) {
	var log []string
	r := run(t, failing, &log)
	require.Equal(t, StatusFailed, r.Status)
	assert.Equal(t, FailureCall, r.Checkpoint.Failure.Kind)
	assert.Equal(t, 3, r.Checkpoint.Location.Line)

	_, err := testRuntime(&log).Resume(context.Background(), r.Checkpoint, ResumeOptions{})
	assert.ErrorContains(t, err, "retry_call")

	r = resume(t, r, &log, ResumeOptions{Mode: ResumeAcceptResult, Result: NewStringValue("A")})
	r = resume(t, r, &log, ResumeOptions{Mode: ResumeAcceptResult, Result: NewStringValue("B")})
	assert.Equal(t, "[A, B]", r.Result.String())
	assert.Len(t, log, 2, "a call whose result was given is not made again")
}

func TestFailedCall_PanicIsAnError(t *testing.T) {
	var log []string
	r := run(t, "try:\n    svc.crash()\ncatch error:\n    emit(\"caught\")\nsvc.crash()\n", &log)
	assert.Equal(t, FailureCall, r.Checkpoint.Failure.Kind)
	assert.Contains(t, r.Checkpoint.Failure.Message, "crashed")
}

func TestFailedCall_RetryAndChange(t *testing.T) {
	var log []string
	r := run(t, failing, &log)
	r = resume(t, r, &log, ResumeOptions{Mode: ResumeRetryCall})
	assert.Equal(t, StatusFailed, r.Status)
	assert.Len(t, log, 2, "made again once")

	in, err := testRuntime(&log).Inspect(r.Checkpoint)
	require.NoError(t, err)
	require.NotNil(t, in.Call)
	assert.Equal(t, "svc", in.Call.Service)
	assert.Equal(t, "refuse", in.Call.Method)
	assert.Equal(t, "x", in.Call.Kwargs["mode"].String())

	in.Call.Method = "echo"
	r = resume(t, r, &log, ResumeOptions{Mode: ResumeRetryCall, Call: in.Call})
	assert.Equal(t, []string{"refuse[1]1", "refuse[1]1", "echo[1]1", "refuse[2]1"}, log)
	assert.Equal(t, FailureCall, r.Checkpoint.Failure.Kind)
}

func TestFailedEvaluation_ContinueAfterSet(t *testing.T) {
	var log []string
	script := `
def f(n):
    x = 0
    for i in [1]:
        x = 10 / n
    return x
svc.ok(1)
f(0) + missing
`
	r := run(t, script, &log)
	assert.Equal(t, FailureEvaluation, r.Checkpoint.Failure.Kind)
	r = resume(t, r, &log, ResumeOptions{Set: map[string]Value{"n": NewIntValue(5)}})
	require.Equal(t, StatusFailed, r.Status)
	assert.Contains(t, r.Checkpoint.Failure.Message, "missing")
	accepted := resume(t, r, &log, ResumeOptions{Mode: ResumeAcceptResult, Result: NewIntValue(1)})
	r = resume(t, r, &log, ResumeOptions{Set: map[string]Value{"missing": NewIntValue(1)}})
	assert.Equal(t, r.Result.String(), accepted.Result.String())
	assert.Len(t, log, 1)
}

func TestResume_LimitsCountTheWholeScript(t *testing.T) {
	script := "n = 0\nfor i in range(10):\n    n += 1\nn\n"
	small := func() *Runtime { return NewRuntimeWithConfig(Config{MaxIterations: 6}) }
	r, err := small().ExecuteResumable(context.Background(), script, ExecuteOptions{Breakpoints: []Breakpoint{{Line: 3, Condition: "i == 3"}}})
	require.NoError(t, err)
	r, err = small().Resume(context.Background(), throughJSON(t, r.Checkpoint), ResumeOptions{})
	require.NoError(t, err)
	assert.Contains(t, r.Checkpoint.Failure.Message, "iteration limit")

	// A runtime that allows more goes on without losing a round.
	r, err = NewRuntime().Resume(context.Background(), throughJSON(t, r.Checkpoint), ResumeOptions{})
	require.NoError(t, err)
	assert.Equal(t, "10", r.Result.String())
}

func TestResume_TimeStoppedDoesNotCount(t *testing.T) {
	timed := func() *Runtime { return NewRuntimeWithConfig(Config{MaxDuration: 1}) }
	r, err := timed().ExecuteResumable(context.Background(),
		"n = 0\nfor i in range(3) with timeout(1):\n    n += 1\nn\n", ExecuteOptions{Breakpoints: []Breakpoint{{Line: 3, Condition: "i == 1"}}})
	require.NoError(t, err)
	time.Sleep(2100 * time.Millisecond)
	r, err = timed().Resume(context.Background(), r.Checkpoint, ResumeOptions{})
	require.NoError(t, err)
	require.Equal(t, StatusCompleted, r.Status)
	assert.Equal(t, "3", r.Result.String())
}

func TestExecuteResumable_CancelIsNotCaught(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rt := NewRuntime()
	rt.RegisterBuiltin("cancel", func([]Value, map[string]Value) (Value, error) { cancel(); return NewNullValue(), nil })
	r, err := rt.ExecuteResumable(ctx, "try:\n    cancel()\n    x = 1\ncatch error:\n    x = 2\nx\n", ExecuteOptions{})
	require.NoError(t, err)
	assert.Equal(t, FailureInterrupted, r.Checkpoint.Failure.Kind)
	assert.ErrorIs(t, r.Checkpoint.Failure.Err, context.Canceled)
}

// A builtin runs again when a script goes on inside it. If what it works on has
// changed, it could come to another result, so the script cannot be saved there.
func TestCheckpointErr_BuiltinWorksOnSomethingChanged(t *testing.T) {
	for name, script := range map[string]string{
		"argument": "xs = [3, 1, 2]\ndef f(x):\n    if x == 3:\n        xs[2] = 99\n        pause\n    return x\nsorted(xs, f)\n",
		"result":   "buf = []\ndef f(x):\n    buf.append(x)\n    if x == 2:\n        pause\n    return buf\nflat_map([1, 2], f)\n",
		"inside":   "xs = [[1], [2]]\ndef f(x):\n    xs[1].append(3)\n    pause\n    return x\nmap(xs, f)\n",
	} {
		var log []string
		r, err := testRuntime(&log).ExecuteResumable(context.Background(), script, ExecuteOptions{})
		require.NoError(t, err)
		assert.Equal(t, StatusPaused, r.Status, name)
		assert.ErrorContains(t, r.CheckpointErr, "works on", name)
		_, err = testRuntime(&log).Resume(context.Background(), r.Checkpoint, ResumeOptions{})
		assert.Error(t, err, name)
	}
}

func TestResume_FunctionReachedThroughABuiltin(t *testing.T) {
	var log []string
	r := run(t, "def f(x):\n    pause\n    return x + 1\nreduce([f], map, [1, 2])\n", &log)
	for i := 0; i < 2; i++ {
		require.Equal(t, StatusPaused, r.Status)
		r = resume(t, r, &log, ResumeOptions{})
	}
	assert.Equal(t, "[2, 3]", r.Result.String())
}

func TestFailedCall_ChangedMethodKeepsItsValue(t *testing.T) {
	var log []string
	r := run(t, "xs = [1, 2]\nxs.insert(9, 5)\nxs\n", &log)
	in, err := testRuntime(&log).Inspect(r.Checkpoint)
	require.NoError(t, err)
	in.Call.Args[0] = NewIntValue(0)
	r = resume(t, r, &log, ResumeOptions{Mode: ResumeRetryCall, Call: in.Call})
	assert.Equal(t, "[5, 1, 2]", r.Result.String())
}

func TestFailedCall_RefusedByALimitIsNotCounted(t *testing.T) {
	limited := func(n int64) *Runtime {
		rt := NewRuntimeWithConfig(Config{MaxAPICalls: n})
		rt.RegisterService("svc", recorder{log: new([]string)})
		return rt
	}
	r, err := limited(1).ExecuteResumable(context.Background(), "svc.a(1)\nsvc.b(2)\n", ExecuteOptions{})
	require.NoError(t, err)
	require.Equal(t, StatusFailed, r.Status)
	r, err = limited(2).Resume(context.Background(), throughJSON(t, r.Checkpoint), ResumeOptions{Mode: ResumeRetryCall})
	require.NoError(t, err)
	assert.Equal(t, StatusCompleted, r.Status)
}

func TestFailedEvaluation_MissingArgumentCanBeSet(t *testing.T) {
	var log []string
	r := run(t, "def f(a, b):\n    return a + b\nf(1)\n", &log)
	assert.Contains(t, r.Checkpoint.Failure.Message, "missing argument: b")
	r = resume(t, r, &log, ResumeOptions{Set: map[string]Value{"b": NewIntValue(2)}})
	assert.Equal(t, "3", r.Result.String())
}

func TestFailedEvaluation_IteratorIsNotReadTwice(t *testing.T) {
	var log []string
	r := run(t, "it = range(3)\nn = none\n[x for x in it] + n\n", &log)
	r = resume(t, r, &log, ResumeOptions{Mode: ResumeAcceptResult, Result: NewIntValue(7)})
	assert.Equal(t, "7", r.Result.String())
	r = run(t, "it = range(3)\nn = none\n[x for x in it] + n\n", &log)
	r = resume(t, r, &log, ResumeOptions{Set: map[string]Value{"n": NewListValue([]Value{NewIntValue(9)})}})
	assert.Equal(t, StatusFailed, r.Status, "the operands stay as they were")
}

func TestBreakpoint_StatementOverSeveralLines(t *testing.T) {
	var log []string
	r := run(t, "x = 1\nsvc.send(\n    1,\n    x)\n", &log, Breakpoint{Line: 2})
	assert.Equal(t, 2, r.Checkpoint.Location.Line)
	assert.Empty(t, log)
}

func TestExecuteResumable_ModulesAreRefusedBeforeAnythingRuns(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "modules.slop"))
	require.NoError(t, err)
	rt := NewRuntime()
	_, err = rt.ExecuteResumable(context.Background(), string(data), ExecuteOptions{})
	assert.ErrorIs(t, err, ErrModulesNotResumable)
	assert.Empty(t, rt.Emitted())
}

type hostValue struct{ NullValue }

func (hostValue) Type() string { return "host" }

func TestCheckpointErr_ValueOfTheHost(t *testing.T) {
	rt := NewRuntime()
	rt.RegisterBuiltin("handle", func([]Value, map[string]Value) (Value, error) { return &hostValue{}, nil })
	r, err := rt.ExecuteResumable(context.Background(), "h = handle()\nnothing\n", ExecuteOptions{})
	require.NoError(t, err)
	assert.Contains(t, r.Checkpoint.Failure.Message, "nothing", "the error of the script is still told")
	assert.ErrorContains(t, r.CheckpointErr, "type host cannot be saved")
}

func TestUnmarshalCheckpoint_Refused(t *testing.T) {
	var log []string
	good, err := MarshalCheckpoint(run(t, nested, &log, Breakpoint{Line: 5}).Checkpoint)
	require.NoError(t, err)
	edit := func(from, to string) string { return strings.Replace(string(good), from, to, 1) }
	for name, c := range map[string]struct{ data, want string }{
		"old format":     {`{"version":"1.0"}`, `format "1.0"`},
		"not JSON":       {"x", "not JSON"},
		"trailing data":  {string(good) + "{}", "not JSON"},
		"unknown field":  {edit(`"reason"`, `"more":1,"reason"`), "form of a checkpoint"},
		"changed script": {edit("total = 0", "total = 1"), "script was changed"},
	} {
		_, err := UnmarshalCheckpoint([]byte(c.data))
		var invalid *InvalidCheckpointError
		assert.ErrorAs(t, err, &invalid, name)
		assert.ErrorContains(t, err, c.want, name)
	}
}

// Changes each number and text of a snapshot in turn. None may crash the host or
// run on without end.
func TestResume_DamagedSnapshot(t *testing.T) {
	var log []string
	script := "xs = [2, 1]\ndef f(x):\n    for i in [x] with limit(3):\n        try:\n            y = {a: x}\n            pause\n        catch e:\n            y = 1\n    return x\nxs.sort(f)\nmap(xs, f)\n"
	good, err := json.Marshal(run(t, script, &log).Checkpoint.Snapshot)
	require.NoError(t, err)
	var tree any
	require.NoError(t, json.Unmarshal(good, &tree))

	tried := 0
	try := func() {
		tried++
		data, err := json.Marshal(tree)
		require.NoError(t, err)
		c := run(t, script, &log).Checkpoint
		c.Snapshot = nil
		if json.Unmarshal(data, &c.Snapshot) != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = testRuntime(&log).Resume(ctx, c, ResumeOptions{})
		assert.NoError(t, ctx.Err(), "%s", data)
	}
	var visit func(node any, set func(any))
	visit = func(node any, set func(any)) {
		switch v := node.(type) {
		case map[string]any:
			for k, child := range v {
				visit(child, func(x any) { v[k] = x })
			}
		case []any:
			for i, child := range v {
				visit(child, func(x any) { v[i] = x })
			}
			if len(v) > 0 {
				set(v[1:])
				try()
				set(v)
			}
		case float64:
			for _, x := range []any{-1, 0, v + 1, 1 << 40} {
				set(x)
				try()
			}
			set(v)
		case string:
			for _, x := range []any{"", "ref", "none", "99"} {
				set(x)
				try()
			}
			set(v)
		}
	}
	visit(tree, func(any) {})
	assert.Greater(t, tried, 300)
}

func BenchmarkExecute(b *testing.B) {
	const script = "def f(x):\n    return x * 2 + 1\nn = 0\nfor i in range(1000):\n    n += f(i)\nn\n"
	b.Run("Execute", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := NewRuntime().Execute(script); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ExecuteResumable", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := NewRuntime().ExecuteResumable(context.Background(), script, ExecuteOptions{}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestInspect_LineOfEachCaller(t *testing.T) {
	var log []string
	r := run(t, "def f(x):\n    pause\n    return x\ndef g(x):\n    f(x)\n    return x\ng(1)\n", &log)
	in, err := testRuntime(&log).Inspect(r.Checkpoint)
	require.NoError(t, err)
	var at []string
	for _, frame := range in.Stack {
		at = append(at, fmt.Sprint(frame.Function, ":", frame.Location.Line))
	}
	assert.Equal(t, []string{"f:2", "g:5", ":7"}, at)
}

// A builtin that loads a value, lets a function change it and saves the result.
func TestResume_InsideAnUpdateOfAStoredValue(t *testing.T) {
	stored := map[string]any{"n": int64(1), "list": []any{"a"}}
	runtime := func() *Runtime {
		rt := NewRuntime()
		b, _ := rt.Context().Globals.Get("map")
		call := b.(*evaluator.BuiltinValue).Fn
		rt.RegisterBuiltin("update", func(args []Value, _ map[string]Value) (Value, error) {
			r, err := call([]Value{NewListValue([]Value{GoToValue(stored)}), args[0]}, nil)
			if err != nil {
				return nil, err
			}
			stored = ValueToGo(r.(*ListValue).Elements[0]).(map[string]any)
			return NewNullValue(), nil
		})
		return rt
	}
	const script = "def f(m):\n    m[\"n\"] = m[\"n\"] + 1\n    m[\"list\"].append(\"b\")\n    pause\n    m[\"n\"] = m[\"n\"] * 10\n    return m\nupdate(f)\n"
	r, err := runtime().ExecuteResumable(context.Background(), script, ExecuteOptions{})
	require.NoError(t, err)
	require.NoError(t, r.CheckpointErr)
	require.Equal(t, int64(1), stored["n"], "nothing is saved yet")
	checkpoint := throughJSON(t, r.Checkpoint)

	stored["n"] = int64(5)
	r, err = runtime().Resume(context.Background(), checkpoint, ResumeOptions{})
	require.NoError(t, err)
	require.Equal(t, StatusFailed, r.Status, "the function has seen another value")
	assert.Contains(t, r.Checkpoint.Failure.Message, "same calls")

	stored["n"] = int64(1)
	r, err = runtime().Resume(context.Background(), checkpoint, ResumeOptions{})
	require.NoError(t, err)
	require.Equal(t, StatusCompleted, r.Status)
	assert.Equal(t, map[string]any{"n": int64(20), "list": []any{"a", "b"}}, stored)
}
