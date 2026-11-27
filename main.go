// Command cssunused reports class selectors in an app's stylesheets that
// nothing renders, and the rules of the sheet that break its layered
// standard (see Lint).
//
// A stylesheet only grows when nothing distinguishes a live selector
// from a dead one. This makes that distinction checkable: it resolves
// each sheet into a flat list of class selectors, collects the names the
// app puts on an element, and prints the difference.
//
// It reads class positions, not words, so a name assembled at run time
// is invisible to it and reported as dead. There is no allowlist for
// that: every class the app renders is spelled out in a template, in a
// script, or in a Go lookup keyed by the value that used to be
// interpolated into the name. An allowlist is how a whole utility scale
// gets deleted as unused while a Sprintf goes on naming it.
//
// An app that serves the sheet of a Go module beside its own, or that
// renders the markup of a Go module, names the module with -module. The
// command then reads the module too: its .css files for the classes it
// defines, and its views, scripts, and Go for the classes it writes. A
// module rule that only the module's views write is not unused, and an
// app rule that styles a module class is live when the module writes
// that class. The lint reads the app's sheets only, because a module
// keeps the rules of its own repo.
//
// Usage:
//
//	cssunused -sheet ui/css/app.css [-sheet ...] [-root .] [-module path ...] [-module-dir dir ...] [-builder name ...]
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// list is a flag that can repeat.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func main() {
	log.SetFlags(0)

	var sheets, modules, moduleDirs, builders list
	root := flag.String("root", ".", "directory of the app's templates, scripts, and Go")
	flag.Var(&sheets, "sheet", "an app stylesheet to check; repeat for each sheet")
	flag.Var(&modules, "module", "a required Go module whose sheet the app serves; repeat for each module")
	flag.Var(&moduleDirs, "module-dir", "an outside directory that a -module replace may read; repeat for each directory")
	flag.Var(&builders, "builder", "a script function whose arguments hold a class; repeat for each")
	flag.Parse()
	if len(sheets) == 0 {
		log.Fatal("cssunused: name one or more -sheet files")
	}

	issues, err := run(*root, sheets, modules, moduleDirs, builders)
	if err != nil {
		log.Fatalf("cssunused: %v", err)
	}
	for _, line := range issues {
		fmt.Fprintln(os.Stderr, line)
	}
	if len(issues) > 0 {
		fmt.Fprintf(os.Stderr, "cssunused: %d issue(s)\n", len(issues))
		os.Exit(1)
	}
}

// run returns one line for each unused class and each lint violation,
// unused classes first.
func run(root string, sheets, modules, moduleDirs, builders []string) ([]string, error) {
	r, err := openRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	refs, err := refsInRoot(r, root, builders)
	if err != nil {
		return nil, err
	}
	var defined, violations []string
	// A class with __ in the app's markup fails once, not once for each
	// sheet.
	for _, v := range Lint(Sheet{}, refs) {
		violations = append(violations, "lint: "+v)
	}
	for _, path := range sheets {
		rel, err := relInRoot(root, path)
		if err != nil {
			return nil, err
		}
		sheet, err := readSheet(r, rel, path)
		if err != nil {
			return nil, err
		}
		defined = append(defined, sheet.Defined...)
		for _, v := range Lint(sheet, nil) {
			violations = append(violations, "lint: "+path+": "+v)
		}
	}
	for _, module := range modules {
		dir, err := moduleDir(root, module, moduleDirs)
		if err != nil {
			return nil, err
		}
		classes, moduleRefs, err := readModule(dir, builders)
		if err != nil {
			return nil, err
		}
		maps.Copy(refs, moduleRefs)
		defined = append(defined, classes...)
	}
	var out []string
	for _, c := range slices.Compact(slices.Sorted(slices.Values(defined))) {
		if !refs[c] {
			out = append(out, "unused: ."+c)
		}
	}
	return append(out, violations...), nil
}

// relInRoot returns path relative to root. A path outside root fails.
func relInRoot(root, path string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside %s", path, root)
	}
	return rel, nil
}

// readSheet parses the stylesheet at rel inside r. A sheet that is not
// a regular file, or that leaves r through a symlink, is an error.
func readSheet(r *os.Root, rel, display string) (Sheet, error) {
	fi, err := r.Lstat(rel)
	if err != nil {
		return Sheet{}, err
	}
	if !fi.Mode().IsRegular() {
		return Sheet{}, fmt.Errorf("%s is not a regular file", display)
	}
	src, err := readRegularFile(r, rel)
	if err != nil {
		return Sheet{}, err
	}
	sheet := ParseSheet(string(src))
	// A sheet with no classes means the file moved or the parse broke.
	// Reporting nothing would read as a pass.
	if len(sheet.Defined) == 0 {
		return Sheet{}, fmt.Errorf("no class selectors in %s", display)
	}
	return sheet, nil
}

// readModule reads the module in dir: the classes its sheets define, and
// the classes its views, scripts, and Go write.
//
// A module can ship no sheet. A package that writes markup can leave
// the colors to each app, and the app's sheet styles the classes the
// package writes. But a module that neither defines nor writes a class
// is an error, because the flag then names the wrong module.
//
// It reads every file of the module through an os.Root and starts no
// git.
func readModule(dir string, builders []string) ([]string, map[string]bool, error) {
	r, err := openRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	classes, err := moduleClasses(r)
	if err != nil {
		return nil, nil, err
	}
	paths, err := walkFiles(r)
	if err != nil {
		return nil, nil, err
	}
	refs, err := readRefs(r, paths, builders)
	if err != nil {
		return nil, nil, err
	}
	if len(classes) == 0 && len(refs) == 0 {
		return nil, nil, errors.New("no class defined or written in " + dir)
	}
	return classes, refs, nil
}

// moduleClasses is every class that a .css file of the module defines.
// It reads only regular files through r, as walkFiles does.
func moduleClasses(r *os.Root) ([]string, error) {
	var out []string
	err := fs.WalkDir(r.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && skipDirs[d.Name()] {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() || filepath.Ext(path) != ".css" {
			return nil
		}
		src, err := readRegularFile(r, path)
		if err != nil {
			return err
		}
		out = append(out, ParseSheet(string(src)).Defined...)
		return nil
	})
	return out, err
}

type goModule struct {
	Path    string    `json:"Path"`
	Version string    `json:"Version"`
	Dir     string    `json:"Dir"`
	Replace *goModule `json:"Replace"`
}

// moduleDir returns the resolved directory of a module the app
// requires. An unreplaced module must match its exact versioned
// directory in GOMODCACHE. A replaced module must lie inside a
// -module-dir directory, or inside a non-ignored, non-skipped
// subdirectory of -root. Authorization runs before EvalSymlinks so an
// unauthorized path leaks no outside filesystem metadata.
func moduleDir(root, module string, allowed []string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-json", module)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go list -m %s: %w", module, err)
	}
	var mod goModule
	if err := json.Unmarshal(out, &mod); err != nil {
		return "", fmt.Errorf("go list -m %s: %w", module, err)
	}
	dir := strings.TrimSpace(mod.Dir)
	// An empty Dir means the module is not downloaded, and reading no
	// module would report each of its rules as unused.
	if dir == "" {
		return "", fmt.Errorf("go list -m %s: no source directory; run go mod download", module)
	}
	cleanDir := filepath.Clean(dir)
	denied := fmt.Errorf("module %s directory %q is not allowed", module, dir)

	if mod.Replace == nil && mod.Path == module && mod.Version != "" &&
		!strings.ContainsAny(mod.Version, "/\\") && filepath.IsLocal(mod.Version) {
		if resolved, ok := matchModuleCache(root, module, mod.Version, cleanDir); ok {
			return resolved, nil
		}
	}

	for _, base := range allowed {
		if resolved, ok := matchAllowedDir(cleanDir, base); ok {
			return resolved, nil
		}
	}

	if resolved, ok := matchRootSubdir(root, cleanDir); ok {
		return resolved, nil
	}

	return "", denied
}

func matchModuleCache(root, module, version, cleanDir string) (string, bool) {
	cmd := exec.Command("go", "env", "GOMODCACHE")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	cache := strings.TrimSpace(string(out))
	if cache == "" {
		return "", false
	}
	suffix := filepath.FromSlash(escapeModPath(module)) + "@" + escapeModPath(version)
	expected := filepath.Clean(filepath.Join(cache, suffix))
	resCache, err := filepath.EvalSymlinks(cache)
	if err != nil {
		return "", false
	}
	expectedRes := filepath.Clean(filepath.Join(resCache, suffix))
	if cleanDir != expected && cleanDir != expectedRes {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return "", false
	}
	expResolved, err := filepath.EvalSymlinks(expected)
	if err != nil || resolved != expResolved {
		return "", false
	}
	return resolved, true
}

func matchAllowedDir(cleanDir, base string) (string, bool) {
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", false
	}
	resBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return "", false
	}
	if !withinDir(cleanDir, absBase) && !withinDir(cleanDir, resBase) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(cleanDir)
	if err != nil || !withinDir(resolved, resBase) {
		return "", false
	}
	return resolved, true
}

func matchRootSubdir(root, cleanDir string) (string, bool) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	resRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", false
	}
	var rel string
	if r, ok := strictSubdirRel(cleanDir, absRoot); ok {
		rel = r
	} else if r, ok := strictSubdirRel(cleanDir, resRoot); ok {
		rel = r
	} else {
		return "", false
	}
	if hasSkipDir(rel) || isGitIgnored(root, rel) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return "", false
	}
	relResolved, ok := strictSubdirRel(resolved, resRoot)
	if !ok || hasSkipDir(relResolved) || isGitIgnored(root, relResolved) {
		return "", false
	}
	return resolved, true
}

func strictSubdirRel(dir, base string) (string, bool) {
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", false
	}
	return rel, true
}

func hasSkipDir(rel string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if skipDirs[part] {
			return true
		}
	}
	return false
}

func isGitIgnored(root, rel string) bool {
	r, err := openRoot(root)
	if err != nil {
		return true
	}
	defer r.Close()
	fi, err := r.Lstat(".git")
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil || (!fi.IsDir() && !fi.Mode().IsRegular()) {
		return true
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return true
	}
	gitDir := filepath.Join(abs, ".git")
	cmd := exec.Command("git", "-c", "safe.bareRepository=explicit",
		"--git-dir="+gitDir, "--work-tree="+abs,
		"check-ignore", "-q", "--", rel)
	cmd.Dir = abs
	cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs))
	err = cmd.Run()
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	return true
}

// escapeModPath encodes uppercase ASCII letters as "!x" to match the
// directory layout Go uses in GOMODCACHE.
func escapeModPath(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte('!')
			b.WriteByte(c + 'a' - 'A')
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func withinDir(dir, base string) bool {
	rel, err := filepath.Rel(base, dir)
	if err != nil {
		return false
	}
	return rel == "." || filepath.IsLocal(rel)
}
