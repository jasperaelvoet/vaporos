package gamerfs

import "os"

// OpenWriteAt opens the regular file rel beneath root for writing at
// offsets the caller picks (WriteAt), as an upload's chunks are written.
// A missing file is created owned by uid:gid (-1 leaves that part as the
// caller's) with mode perm, and missing directories on the way are made
// as WriteFile makes them (0700 unless DirPerm says otherwise; with
// NoMkdir a missing one is an error). The file
// is never truncated. An existing file must be regular, have one link and
// belong to uid (the caller when uid is -1): a hard link could carry
// writes to a file elsewhere, and another owner's file is not the upload.
func OpenWriteAt(root, rel string, perm os.FileMode, uid, gid int, opts ...Option) (*os.File, error) {
	parts, err := split(root, rel, false)
	if err != nil {
		return nil, err
	}
	o := options{dirPerm: 0o700}
	for _, opt := range opts {
		opt(&o)
	}
	return openWriteAt(root, parts, perm.Perm(), mkdirSpec{perm: o.dirPerm, uid: uid, gid: gid}, !o.noMkdir)
}
