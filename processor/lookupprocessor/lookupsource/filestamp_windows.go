// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package lookupsource // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileID is the volume serial number and file index, the pair os.SameFile
// compares on Windows.
type fileID struct {
	volume, indexHigh, indexLow uint32
}

func (a fileID) same(b fileID) bool { return a == b }

// fileBasicInfo mirrors FILE_BASIC_INFO, which x/sys/windows does not define.
type fileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

// unixEpochFiletime is 1970-01-01 in 100-nanosecond intervals since 1601-01-01.
const unixEpochFiletime = 116444736000000000

// statStamp reads the identity, size, and times through one handle, since the
// change time is only available from an open file.
func statStamp(path string) (stamp fileStamp, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileStamp{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	// Attribute-only opens skip sharing checks.
	h, err := windows.CreateFile(p, 0, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fileStamp{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	defer func() {
		if closeErr := windows.CloseHandle(h); closeErr != nil && err == nil {
			stamp, err = fileStamp{}, &os.PathError{Op: "close", Path: path, Err: closeErr}
		}
	}()

	var fi windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &fi); err != nil {
		return fileStamp{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	stamp = fileStamp{
		id:      fileID{volume: fi.VolumeSerialNumber, indexHigh: fi.FileIndexHigh, indexLow: fi.FileIndexLow},
		size:    int64(fi.FileSizeHigh)<<32 | int64(fi.FileSizeLow),
		modTime: time.Unix(0, fi.LastWriteTime.Nanoseconds()),
	}

	// FAT and exFAT do not keep a change time and report zero.
	var basic fileBasicInfo
	err = windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	if err == nil && basic.ChangeTime != 0 {
		stamp.changeTime = time.Unix(0, (basic.ChangeTime-unixEpochFiletime)*100)
		stamp.complete = true
	}
	return stamp, nil
}
