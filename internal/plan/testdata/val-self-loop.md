# Self loop

```spindle-run
type = "feat"
slug = "self-loop"
```

## Task 1: Consumes own product

```spindle-task
id = "1"
files = ["a.go"]
produces = ["a.A"]
consumes = ["a.A"]
test = "make test"
```
