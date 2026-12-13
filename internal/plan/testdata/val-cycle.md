# Cycle

```spindle-run
type = "feat"
slug = "cycle"
```

## Task 1: Needs b

```spindle-task
id = "1"
files = ["a.go"]
produces = ["a.A"]
consumes = ["a.B"]
test = "make test"
```

## Task 2: Needs a

```spindle-task
id = "2"
files = ["b.go"]
produces = ["a.B"]
consumes = ["a.A"]
test = "make test"
```
