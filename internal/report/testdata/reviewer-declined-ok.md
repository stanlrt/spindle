+++
status = "fail"

[[finding]]
id = "F-1"
severity = "critical"
path = "internal/report/report.go"
summary = "nil dereference"

[[declined]]
path = "internal/report/report_test.go"
reason = "outside the reviewed diff"
+++
