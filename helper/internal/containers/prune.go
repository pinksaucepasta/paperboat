package containers

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// LocalImage is one row of `docker image ls --digests`. An image pulled by its digest has no tag ("<none>").
type LocalImage struct {
	Repo, Tag, Digest, ID string
}

// ref names the row for docker rmi: by tag, or by digest when it has no tag. Empty for a dangling image.
func (i LocalImage) ref() string {
	switch {
	case i.Tag != "" && i.Tag != "<none>":
		return i.Repo + ":" + i.Tag
	case strings.HasPrefix(i.Digest, "sha256:"):
		return i.Repo + "@" + i.Digest
	}
	return ""
}

// runtimeRepos are the repositories a role's images come from: release images on ghcr and the
// locally loaded names older deploys used. Any other repository (server, canary, unrelated
// images) is never pruned, whatever its basename.
var runtimeRepos = map[string][]string{
	"relay": {"ghcr.io/pinksaucepasta/paperboat/relay", "paperboat-relay"},
	"edge":  {"ghcr.io/pinksaucepasta/paperboat/edge", "paperboat-edge"},
}

// refRepoTag splits repo[:tag][@digest].
func refRepoTag(ref string) (string, string) {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, ""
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

// RoleImages is one installed role: its running and previous image refs and IDs.
type RoleImages struct {
	CurrentRef, CurrentID, PreviousRef, PreviousID string
}

// PruneSet returns the image refs to remove. Per role it keeps the current image, the
// previous installed image (rollback) and, when the previous is unknown or the same as the
// current, the highest version below the current one and every image without a tag (its version is unknown). Only the role's own repositories (and
// those of its current/previous refs) are considered; images used by any container are kept.
func PruneSet(local []LocalImage, roles map[string]RoleImages, inUse map[string]bool) []string {
	var remove []string
	for role, r := range roles {
		if r.CurrentID == "" {
			continue
		}
		repos := map[string]bool{}
		for _, repo := range runtimeRepos[role] {
			repos[repo] = true
		}
		for _, ref := range []string{r.CurrentRef, r.PreviousRef} {
			if ref != "" {
				repo, _ := refRepoTag(ref)
				repos[repo] = true
			}
		}
		keep := map[string]bool{r.CurrentID: true}
		var imgs []LocalImage
		for _, img := range local {
			if repos[img.Repo] && img.ID != "" && img.ref() != "" {
				imgs = append(imgs, img)
			}
		}
		if r.PreviousID != "" && r.PreviousID != r.CurrentID {
			keep[r.PreviousID] = true
		} else {
			_, curTag := refRepoTag(r.CurrentRef)
			sort.SliceStable(imgs, func(i, j int) bool { return versionLess(imgs[j].Tag, imgs[i].Tag) })
			for _, img := range imgs {
				if img.Tag == "" || img.Tag == "<none>" {
					keep[img.ID] = true
				}
			}
			for _, img := range imgs {
				if img.ID == r.CurrentID || versionKey(img.Tag) == nil {
					continue
				}
				if versionKey(curTag) != nil && !versionLess(img.Tag, curTag) {
					continue // a newer, failed or unused image is not the rollback target
				}
				keep[img.ID] = true
				break
			}
		}
		for _, img := range imgs {
			if !keep[img.ID] && !inUse[img.ID] {
				remove = append(remove, img.ref())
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
	roles := map[string]RoleImages{}
	for role, refs := range map[string][2]string{"relay": {current.Relay, previous.Relay}, "edge": {current.Edge, previous.Edge}} {
		if refs[0] == "" {
			continue
		}
		// A role this installation does not run has no local image: nothing to prune for it.
		id, err := resolvedImage(ctx, refs[0])
		if err != nil {
			continue
		}
		r := RoleImages{CurrentRef: refs[0], CurrentID: id, PreviousRef: refs[1]}
		if refs[1] != "" {
			r.PreviousID, _ = resolvedImage(ctx, refs[1])
		}
		roles[role] = r
	}
	if len(roles) == 0 {
		return
	}
	out, err := docker(ctx, "image", "ls", "--no-trunc", "--digests", "--format", "{{.Repository}}\t{{.Tag}}\t{{.Digest}}\t{{.ID}}")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pbh: image cleanup skipped: list images failed")
		return
	}
	var local []LocalImage
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Split(line, "\t"); len(f) == 4 {
			local = append(local, LocalImage{Repo: f[0], Tag: f[1], Digest: f[2], ID: f[3]})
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
	for _, ref := range PruneSet(local, roles, inUse) {
		// By name, no --force: Docker itself refuses an image a container still uses.
		if _, err := docker(ctx, "rmi", ref); err != nil {
			fmt.Fprintf(os.Stderr, "pbh: remove old runtime image %s failed\n", ref)
		}
	}
	if _, err := docker(ctx, "builder", "prune", "-f"); err != nil {
		fmt.Fprintln(os.Stderr, "pbh: build cache prune failed")
	}
}
