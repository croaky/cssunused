package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// skipDirs are directories whose contents cannot vouch for a selector.
var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
}

// Refs collects the class names the app can put on an element, read from
// the positions that put one there: a selector chain or a class attribute
// in a template, a className, a classList call, a class selector, or a
// class-taking builder in a script, and a class-named literal in Go.
// builders names the script functions whose argument list holds a class.
//
// Reading positions rather than words is what lets a dead selector be
// reported. A scan of every word in every template and string literal
// lets any English word vouch for a selector of the same name: .example,
// .hint, .indicator, and .tag are all ordinary words, and none of them
// could ever be reported.
//
// The cost is that a class assembled at run time is invisible here. That
// is the point. The answer is to spell the name in source, in a lookup
// that returns whole literals, rather than widen the scan until nothing
// can be reported.
func Refs(root string, builders []string) (map[string]bool, error) {
	r, err := openRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return refsInRoot(r, root, builders)
}

// openRoot opens dir as an os.Root. A dir that is a symlink fails,
// because os.OpenRoot follows symlinks in the root path. For a local
// relative dir, each component below the working directory must not be
// a symlink. For a dir starting with "..", each component below the
// leading ".." ancestor must not be a symlink. An absolute dir, or a
// ".." chain that reaches the filesystem root, checks each component
// below the nearest common ancestor with the working directory.
func openRoot(dir string) (*os.Root, error) {
	clean := filepath.Clean(dir)
	if filepath.IsLocal(clean) {
		if clean == "." {
			return os.OpenRoot(".")
		}
		return openNoSymlinks(".", clean)
	}
	if !filepath.IsAbs(clean) {
		base, rest := splitDotDot(clean)
		if rest != "" {
			if baseAbs, err := filepath.Abs(base); err == nil && baseAbs != filepath.Dir(baseAbs) {
				return openNoSymlinks(base, rest)
			}
		}
		abs, err := filepath.Abs(clean)
		if err != nil {
			return nil, err
		}
		return openAbsRoot(abs)
	}
	return openAbsRoot(clean)
}

// openAbsRoot opens clean, a cleaned absolute path, through an os.Root
// on the nearest common ancestor of the working directory and clean.
// Every component below that ancestor must not be a symlink. When only
// the filesystem root is shared, openAbsRoot checks every component
// below it, skipping a top-level system symlink such as /var.
func openAbsRoot(clean string) (*os.Root, error) {
	vol := filepath.VolumeName(clean)
	afterVol := strings.TrimPrefix(clean, vol)
	trimmed := strings.TrimPrefix(filepath.ToSlash(afterVol), "/")
	fsRoot := vol + string(filepath.Separator)
	if trimmed == "" {
		return os.OpenRoot(fsRoot)
	}
	parts := strings.Split(trimmed, "/")

	ancestors, err := wdAncestors()
	if err != nil {
		return nil, err
	}
	rootDepth := len(ancestors)
	if rootInfo, err := os.Stat(fsRoot); err == nil && os.SameFile(ancestors[len(ancestors)-1], rootInfo) {
		rootDepth = len(ancestors) - 1
	}

	bestDepth := len(ancestors)
	bestPart := -1
	prefix := fsRoot
	for i, part := range parts {
		prefix = filepath.Join(prefix, part)
		fi, err := os.Lstat(prefix)
		if err != nil {
			break
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			// Follow only a top-level system symlink (such as /var on
			// macOS) when more path components follow it.
			if i > 0 || len(parts) == 1 {
				break
			}
			fi, err = os.Stat(prefix)
			if err != nil {
				break
			}
		}
		for d, anc := range ancestors {
			if d >= bestDepth || d == rootDepth {
				break
			}
			if os.SameFile(anc, fi) {
				bestDepth = d
				bestPart = i
				break
			}
		}
	}

	if bestPart >= 0 {
		base := ancestorRel(bestDepth)
		if bestPart == len(parts)-1 {
			return os.OpenRoot(base)
		}
		rest := filepath.FromSlash(strings.Join(parts[bestPart+1:], "/"))
		return openNoSymlinks(base, rest)
	}

	base := fsRoot
	restParts := parts
	if len(parts) > 1 {
		if fi, err := os.Lstat(filepath.Join(fsRoot, parts[0])); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			base = filepath.Join(fsRoot, parts[0])
			restParts = parts[1:]
		}
	}
	return openNoSymlinks(base, filepath.FromSlash(strings.Join(restParts, "/")))
}

// wdAncestors returns the file identity of the working directory and
// each parent up to the filesystem root, ordered from "." outward.
func wdAncestors() ([]os.FileInfo, error) {
	var out []os.FileInfo
	rel := "."
	for {
		fi, err := os.Stat(rel)
		if err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		if len(out) > 0 && os.SameFile(out[len(out)-1], fi) {
			return out, nil
		}
		out = append(out, fi)
		if rel == "." {
			rel = ".."
		} else {
			rel = filepath.Join(rel, "..")
		}
	}
}

// ancestorRel returns the relative path from "." to the ancestor at
// depth parent steps above it.
func ancestorRel(depth int) string {
	if depth == 0 {
		return "."
	}
	return filepath.FromSlash(strings.TrimSuffix(strings.Repeat("../", depth), "/"))
}

// openNoSymlinks opens rel under base after checking that no component
// of rel is a symlink.
func openNoSymlinks(base, rel string) (*os.Root, error) {
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var prefix string
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		prefix = filepath.Join(prefix, part)
		fi, err := r.Lstat(prefix)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink", filepath.Join(base, prefix))
		}
	}
	return r.OpenRoot(rel)
}

// splitDotDot splits a cleaned relative path into its leading ".."
// segments and the remaining path below them.
func splitDotDot(clean string) (string, string) {
	parts := strings.Split(filepath.ToSlash(clean), "/")
	i := 0
	for i < len(parts) && parts[i] == ".." {
		i++
	}
	return filepath.FromSlash(strings.Join(parts[:i], "/")),
		filepath.FromSlash(strings.Join(parts[i:], "/"))
}

// readRegularFile opens path through r, confirms on the opened file
// that it is a regular file, and returns its contents. A file larger
// than maxFileBytes is an error. The limit applies during the read.
func readRegularFile(r *os.Root, path string) ([]byte, error) {
	f, err := r.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFileBytes {
		return nil, fmt.Errorf("%s: file is larger than %d bytes", path, maxFileBytes)
	}
	return b, nil
}

func refsInRoot(r *os.Root, root string, builders []string) (map[string]bool, error) {
	paths, err := sourceFiles(r, root)
	if err != nil {
		return nil, err
	}
	return readRefs(r, paths, builders)
}

// readRefs collects the class names that the files at paths write.
func readRefs(r *os.Root, paths, builders []string) (map[string]bool, error) {
	builderRE := builderPattern(builders)
	out := map[string]bool{}
	for _, path := range paths {
		ext := filepath.Ext(path)
		switch ext {
		case ".hml", ".html", ".go", ".ts", ".js":
		default:
			continue
		}
		b, err := readRegularFile(r, path)
		if err != nil {
			return nil, err
		}
		text := string(b)
		switch ext {
		case ".hml":
			// A template names a class in a selector chain or a class
			// attribute, and its `:javascript` block names one however
			// a script does, so both readings run over the whole file.
			add(out, hmlClasses(text))
			add(out, scriptClasses(text, builderRE))
		case ".html":
			add(out, attrClasses(text))
		case ".ts", ".js":
			add(out, scriptClasses(text, builderRE))
		case ".go":
			classes, err := goClasses(path, text)
			if err != nil {
				return nil, err
			}
			add(out, classes)
		}
	}
	return out, nil
}

// sourceFiles lists the files under root that can name a class.
//
// When root holds a .git entry, it lists what git does: the tracked
// files and the untracked ones that .gitignore does not cover. A build
// writes its output to an ignored directory, and a stale bundle there
// still names the classes of an old version of the app. A new file
// counts before git add, so a check run before a commit sees it.
// Otherwise it lists every file.
//
// git reads its repository only from the .git entry of root, and only
// when that entry is a directory or a regular file (a gitfile). The
// files of root come from the change under check, which can hold the
// HEAD, objects, refs, and config of a bare repository. A config there
// can name a helper, such as core.fsmonitor, that git runs. So git gets
// an explicit --git-dir and does no discovery. When git rejects the
// .git entry, such as an empty directory, git fails and the run fails.
// git does not fall back to root as a bare repository.
func sourceFiles(r *os.Root, root string) ([]string, error) {
	fi, err := r.Lstat(".git")
	if errors.Is(err, fs.ErrNotExist) {
		return walkFiles(r)
	}
	if err != nil {
		return nil, err
	}
	// git reads a relative --git-dir from its own directory, and
	// GIT_CEILING_DIRECTORIES ignores a relative path.
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	gitDir := filepath.Join(abs, ".git")
	if !fi.IsDir() && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a directory or a regular file", gitDir)
	}
	// safe.bareRepository is read only from protected config, and -c is
	// protected. It needs git 2.38 or later.
	cmd := exec.Command("git", "-c", "safe.bareRepository=explicit",
		"--git-dir="+gitDir, "--work-tree="+abs,
		"ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = abs
	cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs))
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}
	var paths []string
	for rel := range bytes.SplitSeq(bytes.TrimSuffix(out, []byte{0}), []byte{0}) {
		name := string(rel)
		if name == "" || inSkipDir(name) {
			continue
		}
		// git lists a tracked file that the work tree deleted, and a
		// symlink, which r.Lstat does not follow and refuses when any
		// parent symlink leaves r.
		if fi, err := r.Lstat(name); err == nil && fi.Mode().IsRegular() {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

// walkFiles lists every regular file under r outside skipDirs.
//
// A listing skips a symlink, a device, a FIFO, and a socket, here and in
// sourceFiles. The change under check can hold a symlink, since git
// stores its target as content. A read through it would read a file
// outside the root, or a device that never ends.
func walkFiles(r *os.Root) ([]string, error) {
	var paths []string
	err := fs.WalkDir(r.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && skipDirs[d.Name()] {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	return paths, err
}

// inSkipDir reports whether a slash-separated relative path sits in one
// of skipDirs.
func inSkipDir(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, dir := range parts[:len(parts)-1] {
		if skipDirs[dir] {
			return true
		}
	}
	return false
}

func add(out map[string]bool, classes []string) {
	for _, c := range classes {
		if c != "" {
			out[c] = true
		}
	}
}

// name is a class name: a CSS identifier, which can lead with a hyphen
// (`-mt-h` is a negative margin utility).
const name = `-?[A-Za-z_][A-Za-z0-9_-]*`

var (
	// chainRE matches the selector at the head of an hml line: an
	// optional tag, then the `.class` and `#id` chain hung off it, as in
	// `%header.card-header.flex`, `.mb-1.flex-2`, or `#team_warning.hidden`.
	chainRE = regexp.MustCompile(`(?m)^[ \t]*(?:[=-][ \t]+)?(?:%[A-Za-z][A-Za-z0-9]*)?((?:[.#]` + name + `)+)`)
	// nameRE picks the names out of one chain, dropping the `#id` ones.
	nameRE = regexp.MustCompile(`([.#])(` + name + `)`)
	// classAttrRE matches a class attribute's literal: hml's `class: "..."`,
	// which covers `%span{ class: "tag" }` and a mount's
	// `html: {class: "typeahead"}`, and html's `class="..."`. `klass` is the
	// same thing under the name a partial's local wears, since `class` is
	// the attribute it ends up in.
	classAttrRE = regexp.MustCompile(`(?:class|klass)\s*[:=]\s*("[^"]*"|'[^']*')`)
	// classNameRE matches a className assignment or property.
	classNameRE = regexp.MustCompile("className\\s*[:=]\\s*(\"[^\"]*\"|'[^']*'|`[^`]*`)")
	// classListRE matches the whole argument list of a classList call, so
	// every name in an add("a", "b") lands.
	classListRE = regexp.MustCompile(`classList\.[A-Za-z]+\(([^)]*)\)`)
	// selectorRE matches the selector string handed to a DOM query. A
	// generic type argument can sit between the name and the paren, as in
	// querySelector<HTMLElement>(".drawer").
	selectorRE = regexp.MustCompile("(?:querySelectorAll|querySelector|closest|matches)\\s*(?:<[^<>()]*>)?\\s*\\(\\s*(\"[^\"]*\"|'[^']*'|`[^`]*`)")
	// litRE matches a quoted literal, for the argument lists captured whole.
	litRE = regexp.MustCompile("\"[^\"]*\"|'[^']*'|`[^`]*`")
	// classInSelectorRE matches one `.class` inside a selector string.
	classInSelectorRE = regexp.MustCompile(`\.(` + name + `)`)
	// interpRE matches the interpolations a class string can carry, in hml
	// (`#{...}`) and in a template literal (`${...}`). The names around
	// one still count; the hole itself names nothing.
	interpRE = regexp.MustCompile(`[#$]\{[^}]*\}`)
)

// builderPattern matches a call to one of the element builders that take
// a class string, such as `div("row")`. A widget built through them names
// its classes there and nowhere else. The argument list is captured whole,
// because the class can be picked by a conditional inside the call. No
// builders means no pattern.
func builderPattern(builders []string) *regexp.Regexp {
	if len(builders) == 0 {
		return nil
	}
	quoted := make([]string, 0, len(builders))
	for _, b := range builders {
		quoted = append(quoted, regexp.QuoteMeta(b))
	}
	return regexp.MustCompile(`\b(?:` + strings.Join(quoted, "|") + `)\(([^)]*)\)`)
}

// hmlClasses reads the class names a template writes into markup: the
// chain at the head of a line, and the literal part of a class attribute.
func hmlClasses(src string) []string {
	var out []string
	for _, m := range chainRE.FindAllStringSubmatch(src, -1) {
		for _, name := range nameRE.FindAllStringSubmatch(m[1], -1) {
			if name[1] == "." {
				out = append(out, name[2])
			}
		}
	}
	return append(out, attrClasses(src)...)
}

// attrClasses reads the class names out of every class attribute.
func attrClasses(src string) []string {
	var out []string
	for _, m := range classAttrRE.FindAllStringSubmatch(src, -1) {
		out = append(out, words(m[1])...)
	}
	return out
}

// scriptClasses reads the class names a script names: a className, the
// arguments of a classList call, the class selectors in a DOM query, and
// the class argument of an element builder.
func scriptClasses(src string, builderRE *regexp.Regexp) []string {
	var out []string
	for _, m := range classNameRE.FindAllStringSubmatch(src, -1) {
		out = append(out, words(m[1])...)
	}
	calls := classListRE.FindAllStringSubmatch(src, -1)
	if builderRE != nil {
		calls = append(calls, builderRE.FindAllStringSubmatch(src, -1)...)
	}
	for _, m := range calls {
		for _, lit := range litRE.FindAllString(m[1], -1) {
			out = append(out, words(lit)...)
		}
	}
	for _, m := range selectorRE.FindAllStringSubmatch(src, -1) {
		for _, name := range classInSelectorRE.FindAllStringSubmatch(m[1], -1) {
			out = append(out, name[1])
		}
	}
	return out
}

// The bounds of a file under check.
//
// maxFileBytes bounds the memory that one file takes. The .hml readers
// use up to 36 times the size of a file. It also bounds the recursion
// inside go/parser, which the caller cannot reach: a level of the tree
// takes at least two bytes of source. A deeply recursive read overflows
// the stack, which kills the process and no recover catches.
//
// maxGoDepth bounds the walk of the tree. It is the nesting limit of
// go/parser, which does not count every construct, such as a union.
//
// maxGoParse bounds the time of one parse. The error recovery of
// go/parser is quadratic on some malformed files.
const (
	maxFileBytes = 4 << 20
	maxGoDepth   = 100_000
	maxGoParse   = 10 * time.Second
)

// parseGo parses src, and fails when the parse takes more than limit.
// go/parser cannot be stopped, so its goroutine runs on until the
// process exits with the error.
func parseGo(path, src string, limit time.Duration) (*ast.File, error) {
	var file *ast.File
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Object resolution recurses over the whole tree, and nothing
		// here reads what it records.
		file, err = parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	}()
	select {
	case <-done:
		return file, err
	case <-time.After(limit):
		return nil, fmt.Errorf("%s: parse takes more than %s", path, limit)
	}
}

// inspect calls f for each node under root, as ast.Inspect does. It
// reports false if the tree is deeper than maxGoDepth, and then f did
// not see every node.
func inspect(root ast.Node, f func(ast.Node)) bool {
	depth, ok := 0, true
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			depth--
			return true
		}
		if !ok || depth >= maxGoDepth {
			ok = false
			return false
		}
		depth++
		f(n)
		return true
	})
	return ok
}

// goClasses reads the class names a Go file writes: the literals a
// function named for a class returns, the literal a template local named
// for a class holds, the literal a variable or a field named for a
// class is assigned, and the value of a const or a var named for a
// class. Handlers hand a class to a template one of those ways, and a
// package that writes markup names each class once as a const.
func goClasses(path, src string) ([]string, error) {
	file, err := parseGo(path, src, maxGoParse)
	if err != nil {
		return nil, err
	}
	var out []string
	// The walk of a function body starts inside the walk of the file, so
	// its depth is within the bound that the outer walk checks.
	ok := inspect(file, func(n ast.Node) {
		switch node := n.(type) {
		case *ast.FuncDecl:
			if node.Body == nil || !isClassName(node.Name.Name) {
				return
			}
			inspect(node.Body, func(inner ast.Node) {
				if lit, ok := inner.(*ast.BasicLit); ok {
					out = append(out, words(lit.Value)...)
				}
			})
		case *ast.KeyValueExpr:
			lit, ok := node.Value.(*ast.BasicLit)
			if !ok {
				return
			}
			switch key := node.Key.(type) {
			case *ast.BasicLit:
				if isClassName(key.Value) {
					out = append(out, words(lit.Value)...)
				}
			case *ast.Ident:
				if isClassName(key.Name) {
					out = append(out, words(lit.Value)...)
				}
			}
		case *ast.ValueSpec:
			for i, ident := range node.Names {
				if i >= len(node.Values) || !isClassName(ident.Name) {
					continue
				}
				if lit, ok := node.Values[i].(*ast.BasicLit); ok {
					out = append(out, words(lit.Value)...)
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if i >= len(node.Rhs) {
					break
				}
				// A variable (mainClass := ...) or a field set through a
				// selector (sc.Class = ...).
				var lhsName string
				switch l := lhs.(type) {
				case *ast.Ident:
					lhsName = l.Name
				case *ast.SelectorExpr:
					lhsName = l.Sel.Name
				}
				if !isClassName(lhsName) {
					continue
				}
				if lit, ok := node.Rhs[i].(*ast.BasicLit); ok {
					out = append(out, words(lit.Value)...)
				}
			}
		}
	})
	if !ok {
		return nil, fmt.Errorf("%s: syntax tree is deeper than %d levels", path, maxGoDepth)
	}
	return out, nil
}

// isClassName reports whether a Go name says its value is a class: a
// function like StatusClass, a map key like "status_dot_class", a struct
// field like StatusClasses.
func isClassName(name string) bool {
	return strings.Contains(strings.ToLower(name), "class")
}

// words splits a quoted class string into names, dropping the quotes and
// any interpolation hole.
func words(lit string) []string {
	if unquoted, err := strconv.Unquote(lit); err == nil {
		lit = unquoted
	} else {
		lit = strings.Trim(lit, "\"'`")
	}
	return strings.Fields(interpRE.ReplaceAllString(lit, " "))
}
