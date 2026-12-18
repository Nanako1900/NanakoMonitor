//go:build !linux

package agent

import "os"

func defaultStatfs(_ string) (MountStat, error) {
	return MountStat{}, os.ErrInvalid
}
