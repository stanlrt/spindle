# Parent declares risk

```spindle-run
type = "feat"
slug = "parent-risk"
```

## Task 1: Parent with risk

```spindle-task
id = "1"
risk = ["security"]
```

### Task 1.1: Leaf

```spindle-task
id = "1.1"
files = ["a.go"]
test = "make test"
```
