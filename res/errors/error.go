package errors

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Severity — уровень сообщения. Используется логом для префикса
// в секции ERRORS: Fatal / Err / Warn / Info.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityWarn
	SeverityError
	SeverityFatal
)

var (
	mu       sync.Mutex
	errors   []WeeskError
	warnings []WeeskError
	all      []WeeskError // errors + warnings в порядке поступления
	hasFatal bool
)

type WeeskError struct {
	Code      string
	Message   string
	Line      int
	Column    int
	EndLine   int
	EndColumn int
	File      string
	Fatal     bool
	Warning   bool
	CustomTip string
}

func (e *WeeskError) GetCodeInfo() ErrorCode {
	if info, ok := ErrorCodes[e.Code]; ok {
		return info
	}
	return ErrorCode{
		Code:        e.Code,
		Message:     e.Message,
		Description: "Unknown error",
		Tip:         "Run 'skorpion --explain " + e.Code + "' for more information.",
	}
}

// Severity возвращает уровень сообщения для лога.
func (e *WeeskError) Severity() Severity {
	switch {
	case e.Fatal:
		return SeverityFatal
	case e.Warning:
		return SeverityWarn
	case e.Code == "":
		return SeverityInfo
	default:
		return SeverityError
	}
}

// SeverityString — "Fatal" / "Err" / "Warn" / "Info".
func (e *WeeskError) SeverityString() string {
	switch e.Severity() {
	case SeverityFatal:
		return "Fatal"
	case SeverityWarn:
		return "Warn"
	case SeverityInfo:
		return "Info"
	default:
		return "Err"
	}
}

func InitErrors() {
	mu.Lock()
	defer mu.Unlock()
	errors = make([]WeeskError, 0)
	warnings = make([]WeeskError, 0)
	all = make([]WeeskError, 0)
	hasFatal = false
}

func NewError(code, message string, line, col int, file string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:    code,
		Message: message,
		Line:    line,
		Column:  col,
		File:    file,
	}
	errors = append(errors, e)
	all = append(all, e)
}

func NewFatalError(code, message string, line, col int, file string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:    code,
		Message: message,
		Line:    line,
		Column:  col,
		File:    file,
		Fatal:   true,
	}
	errors = append(errors, e)
	all = append(all, e)
	hasFatal = true
}

func NewWarning(code, message string, line, col int, file string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:    code,
		Message: message,
		Line:    line,
		Column:  col,
		File:    file,
		Warning: true,
	}
	warnings = append(warnings, e)
	all = append(all, e)
}

func NewWarningWithTip(code, message string, line, col int, file string, tip string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:      code,
		Message:   message,
		Line:      line,
		Column:    col,
		File:      file,
		Warning:   true,
		CustomTip: tip,
	}
	warnings = append(warnings, e)
	all = append(all, e)
}

func NewErrorSpan(code, message string, line, col, endLine, endCol int, file string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:      code,
		Message:   message,
		Line:      line,
		Column:    col,
		EndLine:   endLine,
		EndColumn: endCol,
		File:      file,
	}
	errors = append(errors, e)
	all = append(all, e)
}

func NewWarningSpan(code, message string, line, col, endLine, endCol int, file string) {
	mu.Lock()
	defer mu.Unlock()
	e := WeeskError{
		Code:      code,
		Message:   message,
		Line:      line,
		Column:    col,
		EndLine:   endLine,
		EndColumn: endCol,
		File:      file,
		Warning:   true,
	}
	warnings = append(warnings, e)
	all = append(all, e)
}

func TakeErrorsList() []WeeskError {
	mu.Lock()
	defer mu.Unlock()
	return append([]WeeskError{}, errors...)
}

func TakeWarningsList() []WeeskError {
	mu.Lock()
	defer mu.Unlock()
	return append([]WeeskError{}, warnings...)
}

// Count возвращает количество всех сообщений (errors + warnings).
func Count() int {
	mu.Lock()
	defer mu.Unlock()
	return len(all)
}

func CloseErrors() {
	mu.Lock()
	defer mu.Unlock()
	errors = nil
	warnings = nil
	all = nil
	hasFatal = false
}

func HasErrors() bool {
	mu.Lock()
	defer mu.Unlock()
	return len(errors) > 0
}

func HasWarnings() bool {
	mu.Lock()
	defer mu.Unlock()
	return len(warnings) > 0
}

func HasFatal() bool {
	mu.Lock()
	defer mu.Unlock()
	return hasFatal
}

func ClearFatal() {
	mu.Lock()
	defer mu.Unlock()
	hasFatal = false
	// Удаляем последнюю фатальную ошибку из списка (откат)
	if len(errors) > 0 && errors[len(errors)-1].Fatal {
		errors = errors[:len(errors)-1]
	}
	if len(all) > 0 && all[len(all)-1].Fatal {
		all = all[:len(all)-1]
	}
}

// WriteAllTo пишет все накопленные сообщения в w (без цветов,
// без cli-зависимостей). Используется логом для секции ERRORS.
func WriteAllTo(w io.Writer) {
	mu.Lock()
	snapshot := append([]WeeskError{}, all...)
	mu.Unlock()

	if len(snapshot) == 0 {
		return
	}

	for _, e := range snapshot {
		info := e.GetCodeInfo()

		fmt.Fprintf(w, "[%s+%s] %s\n", e.SeverityString(), e.Code, e.Message)

		file := e.File
		if file == "" {
			file = "<unknown>"
		}
		if e.Line > 0 || e.Column > 0 {
			fmt.Fprintf(w, "  >>> %s | L: %d, C: %d\n", file, e.Line, e.Column)
		} else {
			fmt.Fprintf(w, "  >>> %s\n", file)
		}

		tipToPrint := info.Tip
		if e.CustomTip != "" {
			tipToPrint = e.CustomTip
		}

		if tipToPrint != "" {
			fmt.Fprintf(w, "   >>> TIP\n")
			for _, line := range strings.Split(tipToPrint, "\n") {
				fmt.Fprintf(w, "    | %s\n", line)
			}
		}
		fmt.Fprintln(w)
	}
}

type ErrorReport struct {
	Errors     []WeeskError
	Warnings   []WeeskError
	FilePath   string
	SourceCode []string
	TotalTime  time.Duration
}
