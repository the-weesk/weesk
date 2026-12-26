package stdlib

import _ "embed"

//go:embed io.wsk
var IO_WSK string

// //go:embed ref.wsk
// var REF_WSK string

// //go:embed os.wsk
// var OS_WSK string

// //go:embed strings.wsk
// var STRINGS_WSK string

// //go:embed math.wsk
// var MATH_WSK string

// //go:embed arrays.wsk
// var ARRAYS_WSK string

// //go:embed files.wsk
// var FILES_WSK string

// //go:embed json.wsk
// var JSON_WSK string

// //go:embed terminal.wsk
// var TERMINAL_WSK string

// //go:embed number.wsk
// var NUMBER_WSK string

// //go:embed network.wsk
// var NETWORK_WSK string

var StdLib = map[string]string{
	"std/io": IO_WSK,
	// "std/os":       OS_WSK,
	// "std/ref":      REF_WSK,
	// "std/strings":  STRINGS_WSK,
	// "std/files":    FILES_WSK,
	// "std/json":     JSON_WSK,
	// "std/math":     MATH_WSK,
	// "std/arrays":   ARRAYS_WSK,
	// "std/terminal": TERMINAL_WSK,
	// "std/number":   NUMBER_WSK,
	// "std/network":  NETWORK_WSK,
}

func GetModule(path string) (string, bool) {
	content, ok := StdLib[path]
	return content, ok
}

func HasModule(path string) bool {
	_, ok := StdLib[path]
	return ok
}
