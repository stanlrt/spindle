# Engine core plan

Preamble prose.

```spindle-run
type = "feat"
slug = "engine-core"
```

## Task 1: Core types

Parent prose.

```spindle-task
id = "1"
integration_test = "go test ./internal/core/"
```

### Task 1.1: Symbols

```spindle-task
id = "1.1"
```

#### Task 1.1.1: Role type

```spindle-task
id = "1.1.1"
files = ["internal/core/role.go", "internal/core/role_test.go"]
produces = ["core.Role"]
consumes = ["model.ChangeType"]
test = "go test ./internal/core/"
```

#### Task 1.1.2: Role check

```spindle-task
id = "1.1.2"
files = ["internal/core/check.go"]
produces = ["core.Check"]
consumes = ["core.Role"]
test = "go test ./internal/core/"
```

### Task 1.2: Store

```spindle-task
id = "1.2"
files = ["internal/store/store.go"]
produces = ["store.Open"]
consumes = ["core.Check"]
open_questions = ["Which store backend?"]
test = "go test ./internal/store/"
```

## Task 2: Wiring

```spindle-task
id = "2"
files = ["internal/wire/wire.go"]
consumes = ["store.Open"]
test = "go test ./internal/wire/"
```
