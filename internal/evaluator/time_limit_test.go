package evaluator

import (
	"testing"
	"time"

	"github.com/standardbeagle/slop/internal/ast"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTimeLimitHoldsWithoutALoop runs small scripts whose time is already up.
// None of them has a for loop or a service call; each must be stopped at its
// first call or round.
func TestTimeLimitHoldsWithoutALoop(t *testing.T) {
	scripts := map[string]string{
		"function that calls itself twice": `def twice(n):
    if n == 0:
        return 1
    return twice(n - 1) + twice(n - 1)
twice(3)`,
		"lambda": "f = n -> n + 1\nf(1)",
		"module body": `===SOURCE: work===
id: "lib/work@v1"
---
total = 0
for x in [1, 2, 3]:
    total += x
===MAIN===
1`,
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			_, err := evalWithLimits(t, script, &ExecutionLimits{MaxDuration: 60})
			require.NoError(t, err, "within its time the script must run")

			_, err = evalWithLimits(t, script, &ExecutionLimits{
				MaxDuration: 60,
				StartTime:   time.Now().Unix() - 120,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "duration limit exceeded")
		})
	}
}

// TestTimeLimitHoldsInAComprehension builds the node itself: the parser has no
// syntax for comprehensions yet, the evaluator already runs them.
func TestTimeLimitHoldsInAComprehension(t *testing.T) {
	x := &ast.Identifier{Value: "x"}
	node := &ast.ListComprehension{
		Element:  x,
		Variable: x,
		Iterable: &ast.ListLiteral{Elements: []ast.Expression{&ast.IntegerLiteral{Value: 1}}},
	}

	_, err := NewWithContext(NewContextWithLimits(&ExecutionLimits{MaxDuration: 60})).Eval(node)
	require.NoError(t, err, "within its time the comprehension must run")

	_, err = NewWithContext(NewContextWithLimits(&ExecutionLimits{
		MaxDuration: 60,
		StartTime:   time.Now().Unix() - 120,
	})).Eval(node)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duration limit exceeded")
}

// TestIterationLimitCoversModuleBodies proves that a module body is counted
// against the limits of the script it belongs to.
func TestIterationLimitCoversModuleBodies(t *testing.T) {
	_, err := evalWithLimits(t, `===SOURCE: work===
id: "lib/work@v1"
---
for x in [1, 2, 3]:
    x
===MAIN===
1`, &ExecutionLimits{MaxIterations: 2})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "iteration limit exceeded")
}
