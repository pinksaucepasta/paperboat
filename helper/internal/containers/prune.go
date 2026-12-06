package containers

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// LocalImage is one repository:tag row of `docker image ls`.
type LocalImage struct {
	Repo, Tag, ID string
}

// runtimeRole names the role a repository holds: "relay", "edge" or "" for any other image
// (server, canary, base images), which pruning never touches.
func runtimeRole(repo string) string {
	name := repo[strings.LastIndex(repo, "/")+1:]
	switch name {
	case "relay", "paperboat-relay":
		return "relay"
	case "edge", "paperboat-edge":
		return "edge"
	}
	return ""
}

// versionKey orders tags like v1.2.3 / 1.2.3-rc1 numerically; non-version tags sort first.
func versionKey(tag string) []int {
	tag = strings.TrimPrefix(tag, "v")
	if i := strings.IndexAny(tag, "-+"); i >= 0 {
		tag = tag[:i]
	}
	var key []int
	for _, p := range strings.Split(tag, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		key = append(key, n)
	}
	return key
}

func versionLess(a, b string) bool {
	ka, kb := versionKey(a), versionKey(b)
	for i := 0; i < len(ka) && i < len(kb); i++ {
		if ka[i] != kb[i] {
			return ka[i] < kb[i]
		}
	}
	return len(ka) < len(kb)
}

// PruneSet returns the relay/edge image IDs to remove. Per role it keeps the current image,
// the previous installed image (rollback) and, when the previous is unknown or the same as the
// current, the highest other version. Images used by any container and every image of another
// repository are never returned.
func PruneSet(local []LocalImage, current, previous map[string]string, inUse map[string]bool) []string {
	keep := map[string]bool{}
	for id := range inUse {
		keep[id] = true
	}
	byRole := map[string][]LocalImage{}
	for _, img := range local {
		if role := runtimeRole(img.Repo); role != "" && img.ID != "" {
			byRole[role] = append(byRole[role], img)
		}
	}
	var remove []string
	seen := map[string]bool{}
	for role, imgs := range byRole {
		cur, prev := current[role], previous[role]
		if cur != "" {
			keep[cur] = true
		}
		if prev != "" && prev != cur {
			keep[prev] = true
		} else {
			sort.SliceStable(imgs, func(i, j int) bool { return versionLess(imgs[j].Tag, imgs[i].Tag) })
			for _, img := range imgs {
				if img.ID != cur && versionKey(img.Tag) != nil {
					keep[img.ID] = true
					break
				}
			}
		}
		for _, img := range imgs {
			if !keep[img.ID] && !seen[img.ID] {
				seen[img.ID] = true
				remove = append(remove, img.ID)
			}
		}
	}
	sort.Strings(remove)
	return remove
}

// PruneRuntimeImages runs after a roll passed its readiness gate: it removes relay/edge images
// other than the running and previous ones, then dangling build cache. Best effort: failures
// are logged and never fail the install.
func PruneRuntimeImages(ctx context.Context, current, previous Images) {
	ids := func(i Images) map[string]string {
		m := map[string]string{}
		for role, ref := range map[string]string{"relay": i.Relay, "edge": i.Edge} {
			if ref == "" {
				continue
			}
			if id, err := resolvedImage(ctx, ref); err == nil {
				m[role] = id
			}
		}
		return m
	}
	cur := ids(current)
	if cur["relay"] == "" && current.Relay != "" || cur["edge"] == "" && current.Edge != "" {
		fmt.Fprintln(os.Stderr, "pbh: image cleanup skipped: running image identity unknown")
		return
	}
	out, err := docker(ctx, "image", "ls", "--no-trunc", "--format", "{{.Repository}}\t{{.Tag}}\t{{.ID}}")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pbh: image cleanup skipped: list images failed")
		return
	}
	var local []LocalImage
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Split(line, "\t"); len(f) == 3 {
			local = append(local, LocalImage{Repo: f[0], Tag: f[1], ID: f[2]})
		}
	}
	used, err := docker(ctx, "ps", "-a", "--no-trunc", "--format", "{{.ID}}")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pbh: image cleanup skipped: list containers failed")
		return
	}
	inUse := map[string]bool{}
	for _, c := range strings.Fields(string(used)) {
		if id, err := docker(ctx, "inspect", "--format", "{{.Image}}", c); err == nil {
			inUse[strings.TrimSpace(string(id))] = true
		} else {
			fmt.Fprintln(os.Stderr, "pbh: image cleanup skipped: inspect container failed")
			return
		}
	}
	for _, id := range PruneSet(local, cur, ids(previous), inUse) {
		// No --force: Docker itself refuses an image a container still uses.
		if _, err := docker(ctx, "rmi", id); err != nil {
			fmt.Fprintf(os.Stderr, "pbh: remove old runtime image %s failed\n", id)
		}
	}
	if _, err := docker(ctx, "builder", "prune", "-f"); err != nil {
		fmt.Fprintln(os.Stderr, "pbh: build cache prune failed")
	}
}
