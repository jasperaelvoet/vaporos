package userapps

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
)

// sniffed is what an archive's first bytes say: its extension, checked,
// and for an .iso whether it has a UDF side (NSR02 or NSR03).
type sniffed struct {
	ext string
	nsr bool
}

const (
	sniffHead = 64 << 10
	isoSector = 2048
)

// sniff checks that the archive f (size bytes) is what its extension
// says, in one file (multi-part otherwise), and no mtree text, which
// libarchive would follow to files outside it (bad-archive), nor an .iso
// that starts as text or a stream a filter reads, which could hide it.
// An .iso without an ISO 9660 tree is udf-disc when it is UDF, else
// bad-archive.
func sniff(f *os.File, size int64, ext string) (sniffed, error) {
	head := make([]byte, min(size, sniffHead))
	if _, err := f.ReadAt(head, 0); err != nil && err != io.EOF {
		return sniffed{}, jobFail(ErrUnpackFailed, "reading the archive: %v", err)
	}
	if bytes.Contains(head[:min(len(head), 32<<10)], []byte("#mtree")) {
		return sniffed{}, jobFail(ErrBadArchive, "the archive holds mtree text")
	}
	s := sniffed{ext: ext}
	switch ext {
	case ".zip":
		if !bytes.HasPrefix(head, []byte("PK\x03\x04")) && !bytes.HasPrefix(head, []byte("PK\x05\x06")) {
			return s, jobFail(ErrBadArchive, "not a zip")
		}
		if zipSpans(f, size) {
			return s, jobFail(ErrMultiPart, "a zip in several files")
		}
	case ".7z":
		if !bytes.HasPrefix(head, []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}) || len(head) < 32 {
			return s, jobFail(ErrBadArchive, "not a 7z")
		}
		off, n := binary.LittleEndian.Uint64(head[12:20]), binary.LittleEndian.Uint64(head[20:28])
		if off > uint64(size) || n > uint64(size) || 32+off+n > uint64(size) {
			return s, jobFail(ErrMultiPart, "a 7z whose header lies past its end: one of several files")
		}
	case ".rar":
		volume, ok := rarVolume(head)
		if !ok {
			return s, jobFail(ErrBadArchive, "not a rar")
		}
		if volume {
			return s, jobFail(ErrMultiPart, "a rar volume")
		}
	case ".iso":
		// An image's system area is free-form, and libarchive reads a
		// compressed or encoded stream, or text, at its start before it
		// looks for ISO 9660: mtree there names other files to pack.
		if filtered(head) {
			return s, jobFail(ErrBadArchive, "an .iso that starts as a compressed or encoded stream")
		}
		if startsWithText(head[:min(len(head), 32<<10)]) {
			return s, jobFail(ErrBadArchive, "an .iso that starts as text")
		}
		iso, nsr := isoKind(head)
		s.nsr = nsr
		switch {
		case iso:
		case nsr:
			return s, jobFail(ErrUDFDisc, "a UDF disc image without an ISO 9660 tree")
		default:
			return s, jobFail(ErrBadArchive, "not an ISO 9660 disc image")
		}
	default:
		return s, jobFail(ErrBadArchive, "%q is no archive", ext)
	}
	return s, nil
}

// filterMagic are the first bytes of the streams libarchive's filters
// take (archive_read_support_filter_all): gzip, compress, bzip2, xz,
// lzma, zstd, lz4 and its legacy frame, lzip, lzop, lrzip, grzip, rpm,
// uuencode and base64.
var filterMagic = [][]byte{
	{0x1F, 0x8B}, {0x1F, 0x9D}, []byte("BZh"), {0xFD, '7', 'z', 'X', 'Z', 0x00}, {0x5D, 0x00, 0x00},
	{0x28, 0xB5, 0x2F, 0xFD}, {0x04, 0x22, 0x4D, 0x18}, {0x02, 0x21, 0x4C, 0x18}, []byte("LZIP"),
	{0x89, 'L', 'Z', 'O', 0x00, 0x0D, 0x0A, 0x1A, 0x0A}, []byte("LRZI"), []byte("GRZipII"),
	{0xED, 0xAB, 0xEE, 0xDB}, []byte("begin "), []byte("begin-base64 "),
}

// filtered reports whether head starts as a stream one of libarchive's
// filters reads.
func filtered(head []byte) bool {
	for _, m := range filterMagic {
		if bytes.HasPrefix(head, m) {
			return true
		}
	}
	return false
}

// startsWithText reports whether head's first line (up to its first
// newline, or all of head without one) is printable ASCII, tabs and
// carriage returns only, an empty line included: what libarchive's mtree
// reader takes, and no image's system area (zeros, boot code or a
// partition map) starts with.
func startsWithText(head []byte) bool {
	line := head
	if i := bytes.IndexByte(head, '\n'); i >= 0 {
		line = head[:i]
	}
	for _, c := range line {
		if (c < 0x20 || c > 0x7E) && c != '\t' && c != '\r' {
			return false
		}
	}
	return true
}

// zipSpans reads a zip's end of central directory: a disk number other
// than 0, or a zip64 locator counting more than one disk, is a zip in
// several files.
func zipSpans(f *os.File, size int64) bool {
	n := min(size, 65535+22+20)
	tail := make([]byte, n)
	if _, err := f.ReadAt(tail, size-n); err != nil && err != io.EOF {
		return false
	}
	i := bytes.LastIndex(tail, []byte("PK\x05\x06"))
	if i < 0 || i+22 > len(tail) {
		return false
	}
	disk, cdDisk := binary.LittleEndian.Uint16(tail[i+4:]), binary.LittleEndian.Uint16(tail[i+6:])
	if disk == 0xFFFF || cdDisk == 0xFFFF {
		if j := i - 20; j >= 0 && bytes.HasPrefix(tail[j:], []byte("PK\x06\x07")) {
			return binary.LittleEndian.Uint32(tail[j+16:]) > 1
		}
		return false
	}
	return disk != 0 || cdDisk != 0
}

// rarVolume reads a rar's main header: ok when it is a RAR4 or RAR5
// archive, volume when its volume flag is set.
func rarVolume(head []byte) (volume, ok bool) {
	switch {
	case bytes.HasPrefix(head, []byte("Rar!\x1A\x07\x01\x00")):
		p := head[8:]
		if len(p) < 4 {
			return false, true
		}
		p = p[4:] // the header's CRC32
		var fields [4]uint64
		for i := range 3 { // size, type, flags
			v, n := binary.Uvarint(p)
			if n <= 0 {
				return false, true
			}
			fields[i], p = v, p[n:]
		}
		if fields[1] != 1 { // not the main archive header: an encrypted one
			return false, true
		}
		for _, bit := range []uint64{0x1, 0x2} { // extra area, data area
			if fields[2]&bit != 0 {
				_, n := binary.Uvarint(p)
				if n <= 0 {
					return false, true
				}
				p = p[n:]
			}
		}
		flags, n := binary.Uvarint(p)
		return n > 0 && flags&0x1 != 0, true
	case bytes.HasPrefix(head, []byte("Rar!\x1A\x07\x00")):
		p := head[7:]
		if len(p) < 7 || p[2] != 0x73 {
			return false, true
		}
		return binary.LittleEndian.Uint16(p[3:5])&0x1 != 0, true
	}
	return false, false
}

// isoKind reads the volume descriptors in sectors 16 to 31: iso when one
// is a primary ISO 9660 one, nsr when a UDF recognition sequence (BEA01
// then NSR02 or NSR03) is there too.
func isoKind(head []byte) (iso, nsr bool) {
	bea := false
	for i := 16; i < 32; i++ {
		off := i * isoSector
		if off+6 > len(head) {
			break
		}
		d := head[off : off+6]
		switch string(d[1:6]) {
		case "CD001":
			iso = iso || d[0] == 1
		case "BEA01":
			bea = true
		case "NSR02", "NSR03":
			nsr = nsr || bea
		}
	}
	return iso, nsr
}
