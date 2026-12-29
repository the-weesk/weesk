package front

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"weesk/res/debug"
	"weesk/res/errors"
	"weesk/res/stdlib"
	"weesk/res/utils"
)

type LoadedModule struct {
	Path    string
	Program *Program
	Imports []string
}

type ImportManager struct {
	resolver        *ModuleResolver
	loaded          map[string]*LoadedModule
	importedFuncs   []*Function
	importedObjects []*ObjectDecl
	importedEnums   []*EnumDecl
	mu              sync.Mutex
	baseDir         string
	globalAliases   map[string]string // alias.name -> prefixed_name (для глобалов)
	objectAliases   map[string]string // alias.name -> prefixed_name (для объектов)
	enumAliases     map[string]string // alias.name -> prefixed_name (для enum)
	selectiveNames  map[string]string // имя -> путь модуля (для селективных импортов)
	mainImportPaths map[string]bool
	libsDir         string
	dependencies    []string
}

func NewImportManager(baseDir string) *ImportManager {
	return &ImportManager{
		resolver:        NewModuleResolver(baseDir),
		loaded:          make(map[string]*LoadedModule),
		importedFuncs:   []*Function{},
		importedObjects: []*ObjectDecl{},
		importedEnums:   []*EnumDecl{},
		baseDir:         baseDir,
		mainImportPaths: make(map[string]bool),
		globalAliases:   make(map[string]string),
		objectAliases:   make(map[string]string),
		enumAliases:     make(map[string]string),
		selectiveNames:  make(map[string]string),
	}
}

// SetLibraryConfig прокидывает настройки библиотек из manifest.weesk.
func (im *ImportManager) SetLibraryConfig(projectDir, libsDir string, dependencies []string) {
	im.mu.Lock()
	defer im.mu.Unlock()

	if libsDir == "" {
		libsDir = "libs/"
	}
	if !filepath.IsAbs(libsDir) {
		libsDir = filepath.Join(projectDir, libsDir)
	}
	im.libsDir = libsDir
	im.dependencies = dependencies
}

func appendUniqueGlobalVars(dst []*VarDecl, src *VarDecl) []*VarDecl {
	if src == nil {
		return dst
	}
	for _, v := range dst {
		if v.Name == src.Name {
			return dst
		}
	}
	return append(dst, src)
}

func appendUniqueObjects(dst []*ObjectDecl, src *ObjectDecl) []*ObjectDecl {
	if src == nil {
		return dst
	}
	for _, o := range dst {
		if o.Name == src.Name {
			return dst
		}
	}
	return append(dst, src)
}

func appendUniqueEnums(dst []*EnumDecl, src *EnumDecl) []*EnumDecl {
	if src == nil {
		return dst
	}
	for _, e := range dst {
		if e.Name == src.Name {
			return dst
		}
	}
	return append(dst, src)
}

// enrichParserWithImport — регистрирует экспортируемые enum-значения и объекты
// из subProg в парсере потребителя, учитывая видимость импорта.
func (im *ImportManager) enrichParserWithImport(
	parser *Parser, imp *Import, subProg *Program, alias string, isGlobal bool,
) {
	if len(imp.Items) > 0 {
		// Селективный импорт { Name1, Name2 }
		for _, item := range imp.Items {
			for _, enum := range subProg.Enums {
				if enum.Name == item.Name && enum.IsExport {
					for _, v := range enum.Values {
						if v != nil {
							parser.AddEnumValue(v.Name)
						}
					}
				}
			}
			for _, obj := range subProg.Objects {
				if obj.Name == item.Name && obj.IsExport {
					parser.AddObjectName(obj.Name)
				}
			}
		}
	} else {
		// Обычный или # глобальный импорт
		for _, enum := range subProg.Enums {
			if enum.IsExport {
				for _, v := range enum.Values {
					if v != nil {
						parser.AddEnumValue(v.Name)
					}
				}
			}
		}
		for _, obj := range subProg.Objects {
			if obj.IsExport {
				if isGlobal {
					parser.AddObjectName(obj.Name)
				} else {
					parser.AddQualObjectName(alias + "." + obj.Name)
				}
			}
		}
	}
}

func (im *ImportManager) LoadMain(path string) (*Program, error) {
	im.loaded = make(map[string]*LoadedModule)
	im.importedFuncs = []*Function{}
	im.importedObjects = []*ObjectDecl{}
	im.importedEnums = []*EnumDecl{}
	im.baseDir = filepath.Dir(path)
	im.resolver.SetBaseDir(im.baseDir)
	im.resolver.ClearCache()

	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read main file %s: %v", path, err)
	}

	parser := NewParserWithFile(string(content), path)

	// ═══════════════════════════════════════════════════════════
	// Проход 1: только импорты
	// ═══════════════════════════════════════════════════════════
	imports := parser.ParseImports()
	if errors.HasFatal() {
		return nil, fmt.Errorf("failed to parse imports in main file")
	}

	im.mainImportPaths = make(map[string]bool)
	for _, imp := range imports {
		im.mainImportPaths[imp.Path] = true
	}

	// Загружаем импорты и обогащаем парсер enum-значениями/объектами
	visited := make(map[string]bool)
	for _, imp := range imports {
		subProg, err := im.loadModuleInternal(imp.Path, visited)
		if err != nil {
			return nil, err
		}

		alias := imp.Alias
		isGlobal := imp.All
		if alias == "" {
			alias = utils.ModuleName(imp.Path)
		}

		im.enrichParserWithImport(parser, imp, subProg, alias, isGlobal)
	}

	// ═══════════════════════════════════════════════════════════
	// Проход 2: парсим объявления и тела функций
	// ═══════════════════════════════════════════════════════════
	mainProg := parser.ParseRest(imports)
	if mainProg == nil {
		return nil, fmt.Errorf("failed to parse main file: %s", path)
	}

	// === Склейка результатов импортов (без изменений) ===
	for _, imp := range imports {
		subProg := im.loaded[imp.Path].Program

		mainProg.GlobalIncludeC = appendUniqueStrings(mainProg.GlobalIncludeC, subProg.GlobalIncludeC)
		mainProg.ErrorDecls = appendUniqueErrors(mainProg.ErrorDecls, subProg.ErrorDecls)

		alias := imp.Alias
		isGlobal := imp.All
		if alias == "" {
			alias = utils.ModuleName(imp.Path)
		}

		if len(imp.Items) > 0 {
			for _, item := range imp.Items {
				found := false
				for _, fn := range subProg.Functions {
					if fn.Name == item.Name && fn.IsExport {
						im.importedFuncs = append(im.importedFuncs, fn)
						im.selectiveNames[item.Name] = imp.Path
						found = true
						break
					}
				}
				if found {
					continue
				}
				for _, gv := range subProg.GlobalVars {
					if gv.Name == item.Name && gv.IsExport {
						mainProg.GlobalVars = appendUniqueGlobalVars(mainProg.GlobalVars, gv)
						im.selectiveNames[item.Name] = imp.Path
						found = true
						break
					}
				}
				if found {
					continue
				}
				for _, obj := range subProg.Objects {
					if obj.Name == item.Name && obj.IsExport {
						im.importedObjects = append(im.importedObjects, obj)
						im.selectiveNames[item.Name] = imp.Path
						found = true
						break
					}
				}
				if found {
					continue
				}
				for _, enum := range subProg.Enums {
					if enum.Name == item.Name && enum.IsExport {
						im.importedEnums = append(im.importedEnums, enum)
						im.selectiveNames[item.Name] = imp.Path
						found = true
						break
					}
				}
				if !found {
					return nil, fmt.Errorf("selective import: '%s' not found in module '%s'", item.Name, imp.Path)
				}
			}
			continue
		}

		// Обычный / глобальный импорт
		for _, gv := range subProg.GlobalVars {
			if gv.IsExport {
				prefixed := *gv
				if isGlobal {
					prefixed.Name = gv.Name
					im.globalAliases[gv.Name] = gv.Name
				} else {
					prefixed.Name = utils.GlobalVarName(utils.ModuleName(imp.Path), gv.Name)
					im.globalAliases[utils.GlobalVarAlias(alias, gv.Name)] = prefixed.Name
				}
				mainProg.GlobalVars = appendUniqueGlobalVars(mainProg.GlobalVars, &prefixed)
			}
		}
		for _, fn := range subProg.Functions {
			if fn.IsExport {
				im.importedFuncs = append(im.importedFuncs, fn)
			}
		}
		for _, obj := range subProg.Objects {
			if obj.IsExport {
				im.importedObjects = append(im.importedObjects, obj)
				if isGlobal {
					im.objectAliases[obj.Name] = obj.Name
				} else {
					im.objectAliases[alias+"."+obj.Name] = obj.Name
				}
			}
		}
		for _, enum := range subProg.Enums {
			if enum.IsExport {
				im.importedEnums = append(im.importedEnums, enum)
				if isGlobal {
					im.enumAliases[enum.Name] = enum.Name
				} else {
					im.enumAliases[alias+"."+enum.Name] = enum.Name
				}
			}
		}
	}

	mainProg.AllFunctions = make([]*Function, 0, len(mainProg.Functions)+len(im.importedFuncs))
	mainProg.AllFunctions = append(mainProg.AllFunctions, mainProg.Functions...)
	mainProg.AllFunctions = append(mainProg.AllFunctions, im.importedFuncs...)

	debug.Debug("LoadMain: Functions=%d ImportedFuncs=%d GlobalVars=%d Objects=%d Enums=%d AllFunctions=%d\n",
		len(mainProg.Functions), len(im.importedFuncs), len(mainProg.GlobalVars),
		len(mainProg.Objects), len(mainProg.Enums), len(mainProg.AllFunctions))
	return mainProg, nil
}

// GetLoadedModule — программа загруженного модуля по пути импорта (или nil).
func (im *ImportManager) GetLoadedModule(path string) *Program {
	im.mu.Lock()
	defer im.mu.Unlock()
	if mod, ok := im.loaded[path]; ok && mod != nil {
		return mod.Program
	}
	return nil
}

// GetGlobalAlias — возвращает уникальное имя глобала модуля (например, "math.PI" → "math_PI").
func (im *ImportManager) GetGlobalAlias(fullName string) (string, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	name, ok := im.globalAliases[fullName]
	return name, ok
}

// GetObjectAlias — возвращает имя объекта по квалифицированному имени.
func (im *ImportManager) GetObjectAlias(fullName string) (string, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	name, ok := im.objectAliases[fullName]
	return name, ok
}

// GetEnumAlias — возвращает имя enum по квалифицированному имени.
func (im *ImportManager) GetEnumAlias(fullName string) (string, bool) {
	im.mu.Lock()
	defer im.mu.Unlock()
	name, ok := im.enumAliases[fullName]
	return name, ok
}

// GetModulePath — разрешённый путь исходника загруженного модуля ("" если не загружен).
func (im *ImportManager) GetModulePath(importPath string) string {
	im.mu.Lock()
	defer im.mu.Unlock()
	if mod, ok := im.loaded[importPath]; ok && mod != nil {
		return mod.Path
	}
	return ""
}

// GetGlobalVar — ищет глобал модуля по alias и имени.
func (im *ImportManager) GetGlobalVar(alias, name string) *VarDecl {
	im.mu.Lock()
	defer im.mu.Unlock()
	fullName := alias + "." + name
	if _, ok := im.globalAliases[fullName]; !ok {
		return nil
	}
	for _, mod := range im.loaded {
		for _, gv := range mod.Program.GlobalVars {
			if gv.Name == name && gv.IsExport {
				return gv
			}
		}
	}
	return nil
}

// FindObject — ищет объект по имени (сначала селективные, потом обычные).
func (im *ImportManager) FindObject(name string) *ObjectDecl {
	im.mu.Lock()
	defer im.mu.Unlock()

	// Сначала проверяем селективные импорты
	if path, ok := im.selectiveNames[name]; ok {
		if mod := im.loaded[path]; mod != nil {
			for _, obj := range mod.Program.Objects {
				if obj.Name == name && obj.IsExport {
					return obj
				}
			}
		}
	}

	// Потом ищем среди всех импортированных
	for _, obj := range im.importedObjects {
		if obj.Name == name {
			return obj
		}
	}
	return nil
}

// FindEnum — ищет enum по имени (сначала селективные, потом обычные).
func (im *ImportManager) FindEnum(name string) *EnumDecl {
	im.mu.Lock()
	defer im.mu.Unlock()

	// Сначала проверяем селективные импорты
	if path, ok := im.selectiveNames[name]; ok {
		if mod := im.loaded[path]; mod != nil {
			for _, enum := range mod.Program.Enums {
				if enum.Name == name && enum.IsExport {
					return enum
				}
			}
		}
	}

	// Потом ищем среди всех импортированных
	for _, enum := range im.importedEnums {
		if enum.Name == name {
			return enum
		}
	}
	return nil
}

func (im *ImportManager) loadModuleInternal(path string, visited map[string]bool) (*Program, error) {
	if visited[path] {
		return nil, fmt.Errorf("circular import detected: %s", path)
	}
	if loaded, ok := im.loaded[path]; ok {
		return loaded.Program, nil
	}

	// Библиотека — отдельный путь, без парсинга
	if strings.HasPrefix(path, "lib:") {
		return im.loadLibraryInternal(path, visited)
	}

	fullPath, found, builtin := im.resolver.Resolve(path)
	if !found {
		return nil, fmt.Errorf("module not found: %s", path)
	}

	var content string
	if builtin {
		var ok bool
		content, ok = stdlib.GetModule(path)
		if !ok {
			return nil, fmt.Errorf("builtin module not found: %s", path)
		}
	} else {
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("cannot read module %s: %v", path, err)
		}
		content = string(data)
	}

	var parser *Parser
	if builtin {
		parser = NewParserWithFile(content, "<builtin:"+path+">")
	} else {
		parser = NewParserWithFile(content, fullPath)
	}

	// ═══════════════════════════════════════════════════════════
	// Проход 1: только импорты
	// ═══════════════════════════════════════════════════════════
	imports := parser.ParseImports()
	if errors.HasFatal() {
		return nil, fmt.Errorf("failed to parse imports in %s", path)
	}

	visited[path] = true

	// Загружаем зависимости и обогащаем парсер
	for _, imp := range imports {
		subProg, err := im.loadModuleInternal(imp.Path, visited)
		if err != nil {
			return nil, err
		}

		alias := imp.Alias
		isGlobal := imp.All
		if alias == "" {
			alias = utils.ModuleName(imp.Path)
		}

		im.enrichParserWithImport(parser, imp, subProg, alias, isGlobal)
	}

	// ═══════════════════════════════════════════════════════════
	// Проход 2: парсим объявления и тела
	// ═══════════════════════════════════════════════════════════
	prog := parser.ParseRest(imports)
	if prog == nil {
		return nil, fmt.Errorf("failed to parse module: %s", path)
	}

	ownModule := GetModuleName(path)
	for _, fn := range prog.Functions {
		fn.Module = ownModule
	}

	// Склейка результатов зависимостей
	for _, imp := range imports {
		subProg := im.loaded[imp.Path].Program
		prog.GlobalIncludeC = appendUniqueStrings(prog.GlobalIncludeC, subProg.GlobalIncludeC)
		prog.ErrorDecls = appendUniqueErrors(prog.ErrorDecls, subProg.ErrorDecls)
		for _, gv := range subProg.GlobalVars {
			if gv.IsExport {
				prog.GlobalVars = appendUniqueGlobalVars(prog.GlobalVars, gv)
			}
		}
		prog.Functions = append(prog.Functions, subProg.Functions...)
		prog.Objects = append(prog.Objects, subProg.Objects...)
		prog.Enums = append(prog.Enums, subProg.Enums...)
	}

	delete(visited, path)

	moduleName := GetModuleName(path)
	for _, d := range prog.ErrorDecls {
		if d.Module == "" {
			d.Module = moduleName
		}
	}

	im.loaded[path] = &LoadedModule{
		Path:    fullPath,
		Program: prog,
		Imports: getImportPaths(prog),
	}
	return prog, nil
}

// GetAllFunctions — все экспортируемые функции из загруженных модулей.
func (im *ImportManager) GetAllFunctions() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.importedFuncs
}

// GetAllObjectsInternal — все объекты (и экспортируемые, и приватные) из всех модулей.
func (im *ImportManager) GetAllObjectsInternal() []*ObjectDecl {
	im.mu.Lock()
	defer im.mu.Unlock()
	var allObjects []*ObjectDecl
	for _, mod := range im.loaded {
		allObjects = append(allObjects, mod.Program.Objects...)
	}
	return allObjects
}

// GetExportedObjectsInternal — только экспортируемые объекты.
func (im *ImportManager) GetExportedObjectsInternal() []*ObjectDecl {
	im.mu.Lock()
	defer im.mu.Unlock()
	var exported []*ObjectDecl
	for _, mod := range im.loaded {
		for _, obj := range mod.Program.Objects {
			if obj.IsExport {
				exported = append(exported, obj)
			}
		}
	}
	return exported
}

// GetAllEnumsInternal — все enum из всех модулей.
func (im *ImportManager) GetAllEnumsInternal() []*EnumDecl {
	im.mu.Lock()
	defer im.mu.Unlock()
	var allEnums []*EnumDecl
	for _, mod := range im.loaded {
		allEnums = append(allEnums, mod.Program.Enums...)
	}
	return allEnums
}

// GetExportedEnumsInternal — только экспортируемые enum.
func (im *ImportManager) GetExportedEnumsInternal() []*EnumDecl {
	im.mu.Lock()
	defer im.mu.Unlock()
	var exported []*EnumDecl
	for _, mod := range im.loaded {
		for _, enum := range mod.Program.Enums {
			if enum.IsExport {
				exported = append(exported, enum)
			}
		}
	}
	return exported
}

func getImportPaths(prog *Program) []string {
	paths := make([]string, len(prog.Imports))
	for i, imp := range prog.Imports {
		paths[i] = imp.Path
	}
	return paths
}

func GetModuleName(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return path
}

func IsExportable(fn *Function) bool {
	return fn.IsExport
}

// GetAllFunctionsInternal — ВСЕ функции из всех загруженных модулей,
// включая приватные (IsExport == false). Нужно для backend/pipeline.
func (im *ImportManager) GetAllFunctionsInternal() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()
	var allFunctions []*Function
	for _, mod := range im.loaded {
		allFunctions = append(allFunctions, mod.Program.Functions...)
	}
	return allFunctions
}

// GetExportedFunctionsInternal — только экспортируемые функции.
func (im *ImportManager) GetExportedFunctionsInternal() []*Function {
	im.mu.Lock()
	defer im.mu.Unlock()
	var exported []*Function
	for _, mod := range im.loaded {
		for _, fn := range mod.Program.Functions {
			if fn.IsExport {
				exported = append(exported, fn)
			}
		}
	}
	return exported
}

func appendUniqueErrors(dst []*ErrorDecl, src []*ErrorDecl) []*ErrorDecl {
	seen := make(map[string]bool, len(dst))
	for _, d := range dst {
		seen[d.Name] = true
	}
	for _, d := range src {
		if !seen[d.Name] {
			dst = append(dst, d)
			seen[d.Name] = true
		}
	}
	return dst
}

func appendUniqueStrings(dst []string, src []string) []string {
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range src {
		if !seen[s] {
			dst = append(dst, s)
			seen[s] = true
		}
	}
	return dst
}

func (im *ImportManager) loadLibraryInternal(path string, visited map[string]bool) (*Program, error) {
	spec, err := ParseLibSpec(path)
	if err != nil {
		return nil, fmt.Errorf("invalid library path '%s': %w", path, err)
	}

	if im.libsDir == "" {
		return nil, fmt.Errorf(
			"libs dir is not configured; add libs[\"path/\"] to manifest.weesk")
	}

	lib, file, err := FindLibrary(im.libsDir, spec)
	if err != nil {
		return nil, err
	}

	if lib.Name != spec.Name {
		return nil, fmt.Errorf(
			"library name mismatch: path says '%s', file says '%s'",
			spec.Name, lib.Name)
	}

	if lib.Author != "" && lib.Author != spec.Author {
		return nil, fmt.Errorf(
			"library author mismatch: path says '%s', file says '%s'",
			spec.Author, lib.Author)
	}

	if err := im.checkDependencies(lib, path); err != nil {
		return nil, err
	}

	// Потребитель обязан импортировать все модули, которые использует библиотека.
	if im.mainImportPaths != nil {
		for _, imp := range lib.Program.Imports {
			if !im.mainImportPaths[imp.Path] {
				return nil, fmt.Errorf(
					"library %s uses module '%s', but it is not imported; add 'use %s' to your file",
					path, imp.Path, imp.Path)
			}
		}
	}

	im.loaded[path] = &LoadedModule{
		Path:    file,
		Program: lib.Program,
	}

	// Помечаем только СОБСТВЕННЫЕ функции библиотеки.
	for _, fn := range lib.Program.Functions {
		if fn.Module == "" {
			fn.Module = lib.Name
		}
	}

	visited[path] = true
	for _, imp := range lib.Program.Imports {
		if imp.IsLib {
			_, err := im.loadModuleInternal(imp.Path, visited)
			if err != nil {
				return nil, fmt.Errorf(
					"library %s depends on %s: %w", path, imp.Path, err)
			}
		}
	}
	delete(visited, path)

	return lib.Program, nil
}

// ModuleProvidesFunc — предоставляет ли модуль по пути импорта функцию fn.
func (im *ImportManager) ModuleProvidesFunc(importPath string, fn *Function) bool {
	im.mu.Lock()
	defer im.mu.Unlock()

	if fn == nil {
		return false
	}

	mod, ok := im.loaded[importPath]
	if !ok || mod == nil || mod.Program == nil {
		return false
	}

	for _, f := range mod.Program.Functions {
		if f == fn {
			return true
		}
		if f.Name == fn.Name &&
			(fn.Module == "" || f.Module == "" || f.Module == fn.Module) {
			return true
		}
	}
	return false
}

// FindFunctionInScope — ищет функцию по имени внутри модулей, которые
// предоставляют owner. Нужно для внутренних вызовов (io.print → sendln).
func (im *ImportManager) FindFunctionInScope(owner *Function, name string) *Function {
	im.mu.Lock()
	defer im.mu.Unlock()

	if owner == nil {
		return nil
	}

	for _, mod := range im.loaded {
		if mod == nil || mod.Program == nil {
			continue
		}
		provides := false
		for _, f := range mod.Program.Functions {
			if f == owner ||
				(f.Name == owner.Name &&
					(owner.Module == "" || f.Module == "" || f.Module == owner.Module)) {
				provides = true
				break
			}
		}
		if !provides {
			continue
		}
		for _, f := range mod.Program.Functions {
			if f.Name == name {
				return f
			}
		}
	}
	return nil
}

func (im *ImportManager) checkDependencies(lib *Library, libPath string) error {
	if len(lib.Dependencies) == 0 {
		return nil
	}

	declared := make(map[string]bool)
	for key := range im.loaded {
		if strings.HasPrefix(key, "lib:") {
			declared[key] = true
		}
	}
	for _, dep := range im.dependencies {
		if !strings.HasPrefix(dep, "lib:") {
			dep = "lib:" + dep
		}
		declared[dep] = true
	}
	declared[libPath] = true

	for _, dep := range lib.Dependencies {
		depPath := dep
		if !strings.HasPrefix(depPath, "lib:") {
			depPath = "lib:" + depPath
		}
		if !declared[depPath] {
			return fmt.Errorf(
				"library %s requires dependency '%s', but it is not imported; "+
					"add 'use lib:%s' before 'use lib:%s'",
				libPath, dep, dep, strings.TrimPrefix(libPath, "lib:"))
		}
	}
	return nil
}
