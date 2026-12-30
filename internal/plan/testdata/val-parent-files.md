# Parent declares files

```spindle-run
type = "feat"
slug = "parent-files"
```

## Task 1: Parent with files

```spindle-task
id = "1"
files = ["a.go"]
```

### Task 1.1: Leaf

```spindle-task
id = "1.1"
files = ["b.go"]
test = "make test"
```
