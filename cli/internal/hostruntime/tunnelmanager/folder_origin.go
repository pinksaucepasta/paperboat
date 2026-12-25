package tunnelmanager

import (
	"archive/zip"
	"context"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/shared/errorpage"
)

// sharedFolderLimit is the most entries one page of a shared folder lists; the zip has them all.
const sharedFolderLimit = 1000

// serveSharedFolder serves a shared folder: a page for the folder and each folder in it (their addresses end in "/"), its
// files by the rules of a single shared file, and everything as a zip at "/?zip". sharedfolder says what is in it.
func serveSharedFolder(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName string) {
	name, isFolder := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.URL.Path == "/" {
		if r.URL.RawQuery == "zip" {
			serveFolderZip(w, r, folder, folderName)
			return
		}
		name, isFolder = "", true
	} else if name == "" || name == "." {
		http.NotFound(w, r)
		return
	}
	if !isFolder {
		handle, file, err := inbox.OpenInFolder(folder, name)
		if err != nil {
			if _, _, err := inbox.FolderEntries(folder, name, 0); err == nil {
				// The page's links are relative, so a folder's address has to end in "/". This one is relative too.
				w.Header().Set("Location", "./"+url.PathEscape(path.Base(name))+"/")
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		serveSharedFile(w, r, handle, file, err)
		return
	}
	entries, total, err := inbox.FolderEntries(folder, name, sharedFolderLimit)
	if err != nil {
		http.Error(w, "This shared folder is no longer available.", http.StatusNotFound)
		return
	}
	page := folderPage{Name: folderName, Entries: make([]folderEntry, 0, len(entries)), More: total > len(entries), Shown: len(entries)}
	if name != "" {
		page.Name = path.Base(name)
		page.Top, page.Up = strings.Repeat("../", strings.Count(name, "/")+1), true
	}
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
	sharedHeaders(w, "text/html; charset=utf-8", "inline", page.Name+".html")
	w.Header().Set("Content-Security-Policy", errorpage.Policy)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	if err := folderTemplate.Execute(w, page); err != nil {
		log.Printf("shared folder page ended: %v", err)
	}
}

// serveFolderZip streams the folder as one zip, uncompressed: a visitor costs this machine a read, not its processor. A
// file that cannot be read ends the connection, so the visitor's browser reports a failed download, never a short one.
func serveFolderZip(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName string) {
	sharedHeaders(w, "application/zip", "attachment", folderName+".zip")
	if r.Method == http.MethodHead {
		return
	}
	archive := zip.NewWriter(w)
	err := sharedfolder.Walk(folder, func(name string, info fs.FileInfo) error {
		return addToZip(r.Context(), archive, folder, name, path.Join(folderName, name), info)
	})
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

func addToZip(ctx context.Context, archive *zip.Writer, folder *os.Root, name, zipName string, info fs.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if info.IsDir() {
		_, err := archive.CreateHeader(&zip.FileHeader{Name: zipName + "/", Modified: info.ModTime()})
		return err
	}
	file, _, err := inbox.OpenInFolder(folder, name)
	if err != nil {
		return err
	}
	defer file.Close()
	out, err := archive.CreateHeader(&zip.FileHeader{Name: zipName, Method: zip.Store, Modified: info.ModTime()})
	if err != nil {
		return err
	}
	_, err = io.Copy(out, file)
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
	Top     string // the way back to the shared folder itself, "" on its own page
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
{{if .Up}}<tr><td class="icon">{{template "folder-icon"}}</td><td class="name"><a href="../">Back to the folder above</a></td><td class="size"></td><td class="get"></td></tr>
{{end}}{{range .Entries}}<tr><td class="icon">{{if .Folder}}{{template "folder-icon"}}{{else}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M4 2h6l4 4v10H4zM10 2v4h4"/></svg>{{end}}</td><td class="name"><a href="{{.URL}}" title="{{.Name}}">{{.Name}}</a></td><td class="size">{{.Size}}</td><td class="get">{{if not .Folder}}<a href="{{.URL}}" download="{{.Name}}" aria-label="Download {{.Name}}">Download</a>{{end}}</td></tr>
{{end}}</tbody></table>
{{if not .Entries}}<p class="note">This folder is empty.</p>{{end}}
{{if .More}}<p class="note">Only the first {{.Shown}} are shown. Download all has everything.</p>{{end}}
</main></body></html>
{{define "folder-icon"}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M2 4h5l2 2h7v9H2z"/></svg>{{end}}`))
