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

type moduleRequirement struct {
	Path    string
	Version string
}

type moduleReplace struct {
	OldPath    string
	OldVersion string
	NewPath    string
	NewVersion string
}

func ModuleImportPaths(root string) ([]string, error) {
	modulePath, err := ModulePath(root)
	if err != nil || modulePath == "" {
		return nil, err
	}
	return importPathsFromDir(root, modulePath)
}

func WorkspaceModuleImportPaths(root string) ([]string, error) {
	roots, err := WorkspaceModuleRoots(root)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var imports []string
	for _, moduleRoot := range roots {
		paths, err := ModuleImportPaths(moduleRoot)
		if err != nil {
			return nil, err
		}
		for _, importPath := range paths {
			if seen[importPath] {
				continue
			}
			seen[importPath] = true
			imports = append(imports, importPath)
		}
	}
	slices.Sort(imports)
	return imports, nil
}

func importPathsFromDir(root, modulePath string) ([]string, error) {
	seen := make(map[string]bool)
	var imports []string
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
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		content, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		if IsGeneratedGoFile(content) {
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

func ModulePath(root string) (string, error) {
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

func ImportPathDir(root, importPath string) (string, bool, error) {
	modulePath, err := ModulePath(root)
	if err != nil || modulePath == "" {
		return "", false, err
	}
	if importPath != modulePath && !strings.HasPrefix(importPath, modulePath+"/") {
		return "", false, nil
	}
	rel := strings.TrimPrefix(importPath, modulePath)
	rel = strings.TrimPrefix(rel, "/")
	dir := root
	if rel != "" {
		dir = filepath.Join(root, filepath.FromSlash(rel))
	}
	return FileURI(dir), true, nil
}

func WorkspaceImportPathDir(root, importPath string) (string, bool, error) {
	roots, err := WorkspaceModuleRoots(root)
	if err != nil {
		return "", false, err
	}
	for _, moduleRoot := range roots {
		dirURI, ok, err := ImportPathDir(moduleRoot, importPath)
		if err != nil || ok {
			return dirURI, ok, err
		}
	}
	return "", false, nil
}

func StandardImportPathDir(importPath string) (string, bool) {
	if importPath == "" || strings.HasPrefix(importPath, ".") || strings.Contains(importPath, "..") {
		return "", false
	}
	clean := path.Clean(importPath)
	if clean != importPath || path.IsAbs(clean) {
		return "", false
	}
	dir := filepath.Join(runtime.GOROOT(), "src", filepath.FromSlash(clean))
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return FileURI(dir), true
}

func VendorImportPathDir(root, importPath string) (string, bool) {
	if importPath == "" || strings.HasPrefix(importPath, ".") || strings.Contains(importPath, "..") {
		return "", false
	}
	clean := path.Clean(importPath)
	if clean != importPath || path.IsAbs(clean) {
		return "", false
	}
	dir := filepath.Join(root, "vendor", filepath.FromSlash(clean))
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return FileURI(dir), true
}

func VendorImportPaths(root string) ([]string, error) {
	vendorDir := filepath.Join(root, "vendor")
	if info, err := os.Stat(vendorDir); err != nil || !info.IsDir() {
		return nil, nil
	}
	seen := make(map[string]bool)
	var imports []string
	err := filepath.WalkDir(vendorDir, func(filename string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filename == vendorDir {
			return nil
		}
		if entry.IsDir() {
			if skipVendorDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		content, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		if IsGeneratedGoFile(content) {
			return nil
		}
		dir := filepath.Dir(filename)
		if seen[dir] {
			return nil
		}
		seen[dir] = true
		rel, err := filepath.Rel(vendorDir, dir)
		if err != nil {
			return err
		}
		imports = append(imports, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(imports)
	return imports, nil
}

func DependencyImportPathDir(root, importPath, moduleCache string) (string, bool, error) {
	replacements, err := ModuleReplacements(root)
	if err != nil {
		return "", false, err
	}
	requirements, err := ModuleRequirements(root)
	if err != nil {
		return "", false, err
	}
	requirement, ok := longestRequirement(importPath, requirements)
	if !ok {
		return "", false, nil
	}
	if moduleCache == "" {
		moduleCache = DefaultModuleCache()
	}
	rel := strings.TrimPrefix(importPath, requirement.Path)
	rel = strings.TrimPrefix(rel, "/")
	if replacement, ok := replacementForRequirement(requirement, replacements); ok {
		if dir, ok := replacementSourceDir(root, moduleCache, replacement); ok {
			if rel != "" {
				dir = filepath.Join(dir, filepath.FromSlash(rel))
			}
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				return FileURI(dir), true, nil
			}
		}
		return "", false, nil
	}

	dir := moduleCacheDir(moduleCache, requirement.Path, requirement.Version)
	if rel != "" {
		dir = filepath.Join(dir, filepath.FromSlash(rel))
	}
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return FileURI(dir), true, nil
	}
	return "", false, nil
}

func DependencyImportPaths(root, moduleCache string) ([]string, error) {
	replacements, err := ModuleReplacements(root)
	if err != nil {
		return nil, err
	}
	requirements, err := ModuleRequirements(root)
	if err != nil {
		return nil, err
	}
	if moduleCache == "" {
		moduleCache = DefaultModuleCache()
	}

	seen := make(map[string]bool)
	var imports []string
	addPackageRoot := func(modulePath, dir string) error {
		paths, err := importPathsFromDir(dir, modulePath)
		if err != nil {
			return err
		}
		for _, importPath := range paths {
			if seen[importPath] {
				continue
			}
			seen[importPath] = true
			imports = append(imports, importPath)
		}
		return nil
	}

	for _, requirement := range requirements {
		if replacement, ok := replacementForRequirement(requirement, replacements); ok {
			dir, ok := replacementSourceDir(root, moduleCache, replacement)
			if !ok {
				continue
			}
			if err := addPackageRoot(requirement.Path, dir); err != nil {
				return nil, err
			}
			continue
		}
		dir := moduleCacheDir(moduleCache, requirement.Path, requirement.Version)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if err := addPackageRoot(requirement.Path, dir); err != nil {
				return nil, err
			}
		}
	}

	slices.Sort(imports)
	return imports, nil
}

func ModuleRequirements(root string) ([]moduleRequirement, error) {
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var requirements []moduleRequirement
	inRequireBlock := false
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := stripGoModComment(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if inRequireBlock {
			if fields[0] == ")" {
				inRequireBlock = false
				continue
			}
			if len(fields) >= 2 {
				requirements = append(requirements, moduleRequirement{Path: strings.Trim(fields[0], `"`), Version: fields[1]})
			}
			continue
		}
		if fields[0] != "require" {
			continue
		}
		if len(fields) >= 2 && fields[1] == "(" {
			inRequireBlock = true
			continue
		}
		if len(fields) >= 3 {
			requirements = append(requirements, moduleRequirement{Path: strings.Trim(fields[1], `"`), Version: fields[2]})
		}
	}
	return requirements, scanner.Err()
}

func WorkspaceModuleRoots(root string) ([]string, error) {
	workFile, ok := NearestGoWork(root)
	if !ok {
		return nil, nil
	}
	dirs, err := WorkUseDirs(workFile)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	roots := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if seen[dir] {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			continue
		}
		seen[dir] = true
		roots = append(roots, dir)
	}
	slices.Sort(roots)
	return roots, nil
}

func NearestGoWork(root string) (string, bool) {
	dir := root
	for {
		filename := filepath.Join(dir, "go.work")
		if _, err := os.Stat(filename); err == nil {
			return filename, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func WorkUseDirs(workFile string) ([]string, error) {
	content, err := os.ReadFile(workFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	baseDir := filepath.Dir(workFile)
	var dirs []string
	inUseBlock := false
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := stripGoModComment(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if inUseBlock {
			if fields[0] == ")" {
				inUseBlock = false
				continue
			}
			if dir, ok := parseWorkUseDir(baseDir, fields[0]); ok {
				dirs = append(dirs, dir)
			}
			continue
		}
		if fields[0] != "use" {
			continue
		}
		if len(fields) >= 2 && fields[1] == "(" {
			inUseBlock = true
			continue
		}
		if len(fields) >= 2 {
			if dir, ok := parseWorkUseDir(baseDir, fields[1]); ok {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs, scanner.Err()
}

func ModuleReplacements(root string) ([]moduleReplace, error) {
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var replacements []moduleReplace
	inReplaceBlock := false
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := stripGoModComment(scanner.Text())
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if inReplaceBlock {
			if fields[0] == ")" {
				inReplaceBlock = false
				continue
			}
			if replacement, ok := parseReplaceFields(fields); ok {
				replacements = append(replacements, replacement)
			}
			continue
		}
		if fields[0] != "replace" {
			continue
		}
		if len(fields) >= 2 && fields[1] == "(" {
			inReplaceBlock = true
			continue
		}
		if replacement, ok := parseReplaceFields(fields[1:]); ok {
			replacements = append(replacements, replacement)
		}
	}
	return replacements, scanner.Err()
}

func DefaultModuleCache() string {
	if value := os.Getenv("GOMODCACHE"); value != "" {
		return value
	}
	if value := os.Getenv("GOPATH"); value != "" {
		parts := filepath.SplitList(value)
		if len(parts) > 0 && parts[0] != "" {
			return filepath.Join(parts[0], "pkg", "mod")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}

func EscapeModulePath(modulePath string) string {
	var b strings.Builder
	for _, r := range modulePath {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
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
		if IsGeneratedGoFile(content) {
			return nil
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

func FileInRoot(rootURI string, id golemfile.ID) bool {
	root, ok := LocalPath(golemfile.ID(rootURI))
	if !ok {
		return false
	}
	filename, ok := LocalPath(id)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(root, filename)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}

func IsGeneratedGoFile(content []byte) bool {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for line := 0; scanner.Scan() && line < 20; line++ {
		text := scanner.Text()
		if strings.HasPrefix(text, "package ") {
			return false
		}
		if strings.Contains(text, "Code generated ") && strings.Contains(text, "DO NOT EDIT.") {
			return true
		}
	}
	return false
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

func skipVendorDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", "testdata":
		return true
	default:
		return strings.HasPrefix(name, ".")
	}
}

func stripGoModComment(line string) string {
	if index := strings.Index(line, "//"); index >= 0 {
		line = line[:index]
	}
	return strings.TrimSpace(line)
}

func parseReplaceFields(fields []string) (moduleReplace, bool) {
	arrow := slices.Index(fields, "=>")
	if arrow < 0 || arrow+1 >= len(fields) {
		return moduleReplace{}, false
	}
	oldPath := strings.Trim(fields[0], `"`)
	oldVersion := ""
	if arrow == 2 {
		oldVersion = fields[1]
	}
	newPath := strings.Trim(fields[arrow+1], `"`)
	newVersion := ""
	if arrow+2 < len(fields) {
		newVersion = fields[arrow+2]
	}
	if oldPath == "" || newPath == "" || strings.Contains(newPath, "://") {
		return moduleReplace{}, false
	}
	return moduleReplace{
		OldPath:    oldPath,
		OldVersion: oldVersion,
		NewPath:    newPath,
		NewVersion: newVersion,
	}, true
}

func parseWorkUseDir(baseDir, value string) (string, bool) {
	value = strings.Trim(value, `"`)
	if value == "" || strings.Contains(value, "://") {
		return "", false
	}
	dir := filepath.FromSlash(value)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(baseDir, dir)
	}
	clean, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return "", false
	}
	return clean, true
}

func longestRequirement(importPath string, requirements []moduleRequirement) (moduleRequirement, bool) {
	var best moduleRequirement
	for _, requirement := range requirements {
		if !importPathMatchesModule(importPath, requirement.Path) {
			continue
		}
		if len(requirement.Path) > len(best.Path) {
			best = requirement
		}
	}
	return best, best.Path != ""
}

func replacementForRequirement(requirement moduleRequirement, replacements []moduleReplace) (moduleReplace, bool) {
	var best moduleReplace
	for _, replacement := range replacements {
		if replacement.OldVersion != "" && replacement.OldVersion != requirement.Version {
			continue
		}
		if !importPathMatchesModule(requirement.Path, replacement.OldPath) {
			continue
		}
		if len(replacement.OldPath) > len(best.OldPath) {
			best = replacement
		}
	}
	return best, best.OldPath != ""
}

func replacementSourceDir(root, moduleCache string, replacement moduleReplace) (string, bool) {
	if filepath.IsAbs(replacement.NewPath) || strings.HasPrefix(replacement.NewPath, ".") {
		dir := replacement.NewPath
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, true
		}
		return "", false
	}
	if replacement.NewVersion == "" {
		return "", false
	}
	dir := moduleCacheDir(moduleCache, replacement.NewPath, replacement.NewVersion)
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir, true
	}
	return "", false
}

func moduleCacheDir(moduleCache, modulePath, version string) string {
	return filepath.Join(moduleCache, EscapeModulePath(modulePath)+"@"+version)
}

func importPathMatchesModule(importPath, modulePath string) bool {
	return importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/")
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
