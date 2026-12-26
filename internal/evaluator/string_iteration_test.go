package evaluator

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestForGoesThroughATextByItsCharacters uses letters of more than one byte:
// each is one round, and no round has an empty value.
func TestForGoesThroughATextByItsCharacters(t *testing.T) {
	result := testEval(t, `out = []
for c in "aé√b":
    out += [c]
out`)
	assert.Equal(t, `[a, é, √, b]`, result.String())
}
