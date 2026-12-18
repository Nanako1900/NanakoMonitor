//go:build linux

package agent

import (
	"errors"
	"syscall"
)

func defaultStatfs(mountpoint string) (MountStat, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(mountpoint, &st); err != nil {
		return MountStat{}, err
	}
	isDir := (st.Mode & syscall.S_IFMT) == syscall.S_IFDIR

	var fs syscall.Statfs_t
	if err := syscall.Statfs(mountpoint, &fs); err != nil {
		return MountStat{}, err
	}

	unit := fs.Frsize
	if unit <= 0 {
		unit = fs.Bsize
	}
	if unit <= 0 {
		return MountStat{}, errors.New("statfs returned non-positive block size")
	}

	return MountStat{
		DevID:     uint64(st.Dev),
		IsDir:     isDir,
		Blocks:    fs.Blocks,
		Bfree:     fs.Bfree,
		BlockSize: uint64(unit),
	}, nil
}
