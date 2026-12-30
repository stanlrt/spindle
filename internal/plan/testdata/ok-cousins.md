# Cousins may share a file

```spindle-run
type = "feat"
slug = "cousins"
```

## Task 1: Parent one

```spindle-task
id = "1"
```

### Task 1.1: Leaf under one

```spindle-task
id = "1.1"
files = ["x.go"]
test = "make test"
```

## Task 2: Parent two

```spindle-task
id = "2"
```

### Task 2.1: Leaf under two

```spindle-task
id = "2.1"
files = ["x.go"]
test = "make test"
```
