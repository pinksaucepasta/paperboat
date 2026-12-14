package ownerpath

// RootOnlyGroup reports a group only root belongs to, so its write access on a root-owned directory is root's own.
// macOS ships /private/var/run root:daemon 0775; wheel (0) and daemon (1) list only root as a member.
func RootOnlyGroup(gid uint32) bool { return gid == 0 || gid == 1 }
