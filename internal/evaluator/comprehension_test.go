package evaluator

import (
	"testing"

	"github.com/standardbeagle/slop/internal/lexer"
	"github.com/standardbeagle/slop/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComprehensions(t *testing.T) {
	tests := map[string]struct{ script, want string }{
		"list":               {`[x * 2 for x in [1, 2, 3]]`, `[2, 4, 6]`},
		"list with a filter": {`[x for x in [1, -2, 3] if x > 0]`, `[1, 3]`},
		"list over a range":  {`[x for x in range(3)]`, `[0, 1, 2]`},
		"list with an index": {`[i for i, x in [7, 8, 9] if x != 8]`, `[0, 2]`},
		"nothing left":       {`[x for x in [1] if x > 1]`, `[]`},
		"nested list":        {`[[x * y for y in [1, 2]] for x in [1, 3]]`, `[[1, 2], [3, 6]]`},
		"ternary element":    {`[1 if x > 5 else 0 for x in [4, 6]]`, `[0, 1]`},
		"piped iterable":     {`[x for x in [3, 1, 2] | reversed_copy if x > 1]`, `[2, 3]`},
		"inside a call":      {`reversed_copy([x for x in [7, 8, 9]])`, `[9, 8, 7]`},
		"map":                {`{k: v * 2 for k, v in [["b", 1], ["a", 2]]}`, `{b: 2, a: 4}`},
		"map with a filter":  {`{k: v for k, v in [["a", 1], ["b", 2]] if v > 1}`, `{b: 2}`},
		"map, one variable":  {`{u["id"]: u["n"] for u in [{id: "x", n: 5}]}`, `{x: 5}`},
		"plain list":         {`[1, 2]`, `[1, 2]`},
		"empty list":         {`[]`, `[]`},
	}
	const helpers = `def reversed_copy(list):
    return [list[2], list[1], list[0]]
`
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, testEval(t, helpers+tt.script).String())
		})
	}
}

func TestAComprehensionKeepsItsVariablesToItself(t *testing.T) {
	assert.Equal(t, "[9, [1, 2]]", testEval(t, "x = 9\ny = [x for x in [1, 2]]\n[x, y]").String())
}

// TestAFunctionMadeInAComprehensionKeepsItsRound is the rule for loops have.
func TestAFunctionMadeInAComprehensionKeepsItsRound(t *testing.T) {
	assert.Equal(t, "[1, 2]", testEval(t, "fs = [() -> x for x in [1, 2]]\n[f() for f in fs]").String())
}

// TestAMapComprehensionRefusesWhatIsNoPair: a short item kept the values of the
// round before, and any other item stood for both the key and the value.
func TestAMapComprehensionRefusesWhatIsNoPair(t *testing.T) {
	for name, items := range map[string]string{
		"too short": `[["a", 1], ["b"]]`,
		"too long":  `[["a", 1, 2]]`,
		"no list":   `[1]`,
		"a map":     `{a: 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := evalWithLimits(t, "{k: v for k, v in "+items+"}", &ExecutionLimits{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "need a list of pairs")
		})
	}
}

func TestLimitsHoldInAWrittenComprehension(t *testing.T) {
	for _, script := range []string{"[x for x in [1, 2, 3]]", "{x: x for x in [1, 2, 3]}", "[[y for y in [1, 2]] for x in [1, 2]]"} {
		_, err := evalWithLimits(t, script, &ExecutionLimits{MaxIterations: 2})
		require.Error(t, err, script)
		assert.Contains(t, err.Error(), "iteration limit exceeded")
	}
}

func TestBrokenComprehensionsAreParseErrors(t *testing.T) {
	for _, script := range []string{"[x for]", "[x for x]", "[x for x in]", "[x for x in [1] if]", "[x, y for x in [1]]", "[x for x in [1]", "{x for x in [1]}", "[x for 1 in [1]]"} {
		p := parser.New(lexer.New(script))
		p.ParseProgram()
		assert.NotEmpty(t, p.Errors(), script)
	}
}
