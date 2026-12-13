# Nested siblings share a file

```spindle-run
type = "feat"
slug = "nested-sibling"
```

## Task 1: Parent

```spindle-task
id = "1"
```

### Task 1.1: First

```spindle-task
id = "1.1"
files = ["x.go"]
test = "make test"
```

### Task 1.2: Second

```spindle-task
id = "1.2"
files = ["x.go"]
test = "make test"
```
