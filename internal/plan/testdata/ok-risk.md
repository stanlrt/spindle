# Risk tags

```spindle-run
type = "feat"
slug = "risk-tags"
```

## Task 1: Tagged leaf

```spindle-task
id = "1"
files = ["a.go"]
test = "make test"
risk = ["concurrency", "security"]
```

## Task 2: Untagged leaf

```spindle-task
id = "2"
files = ["b.go"]
test = "make test"
```
