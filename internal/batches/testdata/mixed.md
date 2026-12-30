# Fixture: mixed

```spindle-run
type = "feat"
slug = "mixed"
```

## Task 1: Parent 1

```spindle-task
id = "1"
```

### Task 1.1: Leaf 1.1

```spindle-task
id = "1.1"
files = ["a.go", "b.go"]
produces = ["pkg.A"]
test = "go test ./internal/batches/"
```

### Task 1.2: Leaf 1.2

```spindle-task
id = "1.2"
files = ["c.go"]
test = "go test ./internal/batches/"
```

## Task 2: Parent 2

```spindle-task
id = "2"
```

### Task 2.1: Leaf 2.1

```spindle-task
id = "2.1"
files = ["a.go"]
test = "go test ./internal/batches/"
```

### Task 2.2: Leaf 2.2

```spindle-task
id = "2.2"
files = ["d.go"]
test = "go test ./internal/batches/"
```

### Task 2.3: Leaf 2.3

```spindle-task
id = "2.3"
files = ["e.go"]
consumes = ["pkg.A"]
test = "go test ./internal/batches/"
```

### Task 2.4: Leaf 2.4

```spindle-task
id = "2.4"
files = ["c.go"]
test = "go test ./internal/batches/"
```
