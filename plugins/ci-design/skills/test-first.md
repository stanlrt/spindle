# Test-First Contract

Define verifiable success criteria before writing implementation code.

1. **Specify observable contracts first:** turn each requirement, boundary condition, and error/recovery path into an executable check or structured acceptance criterion before editing production files.
2. **Prove each check can fail (negative control):** run the new check against the unmodified system and verify it fails for the *expected missing behavior* — never accept a check you have only seen pass.
3. **Implement the minimal conforming change:** write clean production code to satisfy the contract without coupling checks to private implementation details that block refactoring.
4. **Verify breadth and parity:** cover empty, malformed, concurrent, and recovery cases where applicable, then confirm both fast inner-loop checks (`edited`/`affected`) and landing-parity checks (`full`) pass.
