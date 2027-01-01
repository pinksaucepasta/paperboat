// Command gen writes the licence texts of everything linked into the given packages of the module in the current
// directory. -goos and -goarch choose the build (the generator itself runs on this machine). A dependency without a licence file fails it.
//
//	go run github.com/pinksaucepasta/paperboat/shared/notices/gen -o FILE [-goos OS] [-goarch ARCH] [-extra GLOB]... PACKAGE...
//
// An output name ending in .gz is gzip-compressed. -extra adds the text of code copied into the tree.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|copyright|notice|patents)([._-].*)?$`)

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

type pkg struct {
	Dir      string
	Standard bool
	Module   *module
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	var extra list
	out := flag.String("o", "", "output file")
	flag.Var(&extra, "extra", "licence texts of code copied into the tree, a glob (repeatable)")
	goos := flag.String("goos", os.Getenv("GOOS"), "GOOS of the build")
	goarch := flag.String("goarch", os.Getenv("GOARCH"), "GOARCH of the build")
	flag.Parse()
	if err := run(*out, *goos, *goarch, extra, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(out, goos, goarch string, extra, packages []string) error {
	if out == "" || len(packages) == 0 {
		return errors.New("usage: gen -o FILE [-extra GLOB]... PACKAGE...")
	}
	cmd := exec.Command("go", append([]string{"list", "-deps", "-json=Dir,Standard,Module"}, packages...)...)
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch) // empty means the host's
	listed, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list: %w", err)
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return fmt.Errorf("go env GOROOT: %w", err)
	}
	copied := []string{filepath.Join(strings.TrimSpace(string(root)), "LICENSE")}
	for _, pattern := range extra {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) == 0 {
			return fmt.Errorf("-extra %s names no file", pattern)
		}
		copied = append(copied, found...)
	}
	text, err := collect(listed, copied)
	if err != nil {
		return err
	}
	if strings.HasSuffix(out, ".gz") {
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		if _, err := w.Write(text); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		text = packed.Bytes()
	}
	return os.WriteFile(out, text, 0o644)
}

// collect turns `go list -deps -json` output and the extra files into the notices text.
func collect(listed []byte, extra []string) ([]byte, error) {
	files := map[string]string{} // licence file -> the module it belongs to
	missing := map[string]bool{}
	for decoder := json.NewDecoder(bytes.NewReader(listed)); ; {
		var p pkg
		if err := decoder.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if p.Standard || p.Module == nil {
			continue
		}
		m := *p.Module
		// Our own modules (the main one, or replaced by a directory) carry our licence; only code copied below them counts.
		ours := m.Main || m.Replace != nil && m.Replace.Version == ""
		if m.Replace != nil && m.Replace.Version != "" {
			m.Version, m.Dir = m.Replace.Version, m.Replace.Dir
		}
		name, found := strings.TrimSpace(m.Path+" "+m.Version), false
		for dir := p.Dir; dir != "" && !(ours && dir == m.Dir); dir = filepath.Dir(dir) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if !e.IsDir() && licenseFile.MatchString(e.Name()) && !strings.HasSuffix(e.Name(), ".go") {
					files[filepath.Join(dir, e.Name())], found = name, true
				}
			}
			if dir == m.Dir || dir == filepath.Dir(dir) {
				break
			}
		}
		if !ours && !found {
			missing[m.Path] = true
		} else if found {
			delete(missing, m.Path)
		}
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for name := range missing {
			names = append(names, name)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("no licence file in: %s", strings.Join(names, ", "))
	}
	for _, file := range extra {
		files[file] = filepath.Base(file)
	}
	paths := make([]string, 0, len(files))
	for file := range files {
		paths = append(paths, file)
	}
	slices.SortFunc(paths, func(a, b string) int { return strings.Compare(files[a]+"\x00"+a, files[b]+"\x00"+b) })
	var text bytes.Buffer
	text.WriteString("Paperboat includes the following third-party software.\n")
	for _, file := range paths {
		body, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&text, "\n=== %s: %s ===\n\n%s\n", files[file], filepath.Base(file), bytes.TrimSpace(body))
	}
	return text.Bytes(), nil
}
