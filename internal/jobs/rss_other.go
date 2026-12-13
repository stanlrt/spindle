//go:build !linux && !darwin

package jobs

// treeRSSKB reports no measurement on this OS; the supervisor then records
// only the child's own peak, where the OS reports one.
func treeRSSKB(pid, pgid int) (int64, error) {
	return 0, nil
}
