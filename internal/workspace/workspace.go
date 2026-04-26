package workspace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/parse"
)

// BuildConfig captures the build universe used for package membership.
type BuildConfig struct {
	GOOS       string
	GOARCH     string
	CGOEnabled string
	Tags       []string
}

func DefaultBuildConfig() BuildConfig {
	cgo := os.Getenv("CGO_ENABLED")
	if cgo == "" {
		cgo = "default"
	}
	return BuildConfig{
		GOOS:       runtime.GOOS,
		GOARCH:     runtime.GOARCH,
		CGOEnabled: cgo,
	}.Normalized()
}

func ParseBuildConfigOptions(data []byte, base BuildConfig) (BuildConfig, error) {
	var raw struct {
		GOOS       string   `json:"goos"`
		GOARCH     string   `json:"goarch"`
		CGOEnabled string   `json:"cgoEnabled"`
		BuildTags  []string `json:"buildTags"`
		Tags       []string `json:"tags"`
		Build      *struct {
			GOOS       string   `json:"goos"`
			GOARCH     string   `json:"goarch"`
			CGOEnabled string   `json:"cgoEnabled"`
			BuildTags  []string `json:"buildTags"`
			Tags       []string `json:"tags"`
		} `json:"build"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return BuildConfig{}, err
	}

	build := base
	apply := func(goos, goarch, cgo string, tags, buildTags []string) {
		if goos != "" {
			build.GOOS = goos
		}
		if goarch != "" {
			build.GOARCH = goarch
		}
		if cgo != "" {
			build.CGOEnabled = cgo
		}
		if len(tags) > 0 {
			build.Tags = tags
		}
		if len(buildTags) > 0 {
			build.Tags = buildTags
		}
	}
	apply(raw.GOOS, raw.GOARCH, raw.CGOEnabled, raw.Tags, raw.BuildTags)
	if raw.Build != nil {
		apply(raw.Build.GOOS, raw.Build.GOARCH, raw.Build.CGOEnabled, raw.Build.Tags, raw.Build.BuildTags)
	}
	return build.Normalized(), nil
}

func (c BuildConfig) Normalized() BuildConfig {
	if c.GOOS == "" {
		c.GOOS = runtime.GOOS
	}
	if c.GOARCH == "" {
		c.GOARCH = runtime.GOARCH
	}
	if c.CGOEnabled == "" {
		c.CGOEnabled = "default"
	}
	c.Tags = append([]string(nil), c.Tags...)
	slices.Sort(c.Tags)
	c.Tags = slices.Compact(c.Tags)
	return c
}

func (c BuildConfig) String() string {
	c = c.Normalized()
	return "goos=" + c.GOOS + ";goarch=" + c.GOARCH + ";tags=" + strings.Join(c.Tags, ",") + ";cgo=" + c.CGOEnabled
}

func (c BuildConfig) TagSatisfied(tag string) bool {
	c = c.Normalized()
	if tag == c.GOOS || tag == c.GOARCH {
		return true
	}
	if tag == "cgo" {
		return c.CGOEnabled == "1" || strings.EqualFold(c.CGOEnabled, "true")
	}
	return slices.Contains(c.Tags, tag)
}

func (c BuildConfig) FileIncluded(id golemfile.ID, constraints []string) (bool, error) {
	if !c.FilenameIncluded(id) {
		return false, nil
	}
	if len(constraints) == 0 {
		return true, nil
	}
	return parse.ConstraintsSatisfied(constraints, c.TagSatisfied)
}

func (c BuildConfig) FilenameIncluded(id golemfile.ID) bool {
	filename := string(id)
	if local, ok := LocalPath(id); ok {
		filename = local
	}
	base := filepath.Base(filename)
	name := strings.TrimSuffix(base, ".go")
	parts := strings.Split(name, "_")
	if len(parts) < 2 {
		return true
	}

	last := parts[len(parts)-1]
	if knownGOARCH(last) {
		if c.Normalized().GOARCH != last {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 {
		return true
	}

	last = parts[len(parts)-1]
	if knownGOOS(last) {
		return c.Normalized().GOOS == last
	}
	return true
}

type PackageInfo struct {
	ModuleRoot  string
	Dir         string
	Name        string
	Variant     string
	BuildConfig string
}

type DiskFile struct {
	ID      golemfile.ID
	Content []byte
}

func ModuleImportPaths(root string) ([]string, error) {
	modulePath, err := modulePath(root)
	if err != nil || modulePath == "" {
		return nil, err
	}

	seen := make(map[string]bool)
	var imports []string
	err = filepath.WalkDir(root, func(filename string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filename == root {
			return nil
		}
		if entry.IsDir() {
			if skipWorkspaceDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		dir := filepath.Dir(filename)
		if seen[dir] {
			return nil
		}
		seen[dir] = true
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		importPath := modulePath
		if rel != "." {
			importPath += "/" + filepath.ToSlash(rel)
		}
		imports = append(imports, importPath)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(imports)
	return imports, nil
}

func modulePath(root string) (string, error) {
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`), nil
		}
	}
	return "", scanner.Err()
}

func ScanPackageDir(dirURI string) ([]DiskFile, error) {
	dir, ok := LocalPath(golemfile.ID(dirURI))
	if !ok {
		return nil, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var files []DiskFile
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		content, err := os.ReadFile(filename)
		if err != nil {
			return nil, err
		}
		files = append(files, DiskFile{
			ID:      golemfile.ID(FileURI(filename)),
			Content: content,
		})
	}
	slices.SortFunc(files, func(a, b DiskFile) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return files, nil
}

func ScanWorkspace(rootURI string) ([]DiskFile, error) {
	root, ok := LocalPath(golemfile.ID(rootURI))
	if !ok {
		return nil, nil
	}

	var files []DiskFile
	err := filepath.WalkDir(root, func(filename string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filename == root {
			return nil
		}
		if entry.IsDir() {
			if skipWorkspaceDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		content, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		files = append(files, DiskFile{
			ID:      golemfile.ID(FileURI(filename)),
			Content: content,
		})
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	slices.SortFunc(files, func(a, b DiskFile) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return files, nil
}

func NewPackageInfo(id golemfile.ID, name string, config BuildConfig) PackageInfo {
	moduleRoot, ok := NearestModuleRoot(id)
	if !ok {
		moduleRoot = FileDir(id)
	} else {
		moduleRoot = FileURI(moduleRoot)
	}
	return PackageInfo{
		ModuleRoot:  moduleRoot,
		Dir:         FileDir(id),
		Name:        name,
		Variant:     PackageVariant(id, name),
		BuildConfig: config.String(),
	}
}

func (p PackageInfo) ID() string {
	if p.ModuleRoot == "" || p.Dir == "" || p.Name == "" || p.BuildConfig == "" {
		return ""
	}
	return p.ModuleRoot + "|" + p.Dir + "#" + p.Name + "|" + p.Variant + "|" + p.BuildConfig
}

func PackageVariant(id golemfile.ID, packageName string) string {
	if !IsTestFile(id) {
		return "regular"
	}
	if strings.HasSuffix(packageName, "_test") {
		return "external-test"
	}
	return "test"
}

func PackageVariantIncludes(target, candidate PackageInfo) bool {
	if target.ModuleRoot != candidate.ModuleRoot ||
		target.Dir != candidate.Dir ||
		target.BuildConfig != candidate.BuildConfig {
		return false
	}

	switch target.Variant {
	case "regular":
		return candidate.Variant == "regular" && candidate.Name == target.Name
	case "test":
		return (candidate.Variant == "regular" || candidate.Variant == "test") && candidate.Name == target.Name
	case "external-test":
		return candidate.Variant == "external-test" && candidate.Name == target.Name
	default:
		return false
	}
}

func IsTestFile(id golemfile.ID) bool {
	filename := string(id)
	if local, ok := LocalPath(id); ok {
		filename = local
	}
	return strings.HasSuffix(filepath.Base(filename), "_test.go")
}

func FileDir(id golemfile.ID) string {
	uri := string(id)
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme == "" {
		return path.Dir(uri)
	}
	parsed.Path = path.Dir(parsed.Path)
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func NearestModuleRoot(id golemfile.ID) (string, bool) {
	filename, ok := LocalPath(id)
	if !ok {
		return "", false
	}
	dir := filename
	if filepath.Ext(dir) != "" {
		dir = filepath.Dir(dir)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func LocalPath(id golemfile.ID) (string, bool) {
	parsed, err := url.Parse(string(id))
	if err != nil || parsed.Scheme != "file" {
		return "", false
	}
	return filepath.FromSlash(parsed.Path), true
}

func FileURI(filename string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(filename)}).String()
}

func knownGOOS(value string) bool {
	return slices.Contains(knownGOOSValues, value)
}

func knownGOARCH(value string) bool {
	return slices.Contains(knownGOARCHValues, value)
}

func skipWorkspaceDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".idea", ".vscode", "node_modules", "vendor", "testdata":
		return true
	default:
		return strings.HasPrefix(name, ".")
	}
}

var knownGOOSValues = []string{
	"aix",
	"android",
	"darwin",
	"dragonfly",
	"freebsd",
	"hurd",
	"illumos",
	"ios",
	"js",
	"linux",
	"netbsd",
	"openbsd",
	"plan9",
	"solaris",
	"wasip1",
	"windows",
	"zos",
}

var knownGOARCHValues = []string{
	"386",
	"amd64",
	"amd64p32",
	"arm",
	"arm64",
	"arm64be",
	"armbe",
	"loong64",
	"mips",
	"mips64",
	"mips64le",
	"mips64p32",
	"mips64p32le",
	"mipsle",
	"ppc",
	"ppc64",
	"ppc64le",
	"riscv",
	"riscv64",
	"s390",
	"s390x",
	"sparc",
	"sparc64",
	"wasm",
}
