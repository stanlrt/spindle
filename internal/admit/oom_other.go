//go:build !linux

package admit

// oomThreshold has no out-of-memory killer to find off Linux: earlyoom is
// Linux-only, and other killers are not modelled. Users set [machine]
// min_free_mb instead.
func oomThreshold(root string) (threshold, bool) {
	return threshold{}, false
}
