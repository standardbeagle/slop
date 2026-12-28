package slop

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/standardbeagle/slop/internal/evaluator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuntimeBasic(t *testing.T) {
	rt := NewRuntime()

	result, err := rt.Execute("1 + 2")
	require.NoError(t, err)
	assert.Equal(t, int64(3), result.(*evaluator.IntValue).Value)
}

func TestRuntimeBuiltinFunctions(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected interface{}
	}{
		{"len of string", "len(\"hello\")", int64(5)},
		{"len of list", "len([1, 2, 3])", int64(3)},
		{"abs of negative", "abs(-5)", int64(5)},
		{"max of list", "max([1, 5, 3])", int64(5)},
		{"min of list", "min([1, 5, 3])", int64(1)},
		{"sum of list", "sum([1, 2, 3, 4])", int64(10)},
		{"type of int", "type(42)", "int"},
		{"type of string", "type(\"hello\")", "string"},
		{"type of list", "type([1, 2, 3])", "list"},
		{"int from string", "int(\"42\")", int64(42)},
		{"float from string", "float(\"3.14\")", 3.14},
		{"str from int", "str(42)", "42"},
		{"bool from 0", "bool(0)", false},
		{"bool from 1", "bool(1)", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := NewRuntime()
			result, err := rt.Execute(tt.code)
			require.NoError(t, err)

			switch expected := tt.expected.(type) {
			case int64:
				assert.Equal(t, expected, result.(*evaluator.IntValue).Value)
			case float64:
				assert.Equal(t, expected, result.(*evaluator.FloatValue).Value)
			case string:
				assert.Equal(t, expected, result.(*evaluator.StringValue).Value)
			case bool:
				assert.Equal(t, expected, result.(*evaluator.BoolValue).Value)
			}
		})
	}
}

func TestRuntimeStringMethods(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected string
	}{
		{"upper", "\"hello\".upper()", "HELLO"},
		{"lower", "\"HELLO\".lower()", "hello"},
		{"strip", "\"  hello  \".strip()", "hello"},
		{"repeat", "\"ab\".repeat(3)", "ababab"},
		{"reverse", "\"hello\".reverse()", "olleh"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := NewRuntime()
			result, err := rt.Execute(tt.code)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result.(*evaluator.StringValue).Value)
		})
	}
}

func TestRuntimeStringMethodsWithArgs(t *testing.T) {
	rt := NewRuntime()

	// Test split
	result, err := rt.Execute("\"a,b,c\".split(\",\")")
	require.NoError(t, err)
	list := result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 3)
	assert.Equal(t, "a", list.Elements[0].(*evaluator.StringValue).Value)
	assert.Equal(t, "b", list.Elements[1].(*evaluator.StringValue).Value)
	assert.Equal(t, "c", list.Elements[2].(*evaluator.StringValue).Value)

	// Test join
	result, err = rt.Execute("\",\".join([\"a\", \"b\", \"c\"])")
	require.NoError(t, err)
	assert.Equal(t, "a,b,c", result.(*evaluator.StringValue).Value)

	// Test replace
	result, err = rt.Execute("\"hello world\".replace(\"world\", \"SLOP\")")
	require.NoError(t, err)
	assert.Equal(t, "hello SLOP", result.(*evaluator.StringValue).Value)

	// Test startswith
	result, err = rt.Execute("\"hello\".startswith(\"he\")")
	require.NoError(t, err)
	assert.True(t, result.(*evaluator.BoolValue).Value)

	// Test endswith
	result, err = rt.Execute("\"hello\".endswith(\"lo\")")
	require.NoError(t, err)
	assert.True(t, result.(*evaluator.BoolValue).Value)

	// Test contains
	result, err = rt.Execute("\"hello\".contains(\"ell\")")
	require.NoError(t, err)
	assert.True(t, result.(*evaluator.BoolValue).Value)
}

func TestRuntimeListMethods(t *testing.T) {
	rt := NewRuntime()

	// Test append
	result, err := rt.Execute(`
x = [1, 2]
x.append(3)
x
`)
	require.NoError(t, err)
	list := result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 3)
	assert.Equal(t, int64(3), list.Elements[2].(*evaluator.IntValue).Value)

	// Test pop
	rt2 := NewRuntime()
	result, err = rt2.Execute(`
x = [1, 2, 3]
x.pop()
`)
	require.NoError(t, err)
	assert.Equal(t, int64(3), result.(*evaluator.IntValue).Value)

	// Test copy
	rt3 := NewRuntime()
	result, err = rt3.Execute(`
x = [1, 2, 3]
x.copy()
`)
	require.NoError(t, err)
	list = result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 3)
}

func TestRuntimeMapMethods(t *testing.T) {
	rt := NewRuntime()

	// Test keys
	result, err := rt.Execute(`
m = {a: 1, b: 2}
m.keys()
`)
	require.NoError(t, err)
	list := result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 2)

	// Test values
	rt2 := NewRuntime()
	result, err = rt2.Execute(`
m = {a: 1, b: 2}
m.values()
`)
	require.NoError(t, err)
	list = result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 2)

	// Test get with default
	rt3 := NewRuntime()
	result, err = rt3.Execute(`
m = {a: 1}
m.get("b", 999)
`)
	require.NoError(t, err)
	assert.Equal(t, int64(999), result.(*evaluator.IntValue).Value)
}

func TestRuntimePipelineOperations(t *testing.T) {
	rt := NewRuntime()

	// Test map pipeline
	result, err := rt.Execute(`
items = [1, 2, 3]
items | map(x -> x * 2)
`)
	require.NoError(t, err)
	list := result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 3)
	assert.Equal(t, int64(2), list.Elements[0].(*evaluator.IntValue).Value)
	assert.Equal(t, int64(4), list.Elements[1].(*evaluator.IntValue).Value)
	assert.Equal(t, int64(6), list.Elements[2].(*evaluator.IntValue).Value)

	// Test filter pipeline
	rt2 := NewRuntime()
	result, err = rt2.Execute(`
items = [1, 2, 3, 4, 5]
items | filter(x -> x > 2)
`)
	require.NoError(t, err)
	list = result.(*evaluator.ListValue)
	require.Len(t, list.Elements, 3)
	assert.Equal(t, int64(3), list.Elements[0].(*evaluator.IntValue).Value)
	assert.Equal(t, int64(4), list.Elements[1].(*evaluator.IntValue).Value)
	assert.Equal(t, int64(5), list.Elements[2].(*evaluator.IntValue).Value)
}

func TestRuntimeForLoop(t *testing.T) {
	rt := NewRuntime()

	result, err := rt.Execute(`
total = 0
for i in range(5):
    total = total + i
total
`)
	require.NoError(t, err)
	assert.Equal(t, int64(10), result.(*evaluator.IntValue).Value)
}

func TestRuntimeFunction(t *testing.T) {
	rt := NewRuntime()

	result, err := rt.Execute(`
def add(a, b):
    return a + b

add(3, 4)
`)
	require.NoError(t, err)
	assert.Equal(t, int64(7), result.(*evaluator.IntValue).Value)
}

func TestRuntimeEmit(t *testing.T) {
	rt := NewRuntime()

	_, err := rt.Execute(`
emit(count: 42, message: "hello")
`)
	require.NoError(t, err)

	emitted := rt.Emitted()
	require.Len(t, emitted, 1)

	m := emitted[0].(*evaluator.MapValue)
	count, ok := m.Get("count")
	require.True(t, ok)
	assert.Equal(t, int64(42), count.(*evaluator.IntValue).Value)

	msg, ok := m.Get("message")
	require.True(t, ok)
	assert.Equal(t, "hello", msg.(*evaluator.StringValue).Value)
}

func TestRuntimeComplexScript(t *testing.T) {
	rt := NewRuntime()

	// A more complex script that exercises multiple features
	result, err := rt.Execute(`
# Process a list of items
items = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]

# Filter even numbers and double them
processed = items | filter(x -> x % 2 == 0) | map(x -> x * 2)

# Sum the results
sum(processed)
`)
	require.NoError(t, err)
	assert.Equal(t, int64(60), result.(*evaluator.IntValue).Value) // (2+4+6+8+10) * 2 = 60
}

func TestRuntimeMatch(t *testing.T) {
	rt := NewRuntime()

	result, err := rt.Execute(`
x = 2
match x:
    1 -> "one"
    2 -> "two"
    _ -> "other"
`)
	require.NoError(t, err)
	assert.Equal(t, "two", result.(*evaluator.StringValue).Value)
}

// MockService implements evaluator.Service for testing.
type MockService struct {
	name        string
	returnValue evaluator.Value
}

func (s *MockService) Call(method string, args []evaluator.Value, kwargs map[string]evaluator.Value) (evaluator.Value, error) {
	// Return a value based on the method called
	if s.returnValue != nil {
		return s.returnValue, nil
	}

	// Default: return a map with method name and args count
	m := evaluator.NewMapValue()
	m.Set("method", &evaluator.StringValue{Value: method})
	m.Set("args", &evaluator.IntValue{Value: int64(len(args))})

	// Include first arg if present
	if len(args) > 0 {
		m.Set("firstArg", args[0])
	}

	// Include kwargs
	if len(kwargs) > 0 {
		kw := evaluator.NewMapValue()
		for k, v := range kwargs {
			kw.Set(k, v)
		}
		m.Set("kwargs", kw)
	}

	return m, nil
}

func TestRuntimeServiceCall(t *testing.T) {
	t.Run("basic service call", func(t *testing.T) {
		rt := NewRuntime()
		svc := &MockService{name: "test"}

		// Register the service
		rt.RegisterService("test", svc)

		result, err := rt.Execute(`test.hello("world")`)
		require.NoError(t, err)

		m := result.(*evaluator.MapValue)
		method, ok := m.Get("method")
		require.True(t, ok)
		assert.Equal(t, "hello", method.(*evaluator.StringValue).Value)

		firstArg, ok := m.Get("firstArg")
		require.True(t, ok)
		assert.Equal(t, "world", firstArg.(*evaluator.StringValue).Value)
	})

	t.Run("service call with kwargs", func(t *testing.T) {
		rt := NewRuntime()
		svc := &MockService{name: "api"}

		rt.RegisterService("api", svc)

		result, err := rt.Execute(`api.query("users", limit: 10, offset: 5)`)
		require.NoError(t, err)

		m := result.(*evaluator.MapValue)

		kwargs, ok := m.Get("kwargs")
		require.True(t, ok)
		kw := kwargs.(*evaluator.MapValue)

		limit, ok := kw.Get("limit")
		require.True(t, ok)
		assert.Equal(t, int64(10), limit.(*evaluator.IntValue).Value)

		offset, ok := kw.Get("offset")
		require.True(t, ok)
		assert.Equal(t, int64(5), offset.(*evaluator.IntValue).Value)
	})

	t.Run("service call with return value", func(t *testing.T) {
		rt := NewRuntime()
		svc := &MockService{
			name:        "db",
			returnValue: &evaluator.ListValue{Elements: []evaluator.Value{&evaluator.IntValue{Value: 1}, &evaluator.IntValue{Value: 2}}},
		}

		rt.RegisterService("db", svc)

		result, err := rt.Execute(`db.query("SELECT * FROM users")`)
		require.NoError(t, err)

		list := result.(*evaluator.ListValue)
		require.Len(t, list.Elements, 2)
		assert.Equal(t, int64(1), list.Elements[0].(*evaluator.IntValue).Value)
		assert.Equal(t, int64(2), list.Elements[1].(*evaluator.IntValue).Value)
	})

	t.Run("chained service call with pipeline", func(t *testing.T) {
		rt := NewRuntime()

		// Service that returns a list
		svc := &MockService{
			name: "data",
			returnValue: &evaluator.ListValue{
				Elements: []evaluator.Value{
					&evaluator.IntValue{Value: 1},
					&evaluator.IntValue{Value: 2},
					&evaluator.IntValue{Value: 3},
					&evaluator.IntValue{Value: 4},
					&evaluator.IntValue{Value: 5},
				},
			},
		}

		rt.RegisterService("data", svc)

		result, err := rt.Execute(`
items = data.getItems()
items | filter(x -> x > 2) | map(x -> x * 10)
`)
		require.NoError(t, err)

		list := result.(*evaluator.ListValue)
		require.Len(t, list.Elements, 3)
		assert.Equal(t, int64(30), list.Elements[0].(*evaluator.IntValue).Value)
		assert.Equal(t, int64(40), list.Elements[1].(*evaluator.IntValue).Value)
		assert.Equal(t, int64(50), list.Elements[2].(*evaluator.IntValue).Value)
	})
}

// CustomLLMClient implements LLMClient for testing
type CustomLLMClient struct {
	responses map[string]*LLMResponse
}

func (c *CustomLLMClient) Complete(ctx context.Context, request *LLMRequest) (*LLMResponse, error) {
	if c.responses != nil {
		if resp, ok := c.responses[request.Prompt]; ok {
			return resp, nil
		}
	}
	// Default response based on schema
	return &LLMResponse{
		Parsed: map[string]any{
			"action": "search",
			"query":  "test query",
		},
	}, nil
}

func TestRuntimeLLMService(t *testing.T) {
	t.Run("basic llm.call with mock", func(t *testing.T) {
		rt := NewRuntime()

		// Test that LLM service is registered by default with mock client
		result, err := rt.Execute(`llm.call(prompt: "What should I do?", schema: {action: "string", query: "string"})`)
		require.NoError(t, err)

		m := result.(*evaluator.MapValue)
		action, ok := m.Get("action")
		require.True(t, ok)
		// Mock returns "mock_string" for string types
		assert.NotNil(t, action)
	})

	t.Run("llm.call with custom client", func(t *testing.T) {
		rt := NewRuntime()

		// Set a custom LLM client
		client := &CustomLLMClient{
			responses: map[string]*LLMResponse{
				"What is 2+2?": {
					Parsed: map[string]any{
						"answer":     "4",
						"confidence": 0.99,
					},
				},
			},
		}
		rt.SetLLMClient(client)

		result, err := rt.Execute(`llm.call(prompt: "What is 2+2?", schema: {answer: "string", confidence: "float"})`)
		require.NoError(t, err)

		m := result.(*evaluator.MapValue)
		answer, ok := m.Get("answer")
		require.True(t, ok)
		assert.Equal(t, "4", answer.(*evaluator.StringValue).Value)
	})

	t.Run("llm.call result used in control flow", func(t *testing.T) {
		rt := NewRuntime()

		// Set a custom LLM client that returns structured decisions
		client := &CustomLLMClient{
			responses: map[string]*LLMResponse{
				"Should I continue?": {
					Parsed: map[string]any{
						"action": "done",
						"result": "All tasks completed",
					},
				},
			},
		}
		rt.SetLLMClient(client)

		result, err := rt.Execute(`
decision = llm.call(prompt: "Should I continue?", schema: {action: "string", result: "string"})

if decision.action == "done":
    output = decision.result
else:
    output = "Still working"

output
`)
		require.NoError(t, err)
		assert.Equal(t, "All tasks completed", result.(*evaluator.StringValue).Value)
	})

	t.Run("llm.call in a loop", func(t *testing.T) {
		rt := NewRuntime()

		// Track call count
		callCount := 0
		client := &CustomLLMClient{
			responses: map[string]*LLMResponse{},
		}

		// Override Complete to track calls and return appropriate values
		rt.SetLLMClient(&trackingLLMClient{
			callCount: &callCount,
		})

		result, err := rt.Execute(`
results = []
for i in range(3):
    result = llm.call(prompt: "Process item", schema: {processed: "bool"})
    results.append(result.processed)
results
`)
		require.NoError(t, err)

		list := result.(*evaluator.ListValue)
		require.Len(t, list.Elements, 3)

		// Each call should return true (from trackingLLMClient)
		for _, elem := range list.Elements {
			assert.True(t, elem.(*evaluator.BoolValue).Value)
		}

		// Verify 3 LLM calls were made
		assert.Equal(t, 3, callCount)

		_ = client // avoid unused warning
	})
}

// trackingLLMClient tracks LLM calls for testing
type trackingLLMClient struct {
	callCount *int
}

func (c *trackingLLMClient) Complete(ctx context.Context, request *LLMRequest) (*LLMResponse, error) {
	*c.callCount++
	return &LLMResponse{
		Parsed: map[string]any{
			"processed": true,
		},
	}, nil
}

func TestRuntimeLimits(t *testing.T) {
	t.Run("for loop with limit modifier", func(t *testing.T) {
		rt := NewRuntime()

		result, err := rt.Execute(`
count = 0
for i in range(100) with limit(5):
    count = count + 1
count
`)
		require.NoError(t, err)
		assert.Equal(t, int64(5), result.(*evaluator.IntValue).Value)
	})

	t.Run("for loop limit on list", func(t *testing.T) {
		rt := NewRuntime()

		result, err := rt.Execute(`
items = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
total = 0
for item in items with limit(3):
    total = total + item
total
`)
		require.NoError(t, err)
		assert.Equal(t, int64(6), result.(*evaluator.IntValue).Value) // 1+2+3
	})

	t.Run("rate limiting enforced", func(t *testing.T) {
		rt := NewRuntime()

		// Use a high rate but verify timing
		start := time.Now()

		result, err := rt.Execute(`
count = 0
for i in range(3) with rate(20):
    count = count + 1
count
`)
		elapsed := time.Since(start)

		require.NoError(t, err)
		assert.Equal(t, int64(3), result.(*evaluator.IntValue).Value)
		// 3 iterations at 20/sec = 100ms total minimum (2 waits of 50ms each)
		assert.GreaterOrEqual(t, elapsed.Milliseconds(), int64(80))
	})

	t.Run("timeout stops loop", func(t *testing.T) {
		rt := NewRuntime()

		// Loop should stop before completing due to timeout
		// Use rate limiting to slow down the loop so timeout can trigger
		result, err := rt.Execute(`
count = 0
for i in range(1000) with timeout("100ms"), rate(50):
    count = count + 1
count
`)
		require.NoError(t, err)

		// Should have terminated early due to timeout
		// At rate 50/sec, 100ms should allow ~5 iterations
		count := result.(*evaluator.IntValue).Value
		assert.Less(t, count, int64(20)) // With some tolerance
		assert.Greater(t, count, int64(0))
	})

	t.Run("combined limit and rate", func(t *testing.T) {
		rt := NewRuntime()

		start := time.Now()

		result, err := rt.Execute(`
count = 0
for i in range(100) with limit(5), rate(100):
    count = count + 1
count
`)
		elapsed := time.Since(start)

		require.NoError(t, err)
		assert.Equal(t, int64(5), result.(*evaluator.IntValue).Value)

		// 5 iterations at 100/sec = 40ms minimum (4 waits of 10ms each)
		assert.GreaterOrEqual(t, elapsed.Milliseconds(), int64(30))
	})

	t.Run("global iteration limit", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{
			MaxIterations: 10,
		})

		_, err := rt.Execute(`
count = 0
for i in range(100):
    count = count + 1
count
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "iteration limit")
	})

	t.Run("global iteration limit applies to pipeline elements", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxIterations: 2})

		_, err := rt.Execute(`[1, 2, 3] | map(x -> x * 2)`)

		require.EqualError(t, err, "iteration limit exceeded (2)")
		assert.Equal(t, int64(3), rt.Context().Limits.IterationCount)
	})

	t.Run("pipeline accounting stays with the executing runtime", func(t *testing.T) {
		limited := NewRuntimeWithConfig(Config{MaxIterations: 2})
		other := NewRuntimeWithConfig(Config{MaxIterations: 10})

		_, err := limited.Execute(`[1, 2, 3] | map(x -> x * 2)`)

		require.EqualError(t, err, "iteration limit exceeded (2)")
		assert.Equal(t, int64(3), limited.Context().Limits.IterationCount)
		assert.Zero(t, other.Context().Limits.IterationCount)
	})
}

// countingService implements evaluator.Service and counts calls. When llm is
// true it declares itself an LLM service; cost is reported per call.
type countingService struct {
	calls    int
	llm      bool
	costEach float64
}

func (s *countingService) Call(method string, args []evaluator.Value, kwargs map[string]evaluator.Value) (evaluator.Value, error) {
	s.calls++
	return &evaluator.IntValue{Value: int64(s.calls)}, nil
}

func (s *countingService) IsLLMService() bool { return s.llm }

func (s *countingService) LastCallCost() float64 { return s.costEach }

func TestRuntimeResourceLimits(t *testing.T) {
	t.Run("LLM call limit trips", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxLLMCalls: 2})
		svc := &countingService{llm: true}
		rt.RegisterService("model", svc)

		_, err := rt.Execute(`
model.call()
model.call()
model.call()
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "LLM call limit")
		// Third call must be blocked before reaching the service.
		assert.Equal(t, 2, svc.calls)
	})

	t.Run("API call limit trips and LLM calls do not count against it", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxAPICalls: 2})
		api := &countingService{llm: false}
		llm := &countingService{llm: true}
		rt.RegisterService("api", api)
		rt.RegisterService("model", llm)

		// LLM calls should not consume the API budget.
		_, err := rt.Execute(`
model.call()
model.call()
model.call()
api.call()
api.call()
api.call()
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "API call limit")
		assert.Equal(t, 2, api.calls)
		assert.Equal(t, 3, llm.calls)
	})

	t.Run("cost limit trips", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxCost: 0.25})
		svc := &countingService{llm: true, costEach: 0.1}
		rt.RegisterService("model", svc)

		// 0.1 + 0.1 + 0.1 = 0.3 > 0.25 → trips on the third call.
		_, err := rt.Execute(`
model.call()
model.call()
model.call()
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cost limit")
		assert.Equal(t, 3, svc.calls) // cost is checked after the call completes
	})

	t.Run("no limits configured allows unbounded calls", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{})
		svc := &countingService{llm: true, costEach: 1000}
		rt.RegisterService("model", svc)

		_, err := rt.Execute(`
model.call()
model.call()
model.call()
model.call()
`)
		require.NoError(t, err)
		assert.Equal(t, 4, svc.calls)
	})

	t.Run("duration limit trips a compute-bound loop", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxDuration: 1})
		// Backdate StartTime so the limit is already exceeded on first check,
		// keeping the test fast and deterministic.
		rt.Context().Limits.StartTime = time.Now().Unix() - 5

		_, err := rt.Execute(`
count = 0
for i in range(1000000):
    count = count + 1
count
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duration limit")
	})

	t.Run("duration limit ends recursion that branches without end", func(t *testing.T) {
		// The depth cap alone leaves 2^depth calls; catching errors must not
		// keep the script going either.
		for name, script := range map[string]string{
			"plain": `
def f(n):
    if n == 0:
        return 0
    return f(n - 1) + f(n - 1)
f(100)
`,
			"catching": `
def f(n):
    try:
        f(n + 1)
        f(n + 1)
    catch err:
        f(n + 1)
f(0)
f(0)
`,
		} {
			t.Run(name, func(t *testing.T) {
				done := make(chan error, 1)
				go func() {
					_, err := NewRuntimeWithConfig(Config{MaxDuration: 1}).Execute(script)
					done <- err
				}()
				select {
				case err := <-done:
					require.Error(t, err)
					assert.Contains(t, err.Error(), "duration limit")
				case <-time.After(20 * time.Second):
					t.Fatal("the script runs on past its time limit")
				}
			})
		}
	})

	t.Run("duration limit trips a service call", func(t *testing.T) {
		rt := NewRuntimeWithConfig(Config{MaxDuration: 1})
		svc := &countingService{}
		rt.RegisterService("api", svc)
		rt.Context().Limits.StartTime = time.Now().Unix() - 5

		_, err := rt.Execute(`api.call()`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duration limit")
		assert.Equal(t, 0, svc.calls) // blocked before the call
	})
}

func TestResumeFromCheckpointRestoresBuiltins(t *testing.T) {
	dir := t.TempDir()
	src := "x = 1\npause(\"p\")\nemit(json_stringify({a: x}))\n"

	rt := NewRuntime()
	rt.SetCheckpointDir(dir)
	_, checkpointPath, err := rt.ExecuteWithCheckpoints(src)
	require.NoError(t, err)
	require.NotEmpty(t, checkpointPath, "script should pause and save a checkpoint")

	// Resume in a fresh runtime, as the CLI does.
	rt2 := NewRuntime()
	rt2.SetCheckpointDir(dir)
	program, err := rt2.Parse(src)
	require.NoError(t, err)
	rt2.SetCurrentProgram(program, src)

	_, newCheckpointPath, err := rt2.ResumeFromCheckpoint(checkpointPath)
	require.NoError(t, err, "builtins must be available after resume")
	assert.Empty(t, newCheckpointPath)
}

// Maps that builtins return are whole maps: they print, iterate and survive a
// checkpoint like those a script writes itself.
func TestMapsFromBuiltins(t *testing.T) {
	for name, tt := range map[string]struct{ code, want string }{
		"json_parse": {`json_parse("{\"b\": 1, \"a\": {\"c\": 2}}")`, "{a: {c: 2}, b: 1}"},
		"merge":      {`merge({b: 1, a: 2}, {a: 3, c: 4})`, "{b: 1, a: 3, c: 4}"},
		"dict":       {`dict([["b", 1], ["a", 2]])`, "{b: 1, a: 2}"},
		"dict copy":  {`dict({b: 1, a: 2})`, "{b: 1, a: 2}"},
		"copy":       {`copy({b: 1, a: 2})`, "{b: 1, a: 2}"},
		"group":      {`group(["bb", "a", "cc"], s -> len(s))`, "{2: [bb, cc], 1: [a]}"},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := NewRuntime().Execute("m = " + tt.code + "\nstr(m)")
			require.NoError(t, err)
			assert.Equal(t, tt.want, result.String())

			result, err = NewRuntime().Execute("m = " + tt.code + "\nseen = []\nfor k in m:\n    seen = append(seen, k)\nseen == keys(m) and len(seen) == len(m)")
			require.NoError(t, err)
			assert.Equal(t, "true", result.String(), "a for loop must see every key, in the order of keys()")
		})
	}
}

func TestParsedMapSurvivesACheckpoint(t *testing.T) {
	src := "m = json_parse(\"{\\\"a\\\": 1}\")\npause(\"p\")\nstr(m)\n"
	dir := t.TempDir()
	rt := NewRuntime()
	rt.SetCheckpointDir(dir)
	_, path, err := rt.ExecuteWithCheckpoints(src)
	require.NoError(t, err)
	require.NotEmpty(t, path)

	result, _, err := rt.ResumeFromCheckpoint(path)
	require.NoError(t, err)
	assert.Equal(t, "{a: 1}", result.String())
}

// resumeFresh resumes in a new runtime, as the CLI does.
func resumeFresh(t *testing.T, dir, src, checkpoint string) (Value, string, error) {
	t.Helper()
	rt := NewRuntime()
	rt.SetCheckpointDir(dir)
	program, err := rt.Parse(src)
	require.NoError(t, err)
	rt.SetCurrentProgram(program, src)
	return rt.ResumeFromCheckpoint(checkpoint)
}

// A function in a variable works after one pause and after two, wherever in the
// script it was made.
func TestFunctionsSurviveCheckpoints(t *testing.T) {
	for name, code := range map[string]string{
		"argument":                  "keep(x -> x + 1)",
		"named argument":            "keep(v: x -> x + 1)",
		"pipeline":                  "1 | max(keep(x -> x + 1))",
		"match":                     "match 1:\n    1 -> keep(x -> x + 1)",
		"set":                       "s = {keep(x -> x + 1), 2}",
		"slice":                     "s = [1, 2][0:keep(x -> x + 1)]",
		"emit":                      "emit(keep(x -> x + 1))",
		"emitted by name":           "emit(n: keep(x -> x + 1))",
		"list comprehension":        "s = [keep(x -> x + n) for n in [1]]",
		"map comprehension":         "s = {n: keep(x -> x + 1) for n in [\"a\"]}",
		"default value":             "def d(v = keep(x -> x + 1)):\n    return v\nd()",
		"loop limit":                "for n in [1] with limit(keep(x -> x + 1)):\n    s = n",
		"loop variable":             "for n in [1]:\n    keep(x -> x + n)",
		"returned lambda":           "def add(n):\n    return x -> x + n\nkeep(add(1))",
		"returned function":         "def add(n):\n    def inner(x):\n        return x + n\n    return inner\nkeep(add(1))",
		"builtin it was given":      "def pick(f):\n    return x -> f(x, 42)\nkeep(pick(max))",
		"builtin by a new name":     "biggest = max\nkeep(x -> biggest(x, 42))",
		"builtin by its own name":   "def pick(max):\n    return x -> max(x, 42)\nkeep(pick(max))\nmax = 1",
		"one name, three functions": "def mul(n):\n    def inner(x):\n        return x * n\n    return inner\ndef add(n):\n    def inner(x):\n        return x + n\n    return inner\nkeep(add(1))\ndef inner(x):\n    return x",
		"lambda in a lambda":        "add = n -> (x -> x + n)\nkeep(add(1))",
	} {
		t.Run(name, func(t *testing.T) {
			src := "fs = []\ndef keep(v):\n    fs.append(v)\n    return 1\n" + code +
				"\npause \"a\"\nfirst = fs[0](41)\npause \"b\"\n[first, fs[0](41)]\n"
			dir := t.TempDir()
			rt := NewRuntime()
			rt.SetCheckpointDir(dir)
			_, path, err := rt.ExecuteWithCheckpoints(src)
			require.NoError(t, err)
			require.NotEmpty(t, path)

			_, path, err = resumeFresh(t, dir, src, path)
			require.NoError(t, err)
			require.NotEmpty(t, path)

			result, path, err := resumeFresh(t, dir, src, path)
			require.NoError(t, err)
			require.Empty(t, path)
			assert.Equal(t, "[42, 42]", result.String())
		})
	}
}

// A lambda that is not where the checkpoint says is an error at resume, not a
// lambda without a body.
func TestResumeNamesALambdaItCannotFind(t *testing.T) {
	src := "f = x -> x + 1\npause \"p\"\nf(1)\n"
	dir := t.TempDir()
	rt := NewRuntime()
	rt.SetCheckpointDir(dir)
	_, path, err := rt.ExecuteWithCheckpoints(src)
	require.NoError(t, err)

	_, _, err = resumeFresh(t, dir, "# a new line\n"+src, path)
	require.ErrorContains(t, err, "no lambda (x) at line 1, column 7")
}

// The method of a value would come back as the builtin of the same name.
func TestCheckpointRefusesMethodValues(t *testing.T) {
	rt := NewRuntime()
	rt.SetCheckpointDir(t.TempDir())
	_, _, err := rt.ExecuteWithCheckpoints("up = \"a\".upper\npause \"p\"\nup()\n")
	require.ErrorContains(t, err, `method "upper"`)
}

// Go code may fill Pairs and leave Order out.
func TestMapWithoutOrderIsNotEmpty(t *testing.T) {
	m := &evaluator.MapValue{Pairs: map[string]evaluator.Value{
		"b": NewIntValue(1), "a": NewIntValue(2),
	}}
	assert.Equal(t, "{a: 2, b: 1}", m.String())
	m.Set("0", NewIntValue(3))
	assert.Equal(t, "{0: 3, a: 2, b: 1}", m.String())
}

func TestCountedSelectionInAPipe(t *testing.T) {
	for code, want := range map[string]string{
		"[1, 2, 3] | take(2)":   "[1, 2]",
		"[1, 2, 3] | drop(2)":   "[3]",
		"[1, 2, 3] | chunk(2)":  "[[1, 2], [3]]",
		"[1, 2, 3] | window(2)": "[[1, 2], [2, 3]]",
		"take(2, [1, 2, 3])":    "[1, 2]",
		"window(2, [1, 2, 3])":  "[[1, 2], [2, 3]]",
	} {
		t.Run(code, func(t *testing.T) {
			result, err := NewRuntime().Execute(code)
			require.NoError(t, err)
			assert.Equal(t, want, result.String())
		})
	}
	_, err := NewRuntime().Execute("take([1], [2])")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "take() requires int argument, got list")
}

func TestJSONParseNumbers(t *testing.T) {
	for text, want := range map[string]any{
		"42":                   int64(42),
		"-7":                   int64(-7),
		"1.0":                  int64(1),
		"1e3":                  int64(1000),
		"1.5":                  1.5,
		"9007199254740993":     int64(9007199254740993),
		"-9007199254740993":    int64(-9007199254740993),
		"9223372036854775807":  int64(9223372036854775807),
		"9223372036854775808":  float64(9223372036854775808),
		"-9223372036854775808": int64(-9223372036854775808),
	} {
		t.Run(text, func(t *testing.T) {
			for _, code := range []string{
				`json_parse("` + text + `")`,
				`json_parse("{\"n\": [` + text + `]}").n[0]`,
			} {
				result, err := NewRuntime().Execute(code)
				require.NoError(t, err)
				assert.Equal(t, want, ValueToGo(result), code)
			}
		})
	}
	result, err := NewRuntime().Execute(`json_stringify(json_parse("{\"id\": 9007199254740993}"))`)
	require.NoError(t, err)
	assert.Equal(t, `{"id":9007199254740993}`, result.String())

	for _, text := range []string{"1e999", "1 2", "{", ""} {
		_, err := NewRuntime().Execute(`json_parse("` + text + `")`)
		assert.ErrorContains(t, err, "json_parse() invalid JSON", text)
	}
}

// Each runtime has its own random generator: a seed holds for the script that
// sets it, whatever runs beside it. Run with -race.
func TestRandomIsPerRuntime(t *testing.T) {
	const script = `
random_seed(7)
seen = []
for i in range(200):
    seen = append(seen, random_int(1, 1000000))
    seen = append(seen, random_weighted({a: 1, b: 1, c: 1}))
    gen_name()
str(seen)
`
	want, err := NewRuntime().Execute(script)
	require.NoError(t, err)

	results := make([]string, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := NewRuntime().Execute(script)
			if err != nil {
				results[i] = err.Error()
				return
			}
			results[i] = got.String()
		}()
	}
	wg.Wait()
	for _, got := range results {
		assert.Equal(t, want.String(), got)
	}
}

// store_* values are shared by all runtimes of a process. Run with -race.
func TestStoreIsSafeForScriptsSideBySide(t *testing.T) {
	const script = `
for i in range(200):
    store_set("side-by-side", i)
    store_get("side-by-side")
    store_exists("side-by-side")
    store_keys("side")
store_delete("side-by-side")
`
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := NewRuntime().Execute(script)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
}

// Printing, comparing and converting a value must end, whatever its shape.
func TestPrintingAndConvertingIsBounded(t *testing.T) {
	cyclic := func(n int64) Value {
		m := NewMapValue()
		m.Set("n", NewIntValue(n))
		m.Set("list", NewListValue([]Value{m}))
		return m
	}
	deep := func() Value {
		var v Value = NewListValue(nil)
		for range 20000 {
			v = NewListValue([]Value{v})
		}
		return v
	}
	run := func(code string, a, b Value) (Value, error) {
		rt := NewRuntime()
		rt.Context().Globals.Set("a", a)
		rt.Context().Globals.Set("b", b)
		return rt.Execute(code)
	}
	for name, tt := range map[string]struct {
		code          string
		a, b          Value
		want, wantErr string
	}{
		"print":            {"str(a)", cyclic(1), nil, "{n: 1, list: [{...}]}", ""},
		"same value twice": {"str([a, a])", NewListValue([]Value{NewIntValue(1)}), nil, "[[1], [1]]", ""},
		"equal":            {"a == b", cyclic(1), cyclic(1), "true", ""},
		"not equal":        {"a == b", cyclic(1), cyclic(2), "false", ""},
		"equal, deep":      {"a == b", deep(), deep(), "true", ""},
		"JSON":             {"json_stringify(a)", cyclic(1), nil, "", "map contains itself"},
		"JSON, deep":       {"json_stringify(a)", deep(), nil, "", "nested more than 10000 levels"},
		"flatten, deep":    {"flatten(a, 1000000000)", deep(), nil, "", "nested more than 10000 levels"},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.b == nil {
				tt.b = NewNullValue()
			}
			result, err := run(tt.code, tt.a, tt.b)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, result.String())
		})
	}
	assert.Equal(t, map[string]any{"n": int64(1), "list": []any{"{...}"}}, ValueToGo(cyclic(1)))
	assert.Contains(t, deep().String(), "[...]")
}

func TestSortByKey(t *testing.T) {
	people := `people = [{name: "Cy", age: 30}, {name: "Al", age: 20}, {name: "Bo", age: 30}]` + "\n"
	compare := "def by_two(a, b):\n    return a - b\n"
	tests := []struct {
		name string
		code string
		want string
	}{
		{"sorted, second argument", `sorted([3, 1, 2], (a) -> -a)`, "[3, 2, 1]"},
		{"sorted, key", `sorted([3, 1, 2], key: (a) -> -a)`, "[3, 2, 1]"},
		{"sorted, builtin as key", `sorted(["ccc", "a", "bb"], key: len)`, "[a, bb, ccc]"},
		{"sorted, equal keys keep their order", people + `sorted(people, key: (p) -> p.age) | map((p) -> p.name)`, "[Al, Cy, Bo]"},
		{"sorted, reverse keeps it too", people + `sorted(people, key: (p) -> p.age, reverse: true) | map((p) -> p.name)`, "[Cy, Bo, Al]"},
		{"sorted, no key", `sorted([3, 1, 2], key: none, reverse: true)`, "[3, 2, 1]"},
		{"sorted leaves the list", "l = [3, 1, 2]\nsorted(l, (a) -> -a)\nl", "[3, 1, 2]"},
		{"sort, argument", "l = [3, 1, 2]\nl.sort((a) -> -a)\nl", "[3, 2, 1]"},
		{"sort, key and reverse", "l = [3, 1, 2]\nl.sort(key: (a) -> -a, reverse: true)\nl", "[1, 2, 3]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := NewRuntime().Execute(tt.code)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result.String())
		})
	}

	refused := []struct {
		name string
		code string
		want string
	}{
		{"comparison lambda", `sorted([3, 1, 2], (a, b) -> a - b)`, "key:"},
		{"comparison function", compare + `sorted([3, 1, 2], by_two)`, "key:"},
		{"comparison in sort", "l = [3, 1, 2]\nl.sort((a, b) -> a - b)", "key:"},
		{"no function", `sorted([3, 1, 2], key: "name")`, "requires callable"},
		{"error in the key", `sorted([1, 0], key: (a) -> 1 / a)`, "division by zero"},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRuntime().Execute(tt.code)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	t.Run("the key is called once per item", func(t *testing.T) {
		calls := 0
		rt := NewRuntime()
		rt.RegisterBuiltin("counted", func(args []evaluator.Value, _ map[string]evaluator.Value) (evaluator.Value, error) {
			calls++
			return args[0], nil
		})
		_, err := rt.Execute(`sorted([5, 3, 4, 1, 2], key: counted)`)
		require.NoError(t, err)
		assert.Equal(t, 5, calls)
	})
}

// A builtin the host registers is there after each resume, in the runtime that
// paused and in a new one, under its own name and under a second one.
func TestHostBuiltinsSurviveCheckpoints(t *testing.T) {
	src := "again = double\npause(\"one\")\na = double(1)\npause(\"two\")\n[a, double(2), again(3)]\n"
	double := func(args []evaluator.Value, _ map[string]evaluator.Value) (evaluator.Value, error) {
		return &evaluator.IntValue{Value: 2 * args[0].(*evaluator.IntValue).Value}, nil
	}
	register := map[string]func() *Runtime{
		"on the runtime": func() *Runtime {
			rt := NewRuntime()
			rt.RegisterBuiltin("double", double)
			return rt
		},
		"on its context": func() *Runtime {
			ctx := evaluator.NewContext()
			ctx.RegisterBuiltin("double", double)
			return NewRuntimeWithContext(ctx)
		},
	}
	for name, newRuntime := range register {
		for _, fresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, new runtime %v", name, fresh), func(t *testing.T) {
				dir := t.TempDir()
				rt := newRuntime()
				rt.SetCheckpointDir(dir)
				_, path, err := rt.ExecuteWithCheckpoints(src)
				require.NoError(t, err)

				var result Value
				for pauses := 1; path != ""; pauses++ {
					require.LessOrEqual(t, pauses, 2)
					if fresh {
						rt = newRuntime()
						rt.SetCheckpointDir(dir)
						program, err := rt.Parse(src)
						require.NoError(t, err)
						rt.SetCurrentProgram(program, src)
					}
					result, path, err = rt.ResumeFromCheckpoint(path)
					require.NoError(t, err)
				}
				assert.Equal(t, "[2, 4, 6]", result.String())
			})
		}
	}
}

// Of a builtin and a service with one name the one registered last holds,
// before a pause and after it.
func TestLastRegistrationHoldsAfterAResume(t *testing.T) {
	builtin := func([]evaluator.Value, map[string]evaluator.Value) (evaluator.Value, error) {
		return &evaluator.IntValue{Value: 7}, nil
	}
	tests := map[string]struct {
		src, want string
		register  func(*Runtime)
	}{
		"builtin over the default service": {"a = llm()\npause(\"one\")\n[a, llm()]\n", "[7, 7]", func(rt *Runtime) {
			rt.RegisterBuiltin("llm", builtin)
		}},
		"service over a builtin": {"a = both.x()\npause(\"one\")\n[a, both.x()]\n", "[1, 1]", func(rt *Runtime) {
			rt.RegisterBuiltin("both", builtin)
			rt.RegisterService("both", &countingService{})
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			start := func() *Runtime {
				rt := NewRuntime()
				tt.register(rt)
				rt.SetCheckpointDir(dir)
				return rt
			}
			_, path, err := start().ExecuteWithCheckpoints(tt.src)
			require.NoError(t, err)
			require.NotEmpty(t, path)

			rt := start()
			program, err := rt.Parse(tt.src)
			require.NoError(t, err)
			rt.SetCurrentProgram(program, tt.src)
			result, _, err := rt.ResumeFromCheckpoint(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result.String())
		})
	}
}
