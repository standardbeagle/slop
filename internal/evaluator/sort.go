package evaluator

import (
	"fmt"
	"sort"
)

// SortValues returns a sorted copy of list, for sorted() and list.sort(). args
// and kwargs are the call's own, without the list: a key function, as the only
// argument or as key:, and reverse:. call runs the key function, once per item.
// Items with equal keys keep their order, with reverse: too.
func SortValues(name string, list, args []Value, kwargs map[string]Value, call func(fn Value, args []Value) (Value, error)) ([]Value, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("%s() takes one key function, got %d arguments", name, len(args))
	}
	keyFn := kwargs["key"]
	if len(args) == 1 {
		if keyFn != nil {
			return nil, fmt.Errorf("%s() got its key function twice", name)
		}
		keyFn = args[0]
	}
	if keyFn != nil && IsNone(keyFn) {
		keyFn = nil
	}
	if keyFn != nil {
		if !IsCallable(keyFn) {
			return nil, fmt.Errorf("%s() requires callable argument, got %s", name, keyFn.Type())
		}
		if n := requiredParameters(keyFn); n > 1 {
			return nil, fmt.Errorf("%s() does not take a comparison of %d items; give the value to sort by, as in key: (x) -> x.name", name, n)
		}
	}
	reverse := false
	if v, ok := kwargs["reverse"]; ok {
		reverse = v.IsTruthy()
	}

	type entry struct{ item, key Value }
	entries := make([]entry, len(list))
	for i, item := range list {
		entries[i] = entry{item, item}
	}
	if keyFn != nil {
		for i := range entries {
			key, err := call(keyFn, []Value{entries[i].item})
			if err != nil {
				return nil, err
			}
			entries[i].key = key
		}
	}

	var sortErr error
	sort.SliceStable(entries, func(i, j int) bool {
		if sortErr != nil {
			return false
		}
		cmp, err := Compare(entries[i].key, entries[j].key)
		if err != nil {
			sortErr = err
			return false
		}
		if reverse {
			return cmp > 0
		}
		return cmp < 0
	})
	if sortErr != nil {
		return nil, sortErr
	}

	sorted := make([]Value, len(entries))
	for i, e := range entries {
		sorted[i] = e.item
	}
	return sorted, nil
}

// requiredParameters counts the arguments a script function cannot do without.
// A builtin does not say; it gives 0.
func requiredParameters(fn Value) int {
	switch f := fn.(type) {
	case *LambdaValue:
		return len(f.Parameters)
	case *FunctionValue:
		n := 0
		for _, p := range f.Parameters {
			if p.Default == nil {
				n++
			}
		}
		return n
	}
	return 0
}
