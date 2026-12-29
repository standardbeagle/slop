package slop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/standardbeagle/slop/internal/ast"
	"github.com/standardbeagle/slop/internal/evaluator"
)

// CheckpointFormat is the version of the checkpoints ExecuteResumable makes. The
// files of ExecuteWithCheckpoints have a format of their own.
const CheckpointFormat = "2.0"

// ErrModulesNotResumable is returned by ExecuteResumable for a script with
// ===SOURCE and similar sections.
var ErrModulesNotResumable = evaluator.ErrModules

// Breakpoint stops a script before the first statement that begins on Line, each
// time it gets there. With a Condition, an expression that sees the variables of
// that place, it stops only when that is true.
type Breakpoint struct {
	Line      int    `json:"line"`
	Condition string `json:"condition,omitempty"`
}

// ExecuteOptions configures ExecuteResumable.
type ExecuteOptions struct {
	Breakpoints []Breakpoint
}

// ExecutionStatus says how a resumable run ended.
type ExecutionStatus string

const (
	StatusCompleted ExecutionStatus = "completed"
	StatusPaused    ExecutionStatus = "paused" // at a breakpoint or a pause statement
	StatusFailed    ExecutionStatus = "failed" // with an error the script did not catch
)

// StopReason says why a run stopped before the end of the script.
type StopReason = evaluator.StopReason

const (
	ReasonBreakpoint = evaluator.StopBreakpoint
	ReasonPause      = evaluator.StopPause
	ReasonError      = evaluator.StopError
)

// FailureKind says what failed. It decides which ResumeMode is possible.
type FailureKind = evaluator.FailureKind

const (
	// FailureCall is the call of a service or builtin. It may have had effects
	// before it failed, so it is never made again unasked.
	FailureCall = evaluator.FailedCall
	// FailureEvaluation is any other error in the script.
	FailureEvaluation = evaluator.FailedEvaluation
	// FailureCondition is an error in the condition of a breakpoint.
	FailureCondition = evaluator.FailedCondition
	// FailureInterrupted means that the context of the run ended.
	FailureInterrupted = evaluator.FailedInterrupted
)

// Failure describes the error a run stopped with.
type Failure struct {
	Kind    FailureKind `json:"kind"`
	Message string      `json:"message"`
	Err     error       `json:"-"` // nil in a checkpoint that was read
}

// Location is a place in a script. Lines and columns count from 1.
type Location struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// Checkpoint is a stopped script. It holds everything needed to go on in another
// process: MarshalCheckpoint makes JSON of it. That JSON holds the values of all
// variables, so keep it as safe as the data the script works with.
type Checkpoint struct {
	Version     string       `json:"version"`
	Script      string       `json:"script"`
	ScriptHash  string       `json:"script_hash"`
	Reason      StopReason   `json:"reason"`
	Message     string       `json:"message,omitempty"` // of the pause statement
	Failure     *Failure     `json:"failure,omitempty"`
	Location    Location     `json:"location"`
	Breakpoints []Breakpoint `json:"breakpoints,omitempty"`

	Snapshot *evaluator.MachineSnapshot `json:"snapshot"`
}

// ExecutionResult is how a resumable run ended.
type ExecutionResult struct {
	Status     ExecutionStatus
	Result     Value       // when completed
	Emitted    []Value     // all that the script has emitted, also before a resume
	Checkpoint *Checkpoint // when paused or failed

	// CheckpointErr is set when the script stopped and cannot be resumed, for
	// example because a variable holds a value of a type of the host.
	CheckpointErr error
}

// ResumeMode says how to go on.
type ResumeMode string

const (
	// ResumeContinue goes on where the script stopped. After an error it runs what
	// failed again, which helps when Set or a higher limit removed the cause. It
	// is refused after a failed call: say ResumeRetryCall or ResumeAcceptResult.
	ResumeContinue ResumeMode = "continue"
	// ResumeAcceptResult goes on as if what failed had given ResumeOptions.Result.
	ResumeAcceptResult ResumeMode = "accept_result"
	// ResumeRetryCall makes the failed call again, or ResumeOptions.Call instead.
	ResumeRetryCall ResumeMode = "retry_call"
)

// ServiceCall is a call to a service or, with an empty Service, to a builtin.
type ServiceCall = evaluator.MachineCall

// ResumeOptions configures Resume.
type ResumeOptions struct {
	Mode   ResumeMode // ResumeContinue if empty
	Result Value      // for ResumeAcceptResult
	Call   *ServiceCall

	// Set changes variables, as the innermost running function sees them, or adds
	// new ones there.
	Set map[string]Value

	// Breakpoints replaces those of the checkpoint, unless it is nil.
	Breakpoints []Breakpoint
}

// ExecuteResumable runs a script that can stop anywhere, also inside loops and
// functions, and go on later with Resume. It stops at breakpoints, at pause
// statements, at errors the script does not catch and when ctx ends. A script
// that never stops has the same result as with Execute.
//
// The error is about running the script at all, such as a syntax error. An error
// in the script is a result with StatusFailed.
func (r *Runtime) ExecuteResumable(ctx context.Context, source string, opts ExecuteOptions) (*ExecutionResult, error) {
	program, err := r.Parse(source)
	if err != nil {
		return nil, err
	}
	m, err := evaluator.NewMachine(r.evaluator, program)
	if err != nil {
		return nil, err
	}
	if err := r.setBreakpoints(m, opts.Breakpoints); err != nil {
		return nil, err
	}
	return runMachine(ctx, m, source, opts.Breakpoints), nil
}

// Resume goes on with a stopped script. The runtime must be a new one, with the
// services and builtins the script uses; its limits hold for the whole script,
// what was used before the stop included. The checkpoint stays as it is.
func (r *Runtime) Resume(ctx context.Context, checkpoint *Checkpoint, opts ResumeOptions) (*ExecutionResult, error) {
	restored, err := r.restore(checkpoint)
	if err != nil {
		return nil, err
	}
	if err := checkResume(checkpoint, opts); err != nil {
		return nil, err
	}
	breakpoints := checkpoint.Breakpoints
	if opts.Breakpoints != nil {
		breakpoints = opts.Breakpoints
	}
	if err := r.setBreakpoints(restored.Machine, breakpoints); err != nil {
		return nil, err
	}
	if opts.Call != nil {
		if err := restored.ReplaceCall(*opts.Call); err != nil {
			return nil, err
		}
	}

	m := restored.Install(r.evaluator)
	for name, v := range opts.Set {
		m.SetVariable(name, v)
	}
	switch {
	case opts.Mode == ResumeAcceptResult:
		m.AcceptResult(opts.Result)
	case checkpoint.Failure != nil && checkpoint.Failure.Kind == FailureEvaluation:
		m.Restart() // after any other stop, work done so far must not be done again
	}
	return runMachine(ctx, m, checkpoint.Script, breakpoints), nil
}

func checkResume(c *Checkpoint, opts ResumeOptions) error {
	var kind FailureKind
	if c.Failure != nil {
		kind = c.Failure.Kind
	}
	switch opts.Mode {
	case ResumeContinue, "":
		if kind == FailureCall {
			return fmt.Errorf("the script stopped at a call that failed (%s): resume with mode %q to make it again or %q to go on without it",
				c.Failure.Message, ResumeRetryCall, ResumeAcceptResult)
		}
	case ResumeRetryCall:
		if kind != FailureCall {
			return fmt.Errorf("mode %q needs a script that stopped at a failed call", ResumeRetryCall)
		}
	case ResumeAcceptResult:
		if kind != FailureCall && kind != FailureEvaluation {
			return fmt.Errorf("mode %q needs a script that stopped at an error", ResumeAcceptResult)
		}
		if opts.Result == nil {
			return fmt.Errorf("mode %q needs a result", ResumeAcceptResult)
		}
	default:
		return fmt.Errorf("unknown resume mode %q", opts.Mode)
	}
	if opts.Result != nil && opts.Mode != ResumeAcceptResult {
		return fmt.Errorf("a result needs mode %q", ResumeAcceptResult)
	}
	if opts.Call != nil && opts.Mode != ResumeRetryCall {
		return fmt.Errorf("a changed call needs mode %q", ResumeRetryCall)
	}
	for name, v := range opts.Set {
		if v == nil {
			return fmt.Errorf("no value for the variable %s", name)
		}
	}
	return nil
}

func (r *Runtime) setBreakpoints(m *evaluator.Machine, breakpoints []Breakpoint) error {
	parsed := make([]evaluator.Breakpoint, len(breakpoints))
	for i, b := range breakpoints {
		parsed[i].Line = b.Line
		if strings.TrimSpace(b.Condition) == "" {
			continue
		}
		program, err := r.Parse(b.Condition)
		if err != nil {
			return fmt.Errorf("condition of the breakpoint at line %d: %w", b.Line, err)
		}
		var statement *ast.ExpressionStatement
		if len(program.Statements) == 1 && len(program.Modules) == 0 {
			statement, _ = program.Statements[0].(*ast.ExpressionStatement)
		}
		if statement == nil {
			return fmt.Errorf("the condition of the breakpoint at line %d must be one expression", b.Line)
		}
		parsed[i].Condition = statement.Expression
	}
	return m.SetBreakpoints(parsed)
}

func runMachine(ctx context.Context, m *evaluator.Machine, source string, breakpoints []Breakpoint) *ExecutionResult {
	value, stop := m.Run(ctx)
	result := &ExecutionResult{Status: StatusCompleted, Result: value, Emitted: m.Emitted()}
	if stop == nil {
		return result
	}
	result.Status = StatusPaused
	c := &Checkpoint{
		Version:     CheckpointFormat,
		Script:      source,
		ScriptHash:  evaluator.HashScript(source),
		Reason:      stop.Reason,
		Message:     stop.Message,
		Breakpoints: breakpoints,
	}
	if stop.Reason == ReasonError {
		result.Status = StatusFailed
		c.Failure = &Failure{Kind: stop.Kind, Message: stop.Err.Error(), Err: stop.Err}
	}
	if stack := m.Stack(); len(stack) > 0 {
		c.Location = Location{Line: stack[0].Position.Line, Column: stack[0].Position.Column}
	}
	c.Snapshot, result.CheckpointErr = m.Snapshot()
	result.Checkpoint = c
	return result
}

func (r *Runtime) restore(c *Checkpoint) (*evaluator.Restored, error) {
	if err := ValidateCheckpoint(c); err != nil {
		return nil, err
	}
	program, err := r.Parse(c.Script)
	if err != nil {
		return nil, &InvalidCheckpointError{Problem: "its script does not parse", Err: err}
	}
	restored, err := evaluator.RestoreMachine(r.evaluator, program, c.Snapshot)
	if err != nil {
		return nil, &InvalidCheckpointError{Problem: "it cannot be restored here", Err: err}
	}
	return restored, nil
}

// StackFrame is a running function of a stopped script.
type StackFrame struct {
	Function  string // empty for the top level
	Location  Location
	Variables map[string]Value
}

// Inspection shows a stopped script.
type Inspection struct {
	Stack   []StackFrame // the innermost function first
	Call    *ServiceCall // the call that failed, if one did
	Emitted []Value
}

// Inspect shows where a script stopped and its variables. It needs the services
// and builtins of the script, as Resume does, but runs and changes nothing.
func (r *Runtime) Inspect(checkpoint *Checkpoint) (*Inspection, error) {
	restored, err := r.restore(checkpoint)
	if err != nil {
		return nil, err
	}
	inspection := &Inspection{Emitted: restored.Emitted()}
	for _, f := range restored.Stack() {
		inspection.Stack = append(inspection.Stack, StackFrame{
			Function: f.Function, Location: Location{Line: f.Position.Line, Column: f.Position.Column}, Variables: f.Variables,
		})
	}
	if checkpoint.Failure != nil && checkpoint.Failure.Kind == FailureCall {
		inspection.Call = restored.FailingCall()
	}
	return inspection, nil
}

// Names lists the variables of a frame in order.
func (f StackFrame) Names() []string {
	names := make([]string, 0, len(f.Variables))
	for name := range f.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// InvalidCheckpointError is returned for a checkpoint that cannot be resumed.
type InvalidCheckpointError struct {
	Problem string
	Err     error
}

func (e *InvalidCheckpointError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("invalid checkpoint: %s: %v", e.Problem, e.Err)
	}
	return "invalid checkpoint: " + e.Problem
}

func (e *InvalidCheckpointError) Unwrap() error { return e.Err }

// ValidateCheckpoint checks what can be checked without a runtime.
func ValidateCheckpoint(c *Checkpoint) error {
	switch {
	case c == nil:
		return &InvalidCheckpointError{Problem: "there is none"}
	case c.Version != CheckpointFormat:
		return &InvalidCheckpointError{Problem: fmt.Sprintf("it has format %q, this version reads %q", c.Version, CheckpointFormat)}
	case c.ScriptHash != evaluator.HashScript(c.Script):
		return &InvalidCheckpointError{Problem: "its script was changed; the saved position fits only the script it was made with"}
	case c.Snapshot == nil:
		return &InvalidCheckpointError{Problem: "it has no snapshot"}
	case c.Reason != ReasonBreakpoint && c.Reason != ReasonPause && c.Reason != ReasonError:
		return &InvalidCheckpointError{Problem: fmt.Sprintf("unknown reason %q", c.Reason)}
	case (c.Reason == ReasonError) != (c.Failure != nil):
		return &InvalidCheckpointError{Problem: "its reason and its failure do not match"}
	}
	return nil
}

// MarshalCheckpoint makes JSON of a checkpoint.
func MarshalCheckpoint(c *Checkpoint) ([]byte, error) {
	if err := ValidateCheckpoint(c); err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

// UnmarshalCheckpoint reads what MarshalCheckpoint made.
func UnmarshalCheckpoint(data []byte) (*Checkpoint, error) {
	var head struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, &InvalidCheckpointError{Problem: "it is not JSON of a checkpoint", Err: err}
	}
	if head.Version != CheckpointFormat {
		return nil, ValidateCheckpoint(&Checkpoint{Version: head.Version})
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	c := &Checkpoint{}
	if err := decoder.Decode(c); err != nil {
		return nil, &InvalidCheckpointError{Problem: "it does not have the form of a checkpoint", Err: err}
	}
	return c, ValidateCheckpoint(c)
}
