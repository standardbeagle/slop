package evaluator

import (
	"testing"

	"github.com/standardbeagle/slop/internal/lexer"
	"github.com/standardbeagle/slop/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBracketsSpanLines(t *testing.T) {
	const helpers = `def pair(a, b):
    return [a, b]
`
	tests := map[string]struct{ script, want string }{
		"list, one item per line":      {"[\n    1,\n    2\n]", "[1, 2]"},
		"comma after the last item":    {"[\n    1,\n    2,\n]", "[1, 2]"},
		"list, aligned":                {"[1,\n 2]", "[1, 2]"},
		"comments and blank lines":     {"[ # first\n    1, # one\n\n    # two\n  2\n]", "[1, 2]"},
		"empty over two lines":         {"[\n]", "[]"},
		"map":                          {"{\n    a: 1,\n    b: 2,\n}", "{a: 1, b: 2}"},
		"map in a list in a map":       {"{\n  a: [\n    {b: 1},\n      {\n  c: 2}\n  ]\n}", "{a: [{b: 1}, {c: 2}]}"},
		"list comprehension":           {"[\n    x * 2\n    for x in [1, 2, 3]\n    if x > 1\n]", "[4, 6]"},
		"map comprehension":            {"{\n    k: v\n    for k, v in [[\"a\", 1]]\n}", "{a: 1}"},
		"parentheses":                  {"(1\n    + 2\n  + 3)", "6"},
		"index":                        {"[7, 8][\n    1\n]", "8"},
		"call closed on an indent":     {"pair(\n    1,\n    2\n    )", "[1, 2]"},
		"comma after the last one":     {"pair(\n    1,\n    b: 2,\n)", "[1, 2]"},
		"what follows is not indented": {"x = [\n        1\n    ]\ny = [\n2\n]\npair(x, y)", "[[1], [2]]"},
		"inside a block": {
			"def f():\n    x = [\n1,\n            2\n  ]\n    if x[0] == 1:\n        x = {\n            a: x\n        }\n    return x\nf()",
			"{a: [1, 2]}",
		},
		"head of a block":              {"n = 0\nfor x in [\n    1,\n    2\n]:\n    n += x\nn", "3"},
		"match in a list":              {"[\n    match 2:\n        1 -> \"a\"\n        _ -> \"b\"\n    ,\n    3\n]", "[b, 3]"},
		"match closed at once":         {"y = pair(0, match 1:\n    1 -> \"a\"\n    _ -> \"b\")\ny", "[0, a]"},
		"match in a match":             {"[match 1:\n    1 -> match 2:\n        2 -> \"in\"\n    _ -> \"b\"\n]", "[in]"},
		"lines in an arm":              {"[match 1:\n    1 -> [\n  5,\n  6\n]\n    _ -> 0\n]", "[[5, 6]]"},
		"comma after the last arm":     {"[\n    match 1:\n        1 -> \"a\",\n    2\n]", "[a, 2]"},
		"comma after a match argument": {"pair(\n    match 1:\n        1 -> \"a\",\n    b: 2,\n)", "[a, 2]"},
		"comma ends both matches":      {"[match 1:\n    1 -> match 2:\n        2 -> \"in\",\n    3\n]", "[in, 3]"},
		"comma deeper than the arms":   {"[match 1:\n    1 -> \"a\"\n        ,\n    2\n]", "[a, 2]"},
		"bracket deeper than the arms": {"pair(0, match 1:\n    1 -> \"a\"\n        )", "[0, a]"},
		"commas inside an arm":         {"[match 1:\n    1 -> pair(1, 2),\n]", "[[1, 2]]"},
		"arms as deep as the subject":  {"x = [\n    match (\n        1\n        ):\n        1 -> \"a\"\n        _ -> \"b\"\n]\nx", "[a]"},
		"match on several lines":       {"[match pair(\n    1,\n    2\n):\n    [1, 2] -> \"yes\"\n    _ -> \"no\"\n]", "[yes]"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, testEval(t, helpers+tt.script).String())
		})
	}
}

func TestAnOpenBracketIsAParseError(t *testing.T) {
	for _, script := range []string{
		"x = [1,\n    2\ny = 3", "x = {\n    a: 1\n", "[\n", "[,]", "[1,,2]", "{,}", "{a: 1,,}",
		"[match 1:\n    1 -> 2", "[match 1:\n]", "[match 1:\n    1 -> 2,\n    2 -> 3\n]", "[1\n2]", "f(1\n2)", "]", ")\nx = 1",
	} {
		p := parser.New(lexer.New(script))
		p.ParseProgram()
		assert.NotEmpty(t, p.Errors(), script)
	}
}

func TestAnErrorAfterALongListNamesItsLine(t *testing.T) {
	p := parser.New(lexer.New("x = [\n    1,\n    # two\n    2\n]\ny = *"))
	p.ParseProgram()
	require.NotEmpty(t, p.Errors())
	assert.Equal(t, 6, p.Errors()[0].Token.Line)
}
