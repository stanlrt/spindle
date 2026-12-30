package trunk

import "testing"

func killHelper(t *testing.T, _ string) { t.Skip("needs signals") }
