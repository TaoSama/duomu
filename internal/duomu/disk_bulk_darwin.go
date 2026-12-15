package duomu

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	diskBulkBufferSize = 32 * 1024
	diskBulkCommon     = unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_NAME | unix.ATTR_CMN_DEVID |
		unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME | unix.ATTR_CMN_FLAGS | unix.ATTR_CMN_FILEID
	diskBulkFile = unix.ATTR_FILE_LINKCOUNT | unix.ATTR_FILE_ALLOCSIZE

	// The packed 64-bit Darwin ABI uses 4-byte field alignment. Each
	// record starts with its length and the five returned-attribute masks.
	diskBulkErrorOffset  = 4 + 5*4
	diskBulkNameOffset   = diskBulkErrorOffset + 4
	diskBulkDeviceOffset = diskBulkNameOffset + 8
	diskBulkTypeOffset   = diskBulkDeviceOffset + 4
	diskBulkMtimeOffset  = diskBulkTypeOffset + 4
	diskBulkFlagsOffset  = diskBulkMtimeOffset + 16
	diskBulkInodeOffset  = diskBulkFlagsOffset + 4
	diskBulkLinksOffset  = diskBulkInodeOffset + 8
	diskBulkAllocOffset  = diskBulkLinksOffset + 4
	diskBulkFixedSize    = diskBulkAllocOffset + 8
	diskBulkVreg         = 1 // VREG in Darwin's sys/vnode.h.
)

// readDiskBulk advances a directory descriptor reserved for bulk reads.
// Releases are built without cgo, and x/sys/unix has no wrapper for this call.
func readDiskBulk(fd int, buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, unix.EINVAL
	}
	attrs := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  diskBulkCommon | unix.ATTR_CMN_ERROR,
		Fileattr:    diskBulkFile,
	}
	for {
		count, _, errno := syscall.Syscall6(unix.SYS_GETATTRLISTBULK, uintptr(fd),
			uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
			unix.FSOPT_PACK_INVAL_ATTRS, 0)
		switch errno {
		case 0:
			return int(count), nil
		case unix.EINTR:
			continue
		default:
			return 0, errno
		}
	}
}

// nextDiskBulk extracts one name and, for ordinary files with all requested
// metadata, the fields that the walker reads from stat. Other entries retain
// their names so the walker can use fstatat.
func nextDiskBulk(buf []byte) (name string, info unix.Stat_t, valid bool, rest []byte, err error) {
	order := binary.NativeEndian
	if len(buf) < diskBulkDeviceOffset {
		return "", info, false, nil, errors.New("short getattrlistbulk record")
	}
	size := int(order.Uint32(buf))
	if size < diskBulkDeviceOffset || size > len(buf) {
		return "", info, false, nil, errors.New("invalid getattrlistbulk record length")
	}
	record, rest := buf[:size], buf[size:]
	common := order.Uint32(record[4:])
	start := diskBulkNameOffset + int(int32(order.Uint32(record[diskBulkNameOffset:])))
	length := int(order.Uint32(record[diskBulkNameOffset+4:]))
	if common&unix.ATTR_CMN_NAME == 0 || start < diskBulkDeviceOffset ||
		start > size || length < 2 || length > size-start {
		return "", info, false, nil, errors.New("invalid getattrlistbulk name reference")
	}
	rawName := record[start : start+length-1]
	if record[start+length-1] != 0 || bytes.IndexByte(rawName, 0) >= 0 || bytes.IndexByte(rawName, '/') >= 0 ||
		bytes.Equal(rawName, []byte(".")) || bytes.Equal(rawName, []byte("..")) {
		return "", info, false, nil, errors.New("invalid getattrlistbulk name")
	}
	name = string(rawName)

	const fileMaskOffset = 4 + 3*4
	if start < diskBulkFixedSize || common&diskBulkCommon != diskBulkCommon ||
		order.Uint32(record[diskBulkErrorOffset:]) != 0 ||
		order.Uint32(record[diskBulkTypeOffset:]) != diskBulkVreg ||
		order.Uint32(record[fileMaskOffset:])&diskBulkFile != diskBulkFile {
		return name, info, false, rest, nil
	}
	flags := order.Uint32(record[diskBulkFlagsOffset:])
	if flags&(unix.SF_FIRMLINK|unix.SF_DATALESS|unix.UF_COMPRESSED) != 0 {
		return name, info, false, rest, nil
	}
	alloc := order.Uint64(record[diskBulkAllocOffset:])
	links := order.Uint32(record[diskBulkLinksOffset:])
	inode := order.Uint64(record[diskBulkInodeOffset:])
	if alloc > math.MaxInt64 || links == 0 || inode == 0 {
		return name, info, false, rest, nil
	}
	info.Dev = int32(order.Uint32(record[diskBulkDeviceOffset:]))
	info.Mode = unix.S_IFREG
	info.Ino = inode
	info.Nlink = uint16(min(links, math.MaxUint16))
	// Darwin stat uses the same total allocation, rounded up to 512-byte blocks.
	info.Blocks = int64((alloc + 511) / 512)
	info.Mtim.Sec = int64(order.Uint64(record[diskBulkMtimeOffset:]))
	return name, info, true, rest, nil
}
