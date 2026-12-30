# Fixture: collide-cross-layer

```spindle-run
type = "feat"
slug = "collide-cross-layer"
```

## Task 1: Parent 1

```spindle-task
id = "1"
```

### Task 1.1: Leaf 1.1

```spindle-task
id = "1.1"
files = ["x.go"]
produces = ["pkg.X"]
test = "go test ./internal/batches/"
```

### Task 1.2: Leaf 1.2

```spindle-task
id = "1.2"
files = ["y.go"]
test = "go test ./internal/batches/"
```

## Task 2: Parent 2

```spindle-task
id = "2"
```

### Task 2.1: Leaf 2.1

```spindle-task
id = "2.1"
files = ["x.go"]
consumes = ["pkg.X"]
test = "go test ./internal/batches/"
```
