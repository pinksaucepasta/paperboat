package ownerpath

import "errors"

// ErrChangeableByOthers is what CheckAncestors answers when another account can replace the directory through one
// of its ancestors. It is the state of the user's machine, not a fault in pb (hostruntimecmd observes it only).
// Kept outside the Unix-only file so a caller built for every OS can name it.
var ErrChangeableByOthers = errors.New("directory can be changed by another account")
