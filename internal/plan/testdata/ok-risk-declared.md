# Risk key forms

```spindle-run
type = "feat"
slug = "risk-declared"
```

## Task 1: Empty risk in a long fence

````spindle-task
id = "1"
files = ["a.go"]
test = "make test"
risk = []
````

## Task 2: Empty risk in a tilde fence

~~~spindle-task
id = "2"
files = ["b.go"]
test = "make test"
risk = []
~~~

## Task 3: No risk key

```spindle-task
id = "3"
files = ["c.go"]
test = "make test"
```
