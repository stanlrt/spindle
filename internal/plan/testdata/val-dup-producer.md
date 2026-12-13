# Symbol produced twice

```spindle-run
type = "feat"
slug = "dup-producer"
```

## Task 1: First producer

```spindle-task
id = "1"
files = ["a.go"]
produces = ["core.Thing"]
test = "make test"
```

## Task 2: Second producer

```spindle-task
id = "2"
files = ["b.go"]
produces = ["core.Thing"]
test = "make test"
```
