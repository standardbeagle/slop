# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.5.1] - 2026-12-29

### Fixed

- A script can resume inside a builtin of the host that loads a list or map for its function, such as one that updates a stored value. It was refused, as the list or map is a new one each time.
- `Runtime.Inspect` gives the line of every calling function. It was 0 when the call was a statement of its own.

## [0.5.0] - 2026-12-28

### Added

- A script can stop anywhere and go on later, also inside loops, functions, `try`, `match`, pipelines and the callbacks of builtins such as `map`. `Runtime.ExecuteResumable` stops at breakpoints (with a condition if you like), at `pause`, at errors the script does not catch and when the Go context ends. `Runtime.Resume` goes on in a new runtime, after a failed call only when told to make it again or given its result; `Runtime.Inspect` shows the running functions and their variables. `Execute`, `ExecuteWithCheckpoints` and `slop resume` work as before.

### Changed

- Named arguments, and the named values of `emit`, are evaluated in the order of their names. The order changed from run to run.

### Fixed

- `xs[a:b]` takes the length of the list after `a` and `b` are evaluated. A function in them that made the list shorter crashed the host.
- A `for` loop over an empty list the Go host made without items ends at once; it went on without end.
- `sorted(list, key)` and `list.sort(key)` sort by the key function, given as the argument or as `key:`; both ignored it without a word. `list.sort` takes `reverse: true` too. A function of two items (a comparison) is refused.
- Errors name the right column. After the first line it was one too low, and so it was for a `===SOURCE: ...===` header anywhere. Checkpoints saved by an older version still resume; an older version does not find the lambdas in a checkpoint saved by this one.
- A lambda or function in a variable works after `slop resume` wherever it was made. It came back without its body when it was written as a `key: value` argument or in a pipeline, `match`, set, `emit`, comprehension or default value, and always after a second pause; one made inside a function or a loop came back without the variables it was made with. What cannot be restored, for example because the script in the checkpoint was changed above the lambda, is now an error at resume.
- After `slop resume`, a builtin or service under a second name (`biggest = max`) or handed to a function is still there, and of two functions with one name the right one runs. The method of a value kept in a variable (`up = "a".upper`) is refused when the checkpoint is saved; it was left out without a word.
- A byte that is not UTF-8 no longer takes the two characters after it along.
- A builtin the Go host registers is still there after a resume; it was undefined, and one under a second name stopped the resume.
- A checkpoint never replaces another one. Two pauses within one second wrote the same file; the second is now `<time>_002.json`.
- A script with a byte that is not UTF-8 resumes from its checkpoint; `slop resume` said the script had been modified.
- A NUL byte in a script is an error that names its line. The script ended there without a word and reported success.
- When the Go host registers a builtin and a service under one name, the last one holds after a resume too, and `Services()` no longer lists a service that a builtin replaced.

## [0.4.2] - 2026-12-26

### Added

- List and map comprehensions, as the specification describes them: `[x * 2 for x in items if x > 0]` and `{k: v for k, v in pairs}`. With one variable a map can be made from any list: `{u.id: u for u in users}`. Their rounds count against the script's limits.
- Lists, maps, sets, comprehensions, indexes and expressions in parentheses can be written over several lines, with comments between them and a comma after the last item. Only the arguments of a call could, and not with the closing parenthesis on an indented line. The arms of a `match` inside brackets keep their indentation.

### Fixed

- `for` and `list` go through a text by its characters. With a letter outside ASCII in it they gave empty values between the characters.

## [0.4.1] - 2026-12-26

### Fixed

- `MaxDuration` holds for every script: it is checked at each call of a function or lambda and each callback of a builtin such as `map`, not only in `for` loops and service calls. A function that calls itself twice ran on past it.
- The limits of a script cover the bodies of its modules too.
- Recursion through deeply nested expressions ends with an error; the call depth alone did not bound the stack.
- Maps returned by `json_parse`, `merge`, `dict`, `copy` and `group` print with their content instead of as `{}`, can be looped over, and keep it in a checkpoint. `keys`, `values`, `items` and `list` give the keys in the order of the map.
- `take`, `drop`, `chunk` and `window` work in a pipe, as documented: `[1, 2, 3] | take(2)`. The number may still come first.
- `json_parse` and the `json` pattern of `match` keep whole numbers exact up to the size of an int; from 2^53 on they were rounded.
- Each runtime has a random generator of its own. All scripts of a process shared one without a lock, so `random_seed` in one changed the others, and two at once raced.
- `store_set` and the other `store_` functions are safe for scripts that run side by side; two writing at once could end the process.
- Printing and converting values is bounded: what is nested more than 10000 levels deep, or inside of itself, shows as `[...]` or `{...}`, and `json_stringify`, `flatten` and calls to MCP tools refuse it with an error.

## [0.2.0] - 2026-01-15

### Added

- **External Service API**: New public types for implementing custom services:
  - `Service` interface for creating services callable from SLOP scripts
  - `RegisterExternalService()` method on Runtime for registering custom services
  - `Value` type aliases for all SLOP value types (StringValue, NumberValue, etc.)
  - `ValueToGo()` and `GoToValue()` conversion functions
  - Constructor functions: `NewStringValue()`, `NewNumberValue()`, `NewListValue()`, etc.

This enables external packages to create custom services that integrate with the SLOP runtime,
allowing SLOP scripts to call external functionality via `service_name.method(args...)` syntax.

Example:
```go
type MyService struct{}

func (s *MyService) Call(method string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
    // Handle method calls
    return slop.NewStringValue("result"), nil
}

rt := slop.NewRuntime()
rt.RegisterExternalService("myservice", &MyService{})
```

```slop
result = myservice.method(arg: "value")
emit result
```

## [0.1.2] - 2026-01-14

### Added

- Checkpoint/resume functionality for long-running SLOP scripts
- JSON schema for checkpoint format

## [0.1.1] - 2026-01-10

### Fixed

- Include cmd and pkg directories in repository

### Changed

- Renamed module to github.com/standardbeagle/slop

## [0.1.0] - 2026-01-09

### Added

- Initial release of SLOP language
- Core language features: variables, functions, loops, conditionals
- Built-in functions for string, list, and map operations
- LLM integration via `llm.call()`
- MCP server integration via `ConnectMCP()`
- Safety features: execution limits, timeouts
- Testing framework with script-based tests
- Chat application example

[0.2.0]: https://github.com/standardbeagle/slop/releases/tag/v0.2.0
[0.1.2]: https://github.com/standardbeagle/slop/releases/tag/v0.1.2
[0.1.1]: https://github.com/standardbeagle/slop/releases/tag/v0.1.1
[0.1.0]: https://github.com/standardbeagle/slop/releases/tag/v0.1.0
