package jobs

import (
	"errors"
	"fmt"
)

// ErrDiskUnsupported is returned by FreeDisk where this OS has no free-space
// check; callers skip the check.
var ErrDiskUnsupported = errors.New("disk check unsupported")

const mib = 1 << 20

// DefaultMinFreeDiskMB is the free-disk floor in MiB when the user file does
// not set machine.min_free_disk_mb.
const DefaultMinFreeDiskMB = 2048

// floorDefault is the floor source of a floor that no user config file sets.
const floorDefault = "default"

// floorError is a config error from DiskFloor. diskGate refuses a job on it;
// a FreeDisk error only warns.
type floorError struct{ err error }

func (e floorError) Error() string { return e.err.Error() }

func (e floorError) Unwrap() error { return e.err }

// DiskFloor returns the free-disk floor in MiB and its source: the user
// config file that sets machine.min_free_disk_mb, or floorDefault.
func (o *Options) DiskFloor() (mb int, source string, err error) {
	if o.UserMinFreeDiskMB == nil {
		return DefaultMinFreeDiskMB, floorDefault, nil
	}
	mb, set, path, err := o.UserMinFreeDiskMB()
	if err != nil {
		return 0, "", err
	}
	if !set {
		return DefaultMinFreeDiskMB, floorDefault, nil
	}
	return mb, path, nil
}

// Disk is the free space of the file system that holds a directory, against
// the floor.
type Disk struct {
	Mount       string // mount point of the file system
	FreeBytes   uint64 // bytes available to an unprivileged user
	FloorMB     int
	FloorSource string // floorDefault or the user config file
}

// FreeMB is the free space in whole MiB, rounded down.
func (d Disk) FreeMB() uint64 { return d.FreeBytes / mib }

// Below reports whether the free space is under the floor. Free space exactly
// at the floor is allowed.
func (d Disk) Below() bool { return d.FreeBytes < uint64(d.FloorMB)*mib }

// Refusal is the message `spindle run` prints when it refuses a job.
func (d Disk) Refusal() string {
	return fmt.Sprintf("disk %s has %d MiB free, below the floor of %d MiB (%s); free space on %s, or lower machine.min_free_disk_mb in the user config, then rerun",
		d.Mount, d.FreeMB(), d.FloorMB, floorSourceText(d.FloorSource), d.Mount)
}

// Summary is the doctor line for d.
func (d Disk) Summary() string {
	return fmt.Sprintf("disk %s has %d MiB free, floor %d MiB (%s)", d.Mount, d.FreeMB(), d.FloorMB, floorSourceText(d.FloorSource))
}

func floorSourceText(source string) string {
	if source == floorDefault {
		return "default"
	}
	return "set in " + source
}

// CheckDisk measures the file system that holds dir against the floor.
// Errors: a floorError for a config error from DiskFloor, or the FreeDisk
// error (ErrDiskUnsupported or the statfs error); with a FreeDisk error the
// floor fields are still set.
func (o *Options) CheckDisk(dir string) (Disk, error) {
	floor, source, err := o.DiskFloor()
	if err != nil {
		return Disk{}, floorError{err}
	}
	d := Disk{FloorMB: floor, FloorSource: source}
	mount, free, err := FreeDisk(dir)
	if err != nil {
		return d, err
	}
	d.Mount, d.FreeBytes = mount, free
	return d, nil
}

// diskGate is the disk check of `spindle run` for a job that starts in dir.
// refuse is the refusal message when the job must not start. warn is a
// warning when the check could not run (statfs failed); the job still
// starts. A config error refuses too. Where the OS has no check, both are
// empty.
func (o *Options) diskGate(dir string) (refuse, warn string) {
	d, err := o.CheckDisk(dir)
	var fe floorError
	switch {
	case errors.As(err, &fe):
		return err.Error() + "; fix machine.min_free_disk_mb in the user config, then rerun", ""
	case errors.Is(err, ErrDiskUnsupported):
		return "", ""
	case err != nil:
		return "", fmt.Sprintf("disk check skipped: %v", err)
	}
	if d.Below() {
		return d.Refusal(), ""
	}
	return "", ""
}
