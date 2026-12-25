package tunnelmanager

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/shared/errorpage"
)

// sharedFolderLimit is the most entries one page of a shared folder lists; the zip has them all.
const sharedFolderLimit = 1000

// zipSlots bounds the zips this machine makes at once: a public link can be asked for any number of them.
var zipSlots = make(chan struct{}, 8)

// sharedItemsName is what several files and folders in one link are called together.
const sharedItemsName = "Shared files"

// sharedPath splits a request's path: the slash-separated name inside what is shared, "" for its own page, and whether it
// is a folder's address (they end in "/"). False if no page or file can be there.
func sharedPath(r *http.Request) (name string, folder, ok bool) {
	if r.URL.Path == "/" {
		return "", true, true
	}
	name, folder = strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/")
	return name, folder, name != "." && fs.ValidPath(name)
}

// serveSharedFolder serves a shared folder: a page for it and for each folder in it, its files by the rules of a single
// shared file, and everything as a zip at "/?zip". sharedfolder says what is in it.
func serveSharedFolder(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName string) {
	name, isFolder, ok := sharedPath(r)
	switch {
	case !ok:
		http.NotFound(w, r)
	case name == "" && r.URL.RawQuery == "zip":
		serveZip(w, r, folderName, func(archive *zip.Writer) error { return zipFolder(r.Context(), archive, folder, folderName) })
	default:
		serveInFolder(w, r, folder, folderName, name, isFolder)
	}
}

// serveSharedItems serves several files and folders of the Inbox: a page that lists those still there, and each under its
// own name. A name alone opens nothing: its id has to be among ids.
func serveSharedItems(w http.ResponseWriter, r *http.Request, root string, ids []string) {
	name, isFolder, ok := sharedPath(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if name == "" {
		items, err := inbox.Those(root, ids)
		if err != nil || len(items) == 0 {
			http.Error(w, "These shared files are no longer available.", http.StatusNotFound)
			return
		}
		if r.URL.RawQuery == "zip" {
			serveZip(w, r, sharedItemsName, func(archive *zip.Writer) error { return zipItems(r.Context(), archive, root, items) })
			return
		}
		serveListing(w, r, sharedItemsName, items, len(items))
		return
	}
	first, rest, _ := strings.Cut(name, "/")
	id := inbox.FileID(first)
	if !slices.Contains(ids, id) {
		http.NotFound(w, r)
		return
	}
	if folder, entry, err := inbox.OpenFolder(root, id); err == nil {
		defer folder.Close()
		serveInFolder(w, r, folder, entry.Name, rest, isFolder)
		return
	}
	if rest != "" || isFolder {
		http.NotFound(w, r)
		return
	}
	handle, file, err := inbox.Open(root, id)
	serveSharedFile(w, r, handle, file, err)
}

// serveInFolder serves the file or folder name inside an open delivered folder, "" for the folder itself.
func serveInFolder(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName, name string, isFolder bool) {
	entries, total, folderErr := inbox.FolderEntries(folder, name, sharedFolderLimit)
	switch {
	case isFolder && folderErr != nil:
		http.Error(w, "This shared folder is no longer available.", http.StatusNotFound)
	case isFolder:
		serveListing(w, r, path.Base(path.Join(folderName, name)), entries, total)
	case folderErr == nil:
		// The page's links are relative, so a folder's address has to end in "/". This one is relative too.
		w.Header().Set("Location", "./"+url.PathEscape(path.Base(path.Join(folderName, name)))+"/")
		w.WriteHeader(http.StatusFound)
	default:
		handle, file, err := inbox.OpenInFolder(folder, name)
		serveSharedFile(w, r, handle, file, err)
	}
}

// serveListing is the page of one level; total is how many entries it has.
func serveListing(w http.ResponseWriter, r *http.Request, name string, entries []inbox.File, total int) {
	depth := strings.Count(r.URL.Path, "/") - 1
	page := folderPage{Name: name, Top: strings.Repeat("../", depth), Up: depth > 0, Entries: make([]folderEntry, 0, len(entries)), More: total > len(entries), Shown: len(entries)}
	for _, entry := range entries {
		// "./" keeps a name with a colon from being read as another address.
		row := folderEntry{Name: entry.Name, URL: "./" + url.PathEscape(entry.Name), Folder: entry.Folder}
		if entry.Folder {
			row.URL += "/"
		} else {
			row.Size = shownSize(entry.Size)
		}
		page.Entries = append(page.Entries, row)
	}
	sharedHeaders(w, "text/html; charset=utf-8", "inline", name+".html")
	w.Header().Set("Content-Security-Policy", errorpage.Policy)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	if err := folderTemplate.Execute(w, page); err != nil {
		log.Printf("shared folder page ended: %v", err)
	}
}

// serveZip streams what fill adds as one zip, uncompressed: a visitor costs this machine a read, not its processor. A
// file that cannot be read ends the connection, so the visitor's browser reports a failed download, never a short one.
func serveZip(w http.ResponseWriter, r *http.Request, name string, fill func(*zip.Writer) error) {
	if r.Method != http.MethodHead {
		select {
		case zipSlots <- struct{}{}:
			defer func() { <-zipSlots }()
		default:
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Too many people are downloading everything right now. Try again in a minute, or download single files.", http.StatusServiceUnavailable)
			return
		}
	}
	sharedHeaders(w, "application/zip", "attachment", name+".zip")
	if r.Method == http.MethodHead {
		return
	}
	archive := zip.NewWriter(w)
	err := fill(archive)
	if err == nil {
		err = archive.Close()
	}
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("shared folder zip ended: %v", err)
		}
		panic(http.ErrAbortHandler)
	}
}

func zipItems(ctx context.Context, archive *zip.Writer, root string, items []inbox.File) error {
	for _, item := range items {
		if err := zipItem(ctx, archive, root, item); err != nil {
			return err
		}
	}
	return nil
}

func zipItem(ctx context.Context, archive *zip.Writer, root string, item inbox.File) error {
	if !item.Folder {
		file, now, err := inbox.Open(root, item.ID)
		if err != nil {
			return err
		}
		defer file.Close()
		return addToZip(ctx, archive, file, now.Name, now)
	}
	folder, entry, err := inbox.OpenFolder(root, item.ID)
	if err != nil {
		return err
	}
	defer folder.Close()
	if _, err := archive.CreateHeader(&zip.FileHeader{Name: entry.Name + "/", Modified: entry.ReceivedAt}); err != nil {
		return err
	}
	return zipFolder(ctx, archive, folder, entry.Name)
}

func zipFolder(ctx context.Context, archive *zip.Writer, folder *os.Root, folderName string) error {
	return sharedfolder.Walk(folder, func(name string, info fs.FileInfo) error {
		zipName := path.Join(folderName, name)
		if info.IsDir() {
			_, err := archive.CreateHeader(&zip.FileHeader{Name: zipName + "/", Modified: info.ModTime()})
			return errors.Join(err, ctx.Err())
		}
		file, now, err := inbox.OpenInFolder(folder, name)
		if err != nil {
			return err
		}
		defer file.Close()
		return addToZip(ctx, archive, file, zipName, now)
	})
}

// addToZip adds an opened file as it was when opened: one that grows meanwhile is cut off there, one that shrinks is an error.
func addToZip(ctx context.Context, archive *zip.Writer, file io.Reader, name string, opened inbox.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	out, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: opened.ReceivedAt})
	if err == nil {
		_, err = io.CopyN(out, file, opened.Size)
	}
	return err
}

// shownSize writes bytes as the console does (console formatBytes).
func shownSize(bytes int64) string {
	value, unit := float64(bytes), 0
	for units := len(sizeUnits); value >= 1000 && unit < units-1; unit++ {
		value /= 1000
	}
	if unit == 0 || value >= 100 {
		return fmt.Sprintf("%.0f %s", value, sizeUnits[unit])
	}
	return fmt.Sprintf("%.1f %s", value, sizeUnits[unit])
}

var sizeUnits = []string{"B", "KB", "MB", "GB", "TB"}

type folderPage struct {
	Name    string
	Top     string // the way back to the first page, "" on it
	Up      bool
	Entries []folderEntry
	More    bool
	Shown   int
}

type folderEntry struct {
	Name, URL, Size string
	Folder          bool
}

// folderTemplate needs no script, font or image. Its header is the blue of Paperboat's other visitor pages (errorpage).
var folderTemplate = template.Must(template.New("folder").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>{{.Name}} - Paperboat</title>
<style>
:root{--bg:#fff;--fg:#18181b;--muted:#71717a;--line:#e4e4e7;--hover:#f4f4f5}
@media(prefers-color-scheme:dark){:root{--bg:#111113;--fg:#f4f4f5;--muted:#a1a1aa;--line:#2a2a2e;--hover:#1c1c1f}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:14px/20px Figtree,system-ui,-apple-system,"Segoe UI",sans-serif;-webkit-font-smoothing:antialiased}
a{color:inherit;text-decoration:none}
a:focus-visible{outline:2px solid #4275f8;outline-offset:-2px;border-radius:6px}
.brand{display:flex;align-items:center;gap:12px;height:56px;padding:0 24px;background:linear-gradient(to bottom,#4275f8 0%,#1d52eb 55%,#0f3dd8 100%);color:#fff}
.brand svg{height:18px;display:block;fill:currentColor}
main{max-width:56rem;margin:0 auto;padding:32px 24px}
.head{display:flex;align-items:center;gap:16px;margin-bottom:16px}
h1{flex:1;min-width:0;margin:0;font-size:20px;line-height:28px;font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.button{display:inline-flex;flex:none;align-items:center;height:36px;padding:0 14px;border-radius:8px;background:#1d52eb;color:#fff;font-weight:500}
table{width:100%;border-collapse:collapse;table-layout:fixed}
td{height:44px;padding:0 8px;border-bottom:1px solid var(--line);white-space:nowrap}
tr:hover td{background:var(--hover)}
.icon{width:36px;color:var(--muted)}
.icon svg{display:block;width:18px;height:18px;fill:none;stroke:currentColor;stroke-width:1.5;stroke-linejoin:round}
.name a{display:block;line-height:44px;overflow:hidden;text-overflow:ellipsis}
.size{width:88px;text-align:right;color:var(--muted);font-variant-numeric:tabular-nums}
.get{width:88px;text-align:right}
.get a{color:var(--muted);text-decoration:underline;text-underline-offset:3px}
.note{color:var(--muted)}
</style></head><body>
<div class="brand" role="img" aria-label="Paperboat">` + errorpage.Brand + `</div>
<main>
<div class="head"><h1 title="{{.Name}}">{{.Name}}</h1><a class="button" href="./{{.Top}}?zip">Download all</a></div>
<table><tbody>
{{if .Up}}<tr><td class="icon">{{template "folder-icon"}}</td><td class="name"><a href="../">Back</a></td><td class="size"></td><td class="get"></td></tr>
{{end}}{{range .Entries}}<tr><td class="icon">{{if .Folder}}{{template "folder-icon"}}{{else}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M4 2h6l4 4v10H4zM10 2v4h4"/></svg>{{end}}</td><td class="name"><a href="{{.URL}}" title="{{.Name}}">{{.Name}}</a></td><td class="size">{{.Size}}</td><td class="get">{{if not .Folder}}<a href="{{.URL}}" download="{{.Name}}" aria-label="Download {{.Name}}">Download</a>{{end}}</td></tr>
{{end}}</tbody></table>
{{if not .Entries}}<p class="note">This folder is empty.</p>{{end}}
{{if .More}}<p class="note">Only the first {{.Shown}} are shown. Download all has everything.</p>{{end}}
</main></body></html>
{{define "folder-icon"}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M2 4h5l2 2h7v9H2z"/></svg>{{end}}`))
