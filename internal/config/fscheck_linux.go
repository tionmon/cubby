//go:build linux

package config

import "syscall"

const (
	nfsSuperMagic = 0x6969
	smbSuperMagic = 0x517b
	cifsMagic     = 0xff534d42
	smb2Magic     = 0xfe534d42
)

// WarnNetworkFS returns a non-empty warning if dataDir resides on NFS/SMB/CIFS
// where SQLite WAL locking is unsafe.
func WarnNetworkFS(dataDir string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dataDir, &st); err != nil {
		return ""
	}
	switch uint64(st.Type) {
	case nfsSuperMagic:
		return "WARNING: data_dir is on an NFS filesystem; SQLite WAL locking may corrupt the database. Use local disk storage."
	case smbSuperMagic, cifsMagic, smb2Magic:
		return "WARNING: data_dir is on an SMB/CIFS filesystem; SQLite WAL locking may corrupt the database. Use local disk storage."
	default:
		return ""
	}
}
