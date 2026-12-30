# Parent declares test

```spindle-run
type = "feat"
slug = "parent-test"
```

## Task 1: Parent with test

```spindle-task
id = "1"
test = "make test"
```

### Task 1.1: Leaf

```spindle-task
id = "1.1"
files = ["a.go"]
test = "make test"
```
