package testutil

import "regexp"

// BannedNames matches product, harness and model names and stack commands
// that shipped skill and template text must not contain.
var BannedNames = regexp.MustCompile(`(?i)\b(superpowers|claude|codex|gemini|antigravity|copilot|opencode|pytest|jest|vitest|npm|react|django|haiku|sonnet|opus|gpt-[0-9.]+|go test|cargo|AskUserQuestion)\b`)

// ArgDigit matches $<digit>, which harnesses substitute in skill text.
var ArgDigit = regexp.MustCompile(`\$[0-9]`)
