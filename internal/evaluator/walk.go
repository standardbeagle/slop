package evaluator

import (
	"fmt"
	"strings"
)

// MaxValueDepth bounds the nesting of values that are printed or converted. It
// is the nesting encoding/json accepts when it reads.
const MaxValueDepth = 10000

// Walk keeps track of the lists and maps a recursive function is inside of. Such
// a function calls Enter before it goes into one and Leave after it. The zero
// value is ready to use.
type Walk struct {
	open map[Value]bool
}

// Enter fails if v is being walked already or is nested too deeply. Leave must
// be called only after an Enter that succeeded.
func (w *Walk) Enter(v Value) error {
	if w.open[v] {
		return fmt.Errorf("%s contains itself", v.Type())
	}
	if len(w.open) >= MaxValueDepth {
		return fmt.Errorf("value is nested more than %d levels deep", MaxValueDepth)
	}
	if w.open == nil {
		w.open = make(map[Value]bool)
	}
	w.open[v] = true
	return nil
}

// Leave is the inverse of Enter.
func (w *Walk) Leave(v Value) {
	delete(w.open, v)
}

// valueString is the text form of v. A list or map that Walk refuses is shown
// as [...] or {...}.
func valueString(v Value) string {
	var b strings.Builder
	writeValue(&b, v, &Walk{})
	return b.String()
}

func writeValue(b *strings.Builder, v Value, walk *Walk) {
	switch v := v.(type) {
	case *ListValue:
		if walk.Enter(v) != nil {
			b.WriteString("[...]")
			return
		}
		defer walk.Leave(v)
		b.WriteString("[")
		for i, e := range v.Elements {
			if i > 0 {
				b.WriteString(", ")
			}
			writeValue(b, e, walk)
		}
		b.WriteString("]")
	case *MapValue:
		if walk.Enter(v) != nil {
			b.WriteString("{...}")
			return
		}
		defer walk.Leave(v)
		b.WriteString("{")
		for i, k := range v.Keys() {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(k)
			b.WriteString(": ")
			writeValue(b, v.Pairs[k], walk)
		}
		b.WriteString("}")
	default:
		b.WriteString(v.String())
	}
}
