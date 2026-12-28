package tunnelmanager

import (
	"cmp"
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
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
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

// wantedZip is what a request for a zip asks for: everything on the page ("?zip", nil), or the entries chosen on it
// ("?zip=a&zip=b"). False if it asks for no zip.
func wantedZip(r *http.Request) (chosen []string, ok bool) {
	if r.URL.RawQuery == "zip" {
		return nil, true
	}
	chosen = r.URL.Query()["zip"]
	slices.Sort(chosen)
	return slices.Compact(chosen), len(chosen) > 0
}

// serveSharedFolder serves a shared folder: a page for it and for each folder in it, its files as downloads, and at
// "?zip" of each page that folder, or what was chosen on the page, as a zip. sharedfolder says what is in it.
func serveSharedFolder(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName string) {
	name, isFolder, ok := sharedPath(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	serveInFolder(w, r, folder, folderName, name, isFolder)
}

// serveSharedItems serves several files and folders of the Inbox: a page that lists those still there, each under its own
// name, and all of them as a zip at "/?zip". A name alone opens nothing: it has to be that of an item among ids.
func serveSharedItems(w http.ResponseWriter, r *http.Request, root string, ids []string) {
	name, isFolder, ok := sharedPath(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	items, err := sharedItems(root, ids)
	if name == "" {
		chosen, zip := wantedZip(r)
		if chosen != nil {
			items = slices.DeleteFunc(items, func(item inbox.File) bool { return !slices.Contains(chosen, item.Name) })
		}
		switch {
		case err != nil || len(items) == 0:
			http.Error(w, "These shared files are no longer available.", http.StatusNotFound)
		case len(chosen) == 1 && !items[0].Folder:
			redirectTo(w, items[0].Name)
		case zip:
			serveZip(w, r, sharedItemsName, itemSources(root, items)...)
		default:
			serveListing(w, r, sharedItemsName, items, len(items))
		}
		return
	}
	first, rest, _ := strings.Cut(name, "/")
	at := slices.IndexFunc(items, func(item inbox.File) bool { return item.Name == first })
	if at < 0 {
		http.NotFound(w, r)
		return
	}
	item := items[at]
	if item.Folder {
		folder, _, err := inbox.OpenFolder(root, item.ID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer folder.Close()
		serveInFolder(w, r, folder, item.Name, rest, isFolder)
		return
	}
	if rest != "" || isFolder {
		http.NotFound(w, r)
		return
	}
	handle, file, err := inbox.Open(root, item.ID)
	file.Name = item.Name
	serveSharedFile(w, r, handle, file, err)
}

// sharedItems are the files and folders of ids that are still there, each under a name of its own: items from different
// folders may share one. Names are given out in the order of ids, so a later "photo.jpg" is "photo (2).jpg".
func sharedItems(root string, ids []string) ([]inbox.File, error) {
	items, err := inbox.Those(root, ids)
	if err != nil {
		return nil, err
	}
	taken, named := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		at := slices.IndexFunc(items, func(item inbox.File) bool { return item.ID == id })
		if at < 0 || named[id] {
			continue
		}
		name := items[at].Name
		for n := 2; taken[strings.ToLower(name)]; n++ {
			if items[at].Folder || strings.LastIndex(items[at].Name, ".") <= 0 { // ".env" has no extension
				name = fmt.Sprintf("%s (%d)", items[at].Name, n)
			} else {
				name = transfername.Numbered(items[at].Name, n)
			}
		}
		taken[strings.ToLower(name)], named[id] = true, true
		items[at].Name = name
	}
	return items, nil
}

// itemSources is what the zip of several items packs.
func itemSources(root string, items []inbox.File) []sharedfolder.Source {
	sources := make([]sharedfolder.Source, len(items))
	for i, item := range items {
		sources[i] = sharedfolder.Source{Name: item.Name}
		if item.Folder {
			sources[i].Folder = func() (*os.Root, error) {
				folder, _, err := inbox.OpenFolder(root, item.ID)
				return folder, err
			}
		} else {
			sources[i].File = func() (*os.File, error) {
				file, _, err := inbox.Open(root, item.ID)
				return file, err
			}
		}
	}
	return sources
}

// serveInFolder serves the file or folder name inside an open delivered folder, "" for the folder itself.
func serveInFolder(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName, name string, isFolder bool) {
	entries, total, folderErr := inbox.FolderEntries(folder, name, sharedFolderLimit)
	chosen, zip := wantedZip(r)
	switch {
	case isFolder && folderErr != nil:
		http.Error(w, "This shared folder is no longer available.", http.StatusNotFound)
	case isFolder && chosen != nil:
		serveChosen(w, r, folder, folderName, name, chosen)
	case isFolder && zip:
		base := path.Base(path.Join(folderName, name))
		serveZip(w, r, base, sharedfolder.Source{Name: base, Folder: func() (*os.Root, error) { return sharedfolder.Sub(folder, cmp.Or(name, ".")) }})
	case isFolder:
		serveListing(w, r, path.Base(path.Join(folderName, name)), entries, total)
	case folderErr == nil:
		// The page's links are relative, so a folder's address has to end in "/".
		redirectTo(w, path.Base(path.Join(folderName, name))+"/")
	default:
		handle, file, err := inbox.OpenInFolder(folder, name)
		serveSharedFile(w, r, handle, file, err)
	}
}

// redirectTo leads to an entry beside the request's address. It is relative, as the page's links are.
func redirectTo(w http.ResponseWriter, entry string) {
	name, slash := strings.CutSuffix(entry, "/")
	target := "./" + url.PathEscape(name)
	if slash {
		target += "/"
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// serveChosen sends the chosen entries of the folder name inside an open delivered folder: one file as itself, anything
// else as a zip. Each has to be an entry that the folder's page lists.
func serveChosen(w http.ResponseWriter, r *http.Request, folder *os.Root, folderName, name string, chosen []string) {
	sources := make([]sharedfolder.Source, 0, len(chosen))
	for _, entry := range chosen {
		if entry == "." || !fs.ValidPath(entry) || strings.Contains(entry, "/") {
			http.NotFound(w, r)
			return
		}
		at := path.Join(name, entry)
		if _, _, err := inbox.FolderEntries(folder, at, 1); err == nil {
			sources = append(sources, sharedfolder.Source{Name: entry, Folder: func() (*os.Root, error) { return sharedfolder.Sub(folder, at) }})
			continue
		}
		file, _, err := inbox.OpenInFolder(folder, at)
		if err != nil {
			http.Error(w, entry+" is no longer available.", http.StatusNotFound)
			return
		}
		file.Close()
		if len(chosen) == 1 {
			redirectTo(w, entry)
			return
		}
		sources = append(sources, sharedfolder.Source{Name: entry, File: func() (*os.File, error) {
			file, _, err := inbox.OpenInFolder(folder, at)
			return file, err
		}})
	}
	serveZip(w, r, path.Base(path.Join(folderName, name)), sources...)
}

// serveListing is the page of one level; total is how many entries it has.
func serveListing(w http.ResponseWriter, r *http.Request, name string, entries []inbox.File, total int) {
	page := folderPage{Name: name, Up: strings.Count(r.URL.Path, "/") > 1, Entries: make([]folderEntry, 0, len(entries)), More: total > len(entries), Shown: len(entries)}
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
	// Its one form asks this address for the chosen entries.
	w.Header().Set("Content-Security-Policy", strings.Replace(errorpage.Policy, "form-action 'none'", "form-action 'self'", 1))
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	if err := folderTemplate.Execute(w, page); err != nil {
		log.Printf("shared folder page ended: %v", err)
	}
}

// serveZip sends the zip of sources, uncompressed: a visitor costs this machine a read, not its processor. Its length is
// known before the first byte, and there are no ranges. A file that cannot be read, or changed since the zip was laid
// out, ends the connection, so the visitor's browser reports a failed download, never a short one.
func serveZip(w http.ResponseWriter, r *http.Request, name string, sources ...sharedfolder.Source) {
	if r.Method == http.MethodHead {
		zipHeaders(w, name)
		return
	}
	select {
	case zipSlots <- struct{}{}:
		defer func() { <-zipSlots }()
	default:
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many people are downloading everything right now. Try again in a minute, or download single files.", http.StatusServiceUnavailable)
		return
	}
	archive, err := sharedfolder.ScanArchive(sources...)
	if err != nil {
		log.Printf("shared folder zip failed: %v", err)
		http.Error(w, "The zip could not be made. Try again, or download single files.", http.StatusInternalServerError)
		return
	}
	zipHeaders(w, name)
	w.Header().Set("Content-Length", strconv.FormatInt(archive.Size, 10))
	reader := archive.Reader(r.Context())
	defer reader.Close()
	if _, err := io.Copy(w, io.NewSectionReader(reader, 0, archive.Size)); err != nil {
		if r.Context().Err() == nil {
			log.Printf("shared folder zip ended: %v", err)
		}
		panic(http.ErrAbortHandler)
	}
}

func zipHeaders(w http.ResponseWriter, name string) {
	sharedHeaders(w, "application/zip", "attachment", name+".zip")
	w.Header().Set("Accept-Ranges", "none")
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
	Up      bool
	Entries []folderEntry
	More    bool
	Shown   int
}

type folderEntry struct {
	Name, URL, Size string
	Folder          bool
}

// The download icon is the console's (Phosphor DownloadSimple).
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
.button{display:inline-flex;flex:none;align-items:center;height:36px;padding:0 14px;border:0;border-radius:8px;background:#1d52eb;color:#fff;font:inherit;font-weight:500;cursor:pointer}
button.button,form:has(:checked) a.button{display:none}
form:has(:checked) button.button{display:inline-flex}
table{width:100%;border-collapse:collapse;table-layout:fixed}
td{height:44px;padding:0 8px;border-bottom:1px solid var(--line);white-space:nowrap}
tr:hover td{background:var(--hover)}
.pick{width:36px}
.pick label{display:flex;align-items:center;height:43px;cursor:pointer}
.pick input{width:16px;height:16px;margin:0;accent-color:#1d52eb;cursor:pointer}
.icon{width:36px;color:var(--muted)}
.icon svg{display:block;width:18px;height:18px;fill:none;stroke:currentColor;stroke-width:1.5;stroke-linejoin:round}
.name a{display:block;line-height:44px;overflow:hidden;text-overflow:ellipsis}
.size{width:88px;text-align:right;color:var(--muted);font-variant-numeric:tabular-nums}
.get{width:88px;text-align:right}
.get a{color:var(--muted);text-decoration:underline;text-underline-offset:3px}
.get svg{display:none;width:20px;height:20px;fill:currentColor}
.note{color:var(--muted)}
/* A phone: the size goes under the name, which gets the width. Download is its icon. The name's link fills the row up to it. */
@media(max-width:639px){
table,tbody{display:block}
tr{display:grid;grid-template:"pick icon name get" "pick icon size get"/36px 36px minmax(0,1fr) auto;align-content:center;align-items:center;position:relative;height:56px;border-bottom:1px solid var(--line)}
tr:hover{background:var(--hover)}
td,.pick,.size,.get{width:auto;height:auto;border:0}
.pick{grid-area:pick}
.pick label{height:55px}
.icon{grid-area:icon}
.name{grid-area:name}
.name a{line-height:20px}
.name a::before{content:"";position:absolute;inset:0 44px 0 44px}
.size{grid-area:size;text-align:left;font-size:12px;line-height:16px}
.size:empty{display:none}
.get{grid-area:get;padding:0}
.get a{position:relative;display:flex;align-items:center;justify-content:center;width:44px;height:55px}
.get span{display:none}
.get svg{display:block}
}
</style></head><body>
<div class="brand" role="img" aria-label="Paperboat">` + errorpage.Brand + `</div>
<main>
<form action="./">
<div class="head"><h1 title="{{.Name}}">{{.Name}}</h1><a class="button" href="./?zip">Download all</a><button class="button">Download selected</button></div>
<table><tbody>
{{if .Up}}<tr><td class="pick"></td><td class="icon">{{template "folder-icon"}}</td><td class="name"><a href="../">Back</a></td><td class="size"></td><td class="get"></td></tr>
{{end}}{{range .Entries}}<tr><td class="pick"><label><input type="checkbox" name="zip" value="{{.Name}}" aria-label="Select {{.Name}}"></label></td><td class="icon">{{if .Folder}}{{template "folder-icon"}}{{else}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M4 2h6l4 4v10H4zM10 2v4h4"/></svg>{{end}}</td><td class="name"><a href="{{.URL}}" title="{{.Name}}">{{.Name}}</a></td><td class="size">{{.Size}}</td><td class="get">{{if not .Folder}}<a href="{{.URL}}" download="{{.Name}}" aria-label="Download {{.Name}}"><span>Download</span>{{template "download-icon"}}</a>{{end}}</td></tr>
{{end}}</tbody></table>
</form>
{{if not .Entries}}<p class="note">This folder is empty.</p>{{end}}
{{if .More}}<p class="note">Only the first {{.Shown}} are shown. Download all has everything.</p>{{end}}
</main></body></html>
{{define "folder-icon"}}<svg viewBox="0 0 18 18" aria-hidden="true"><path d="M2 4h5l2 2h7v9H2z"/></svg>{{end}}
{{define "download-icon"}}<svg viewBox="0 0 256 256" aria-hidden="true"><path d="M224,144v64a8,8,0,0,1-8,8H40a8,8,0,0,1-8-8V144a8,8,0,0,1,16,0v56H208V144a8,8,0,0,1,16,0Zm-101.66,5.66a8,8,0,0,0,11.32,0l40-40a8,8,0,0,0-11.32-11.32L136,124.69V32a8,8,0,0,0-16,0v92.69L93.66,98.34a8,8,0,0,0-11.32,11.32Z"/></svg>{{end}}`))
