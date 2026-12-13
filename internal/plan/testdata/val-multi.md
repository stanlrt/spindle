# Several problems

```spindle-run
type = "feat"
slug = "several"
```

## Task 1: Parent

```spindle-task
id = "1"
```

### Task 1.1: Middle

```spindle-task
id = "1.1"
```

#### Task 1.1.1: Deep leaf

```spindle-task
id = "1.1.1"
files = ["deep.go"]
produces = ["related theme"]
test = "make test"
```

## Task 2: Shared A

```spindle-task
id = "2"
files = ["shared.go"]
test = "make test"
```

## Task 3: Shared B

```spindle-task
id = "3"
files = ["shared.go"]
test = "make test"
```
