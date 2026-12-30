// Package task reads the files of tasks, places the open tasks in a graph and
// checks the reports of builders and reviewers. It is pure: it gets bytes and
// lists of paths, and never reads a repository or a clock.
package task

import "github.com/stanlrt/spindle/internal/tomlread"

// Problem is one broken rule and the way out of it.
type Problem = tomlread.Problem
