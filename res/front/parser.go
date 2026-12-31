package front

import (
	"fmt"
	"strconv"
	"strings"
	"weesk/res/debug"
	"weesk/res/errors"
)

type Parser struct {
	selectivePaths   map[string]bool // модули, уже импортированные селективно
	lexer            *Lexer
	current          Token
	peek             Token
	hasErrors        bool
	FileName         string
	objectNames      map[string]bool
	qualObjectNames  map[string]bool // "mod.A" — квалифицированные объекты
	enumValueNames   map[string]bool // значения enum: перед '{' это значение, не инстанс
	importQualifiers map[string]bool // алиасы/имена модулей из use
}

func (p *Parser) advance() {
	p.current = p.peek
	p.peek = p.lexer.NextToken()
}

func (p *Parser) match(tt TokenType) bool {
	if p.peek.Type == tt {
		p.advance()
		return true
	}
	return false
}

// peekNext — токен сразу за p.peek, без сдвига состояния парсера.
func (p *Parser) peekNext() Token {
	lexPos, lexLine, lexCol, lexComment := p.lexer.Snapshot()
	savedCurrent, savedPeek := p.current, p.peek
	p.advance()
	next := p.peek
	p.lexer.Restore(lexPos, lexLine, lexCol, lexComment)
	p.current, p.peek = savedCurrent, savedPeek
	return next
}

func (p *Parser) pos() Position {
	return Position{Line: p.peek.Line, Column: p.peek.Column}
}

func (p *Parser) posPrev() Position {
	return Position{Line: p.current.Line, Column: p.current.Column}
}

func (p *Parser) expect(tt TokenType) Token {
	if p.peek.Type == tt {
		p.advance()
		return p.current
	}
	p.hasErrors = true

	if p.peek.Type == TOKEN_EOF {
		errors.NewFatalError("0523",
			fmt.Sprintf("Unexpected end of file — expected '%s'", tt.String()),
			p.peek.Line, p.peek.Column, p.FileName)
		return p.current
	}

	code, msg := expectErrorInfo(tt)
	errors.NewFatalError(code,
		fmt.Sprintf("%s, got '%s'", msg, p.peek.Literal),
		p.peek.Line, p.peek.Column, p.FileName)
	return p.current
}

func expectErrorInfo(tt TokenType) (string, string) {
	switch tt {
	case TOKEN_LPAREN:
		return "0540", "Expected '('"
	case TOKEN_RPAREN:
		return "0541", "Expected ')'"
	case TOKEN_LBRACE:
		return "0542", "Expected '{'"
	case TOKEN_RBRACE:
		return "0543", "Expected '}'"
	case TOKEN_LBRACKET:
		return "0544", "Expected '['"
	case TOKEN_RBRACKET:
		return "0545", "Expected ']'"
	case TOKEN_COLON:
		return "0546", "Expected ':'"
	case TOKEN_SEMICOLON:
		return "0547", "Expected ';'"
	case TOKEN_COMMA:
		return "0548", "Expected ','"
	case TOKEN_EQUALS:
		return "0549", "Expected '='"
	case TOKEN_DOTDOT:
		return "0550", "Expected '..'"
	case TOKEN_IDENT:
		return "0551", "Expected identifier"
	default:
		return "0552", "Expected expression"
	}
}

func (p *Parser) isType(token Token) bool {
	// Имя типа — любой идентификатор, КРОМЕ известных значений enum:
	// значение enum в позиции типа/паттерна — это значение, не инстанс.
	if token.Type == TOKEN_IDENT {
		return !p.enumValueNames[token.Literal]
	}
	switch token.Literal {
	case "void", "int", "uwee", "wee", "long", "string", "float", "double", "bool", "char", "arr", "dict", "any", "T", "Object", "Raw":
		return true
	}
	return false
}

// Parse — совместимость: один вызов, оба прохода подряд (без импортов извне).
func (p *Parser) Parse() *Program {
	imports := p.ParseImports()
	if errors.HasFatal() {
		return &Program{Imports: []*Import{}, Functions: []*Function{}}
	}
	return p.ParseRest(imports)
}

func (p *Parser) parseGlobalVarDecl() *VarDecl {
	pos := p.pos()
	if !p.isType(p.peek) {
		return nil
	}
	varType := p.parseType()
	if varType == "" {
		return nil
	}
	isExport, isRef, ok := p.parseDeclModifiers(true)
	if !ok {
		return nil
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0504",
			fmt.Sprintf("Expected variable name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	p.advance()
	if p.peek.Type != TOKEN_EQUALS {
		p.hasErrors = true
		errors.NewFatalError("0557",
			fmt.Sprintf("Expected '=' after global variable name '%s', got '%s'", name, p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	expr := p.parseExpression()
	if expr == nil {
		return nil
	}
	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	isArray := false
	elemType := ""
	if strings.HasPrefix(varType, "arr[") {
		isArray = true
		elemType = varType[4 : len(varType)-1]
	} else if varType == "arr" {
		isArray = true
		elemType = "any"
	}
	return &VarDecl{
		Position: pos,
		Name:     name,
		Type:     varType,
		ElemType: elemType,
		IsArray:  isArray,
		IsExport: isExport,
		IsRef:    isRef,
		Expr:     expr,
	}
}

func (p *Parser) parseImport() *Import {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // use
	imp := &Import{Position: pos}

	if p.peek.Type == TOKEN_HASH {
		p.advance()
		imp.All = true
	}

	// lib:author/name@1.0.0
	if p.peek.Type == TOKEN_IDENT && p.peek.Literal == "lib" {
		p.advance() // lib

		if p.peek.Type != TOKEN_COLON {
			p.hasErrors = true
			errors.NewFatalError("0553",
				fmt.Sprintf("Expected ':' after 'lib', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance() // :

		imp.IsLib = true

		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0554",
				fmt.Sprintf("Expected library author, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		author := p.peek.Literal
		p.advance()

		if p.peek.Type != TOKEN_SLASH {
			p.hasErrors = true
			errors.NewFatalError("0554",
				fmt.Sprintf("Expected '/' after library author, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()

		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0554",
				fmt.Sprintf("Expected library name, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		name := p.peek.Literal
		p.advance()

		// Дефисы в имени: my-lib
		for p.peek.Type == TOKEN_MINUS {
			p.advance()
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0554",
					fmt.Sprintf("Expected identifier after '-' in library name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			name += "-" + p.peek.Literal
			p.advance()
		}

		version := ""
		if p.peek.Type == TOKEN_VERSION {
			version = strings.TrimPrefix(p.peek.Literal, "@")
			p.advance()
		}

		imp.Path = "lib:" + author + "/" + name
		if version != "" {
			imp.Path += "@" + version
		}

		p.parseImportTail(imp)
		q := imp.Alias
		if q == "" {
			q = GetModuleName(imp.Path)
		}
		p.importQualifiers[q] = true
		return imp
	}

	// Обычный импорт
	path := ""
	for p.peek.Type == TOKEN_IDENT || p.peek.Literal == "/" {
		if p.peek.Type == TOKEN_IDENT {
			path += p.peek.Literal
		} else if p.peek.Literal == "/" {
			path += "/"
		}
		p.advance()
	}
	imp.Path = path
	p.parseImportTail(imp)
	q := imp.Alias
	if q == "" {
		q = GetModuleName(imp.Path)
	}
	p.importQualifiers[q] = true
	return imp
}

func (p *Parser) parseFunction() *Function {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	deprecated := false
	deprecatedTip := ""
	comment := strings.TrimSpace(p.lexer.LastComment)
	if strings.HasPrefix(comment, "//Deprecated") {
		deprecated = true
		rest := strings.TrimPrefix(comment, "//Deprecated")
		rest = strings.TrimSpace(rest)
		if rest != "" {
			deprecatedTip = rest
		}
	}
	debug.Debug("Final tip = %q\n", deprecatedTip)
	p.lexer.LastComment = ""

	pos := p.pos()

	isAsync := false
	if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "async" {
		isAsync = true
		p.advance()
	}

	if !p.isType(p.peek) {
		p.hasErrors = true
		errors.NewFatalError("0500",
			fmt.Sprintf("Expected return type, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	retType := p.parseType()
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	if retType == "" {
		p.hasErrors = true
		errors.NewFatalError("0500", "Expected return type",
			pos.Line, pos.Column, p.FileName)
		return nil
	}

	isExport, returnsRef, modsOK := p.parseDeclModifiers(true)
	if !modsOK {
		return nil
	}

	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0501",
			fmt.Sprintf("Expected function name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	namePos := p.pos()
	name := p.peek.Literal
	p.advance()

	if p.peek.Type != TOKEN_LPAREN {
		p.hasErrors = true
		errors.NewFatalError("0507",
			fmt.Sprintf("Expected '(', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	params := []*Param{}
	if p.peek.Type != TOKEN_RPAREN {
		for {
			paramPos := p.pos()

			if p.peek.Type == TOKEN_ELLIPSIS {
				p.advance()
				if p.peek.Type != TOKEN_IDENT {
					p.hasErrors = true
					errors.NewFatalError("0503",
						fmt.Sprintf("Expected parameter name after '...', got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				paramName := p.peek.Literal
				p.advance()

				params = append(params, &Param{
					Position:   paramPos,
					Name:       paramName,
					Type:       "arr[any]",
					IsVariadic: true,
				})

				if p.peek.Type == TOKEN_COMMA {
					p.hasErrors = true
					errors.NewFatalError("1576",
						"'...' must be the last parameter",
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				break
			}

			if !p.isType(p.peek) {
				p.hasErrors = true
				errors.NewFatalError("0502",
					fmt.Sprintf("Expected parameter type, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}

			paramType := p.parseType()
			if p.hasErrors || errors.HasFatal() {
				return nil
			}
			if paramType == "" {
				p.hasErrors = true
				errors.NewFatalError("0502", "Expected parameter type",
					paramPos.Line, paramPos.Column, p.FileName)
				return nil
			}
			isRef := false
			if p.peek.Type == TOKEN_AMPERSAND {
				isRef = true
				p.advance()
			}
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0503",
					fmt.Sprintf("Expected parameter name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			paramName := p.peek.Literal
			p.advance()
			var defaultValue Node
			if p.peek.Type == TOKEN_EQUALS {
				p.advance()
				defaultValue = p.parseExpression()
				if defaultValue == nil {
					return nil
				}
			}
			params = append(params, &Param{
				Position:     paramPos,
				Name:         paramName,
				Type:         paramType,
				DefaultValue: defaultValue,
				IsRef:        isRef,
			})

			if p.peek.Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0508",
			fmt.Sprintf("Expected ')', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0509",
			fmt.Sprintf("Expected '{', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	body := p.parseBlock()
	if body == nil {
		return nil
	}

	fn := &Function{
		Position:      pos,
		NamePos:       namePos,
		Name:          name,
		ReturnType:    retType,
		Params:        params,
		Body:          body,
		IsExport:      isExport,
		IsAsync:       isAsync,
		File:          p.FileName,
		Deprecated:    deprecated,
		DeprecatedTip: deprecatedTip,
		ReturnsRef:    returnsRef,
	}
	debug.Debug("Created func %p, dep=%v, tip=%q, ref=%v\n", fn, deprecated, deprecatedTip, returnsRef)
	return fn
}

func (p *Parser) parseBlock() *Block {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.expect(TOKEN_LBRACE)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	block := &Block{Position: pos, Statements: []Node{}}

	for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}
		stmt := p.parseStatement()
		if p.hasErrors || errors.HasFatal() {
			break
		}
		if stmt != nil {
			block.Statements = append(block.Statements, stmt)
		}
		if p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
	}

	if p.peek.Type == TOKEN_EOF {
		p.hasErrors = true
		errors.NewFatalError("0523",
			"Unexpected end of file — expected '}'",
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	p.expect(TOKEN_RBRACE)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	return block
}

func (p *Parser) parseStatement() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	switch p.peek.Type {
	case TOKEN_KEYWORD:
		switch p.peek.Literal {
		case "break":
			pos := p.pos()
			p.advance()
			if p.peek.Type == TOKEN_SEMICOLON {
				p.advance()
			}
			return &BreakStmt{Position: pos}

		case "continue":
			pos := p.pos()
			p.advance()
			if p.peek.Type == TOKEN_SEMICOLON {
				p.advance()
			}
			return &ContinueStmt{Position: pos}

		case "defer":
			return p.parseDefer()

		case "do":
			return p.parseDoWhile()
		case "if":
			return p.parseIf()
		case "while":
			return p.parseWhile()
		case "IknowIdo":
			return p.parseIknowIdo()
		case "for":
			return p.parseForIn()
		case "return":
			return p.parseReturn()
		case "case":
			return p.parseCase()
		case "insert":
			return p.parseInsert()
		case "try":
			return p.parseTry()
		case "throw":
			return p.parseThrow()

		case "await":
			pos := p.pos()
			p.advance()
			expr := p.parseExpression()
			if expr == nil {
				return nil
			}
			if p.peek.Type == TOKEN_SEMICOLON {
				p.advance()
			}
			return &AwaitExpr{Position: pos, Expr: expr}

		case "const":
			pos := p.pos()
			p.advance() // const

			if p.isType(p.peek) {
				return p.parseConstVarDeclAfterConst(pos, false)
			}

			p.hasErrors = true
			errors.NewFatalError("0502",
				fmt.Sprintf("Expected type after 'const', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil

		case "new":
			pos := p.pos()
			p.advance() // new

			p.hasErrors = true
			errors.NewFatalError("0598",
				"Error type declaration ('new Name{...} inherit Parent') is only allowed at module level",
				pos.Line, pos.Column, p.FileName)
			return nil

		case "int", "long", "uwee", "wee", "string", "float", "double", "bool", "char", "arr", "dict", "any", "T", "Object":
			return p.parseVarDecl()
		case "this", "self":
			return p.parseAssignmentOrCall()
		case "enum":
			pos := p.pos()
			p.hasErrors = true
			errors.NewFatalError("0740",
				"'enum' declaration is only allowed at module level",
				pos.Line, pos.Column, p.FileName)
			return nil
		case "object", "class":
			pos := p.pos()
			p.hasErrors = true
			errors.NewFatalError("0724",
				fmt.Sprintf("'%s' declaration is only allowed at module level", p.peek.Literal),
				pos.Line, pos.Column, p.FileName)
			return nil
		case "err":
			pos := p.pos()
			p.hasErrors = true
			errors.NewFatalError("0724",
				"'err' is only allowed inside an object include block",
				pos.Line, pos.Column, p.FileName)
			return nil
		}
		p.hasErrors = true
		errors.NewFatalError("0597",
			fmt.Sprintf("Unexpected keyword in statement position: '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil

	case TOKEN_INCLUDE_C:
		return p.parseIncludeC()

	case TOKEN_IDENT:
		// `Type name ...` / `Type &name ...` — объявление; иначе присваивание/вызов.
		next := p.peekNext().Type
		if next == TOKEN_IDENT || next == TOKEN_AMPERSAND {
			return p.parseVarDecl()
		}
		return p.parseAssignmentOrCall()

	case TOKEN_STRING, TOKEN_NUMBER, TOKEN_LPAREN:
		return p.parseExpression()

	case TOKEN_EOF:
		return nil

	default:
		p.hasErrors = true
		errors.NewFatalError("0598",
			fmt.Sprintf("Expected statement, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
}

func (p *Parser) parseInsert() Node {
	pos := p.pos()
	p.advance() // insert
	expr := p.parseExpression()
	if expr == nil {
		return nil
	}
	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}
	return &InsertStmt{Position: pos, Expr: expr}
}

func (p *Parser) parseDefer() Node {
	pos := p.pos()
	p.advance() // defer

	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0700",
			fmt.Sprintf("Expected function name after 'defer', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	namePos := p.pos()
	name := p.peek.Literal
	p.advance()

	var call *CallExpr

	if p.peek.Type == TOKEN_DOT {
		p.advance()
		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0701",
				fmt.Sprintf("Expected function name after '.' in defer, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		methodName := p.peek.Literal
		p.advance()

		if p.peek.Type != TOKEN_LPAREN {
			p.hasErrors = true
			errors.NewFatalError("0701",
				fmt.Sprintf("Expected '(' after 'defer %s.%s', got '%s'", name, methodName, p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}

		args := p.parseArgList()
		if args == nil {
			return nil
		}

		call = &CallExpr{
			Position:     namePos,
			Name:         methodName,
			Args:         args,
			Receiver:     name,
			ReceiverNode: &Ident{Position: namePos, Name: name},
		}
	} else {
		if p.peek.Type != TOKEN_LPAREN {
			p.hasErrors = true
			errors.NewFatalError("0701",
				fmt.Sprintf("Expected '(' after 'defer %s', got '%s'", name, p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}

		args := p.parseArgList()
		if args == nil {
			return nil
		}

		call = &CallExpr{
			Position: namePos,
			Name:     name,
			Args:     args,
		}
	}

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	return &DeferStmt{Position: pos, CallExpr: call}
}

// parseConstVarDeclAfterConst разбирает const-переменную после `const`.
//
// Формат: const Type name = expr
//
//	const Type *name = expr       (только allowStar == true)
//	const arr[T] name = expr
//	const arr[T] *name = expr     (только allowStar == true)
func (p *Parser) parseConstVarDeclAfterConst(pos Position, allowStar bool) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	varType := p.parseType()
	if varType == "" {
		return nil
	}
	isExport, isRef, ok := p.parseDeclModifiers(allowStar)
	if !ok {
		return nil
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0504",
			fmt.Sprintf("Expected variable name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	p.advance()
	if p.peek.Type != TOKEN_EQUALS {
		p.hasErrors = true
		errors.NewFatalError("0557",
			fmt.Sprintf("const requires initializer: 'const %s %s = ...'", varType, name),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	expr := p.parseExpression()
	if expr == nil {
		return nil
	}
	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	if strings.HasPrefix(varType, "arr") {
		elemType := parseArrayElemTypeFromFullType(varType)
		if elemType == "" {
			elemType = "any"
		}
		return &VarDecl{
			Position: pos,
			Name:     name,
			Type:     "arr",
			ElemType: elemType,
			Expr:     expr,
			IsArray:  true,
			IsConst:  true,
			IsExport: isExport,
			IsRef:    isRef,
		}
	}
	return &VarDecl{
		Position: pos,
		Name:     name,
		Type:     varType,
		Expr:     expr,
		IsArray:  false,
		IsConst:  true,
		IsExport: isExport,
		IsRef:    isRef,
	}
}

func (p *Parser) parseDoWhile() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // do

	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0627",
			fmt.Sprintf("Expected '{' after 'do', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	body := p.parseBlock()
	if body == nil {
		return nil
	}

	if p.peek.Type != TOKEN_KEYWORD || p.peek.Literal != "while" {
		p.hasErrors = true
		errors.NewFatalError("0627",
			fmt.Sprintf("Expected 'while' after do-block, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	cond := p.parseExpression()
	if cond == nil {
		return nil
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0627",
			fmt.Sprintf("Expected ')' after do-while condition, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	return &DoWhileStmt{Position: pos, Body: body, Condition: cond}
}

func (p *Parser) parseIknowIdo() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // IknowIdo

	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0640",
			fmt.Sprintf("Expected '{' after 'IknowIdo', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	body := p.parseBlock()
	if body == nil {
		return nil
	}

	return &IknowIdoBlock{Position: pos, Body: body}
}

func (p *Parser) parseTry() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // try

	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0574",
			fmt.Sprintf("Expected '{' after 'try', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	body := p.parseBlock()
	if body == nil {
		return nil
	}

	catches := []*CatchClause{}

	for p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "catch" {
		catchPos := p.pos()
		p.advance() // catch

		clause := &CatchClause{Position: catchPos}

		if p.peek.Type == TOKEN_LPAREN {
			p.advance()

			if p.peek.Type != TOKEN_IDENT && !(p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "Error") {
				p.hasErrors = true
				errors.NewFatalError("0576",
					fmt.Sprintf("Expected error type in catch, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			clause.TypeName = p.peek.Literal
			p.advance()

			for p.peek.Type == TOKEN_DOT {
				p.advance()
				if p.peek.Type != TOKEN_IDENT {
					p.hasErrors = true
					errors.NewFatalError("0576",
						fmt.Sprintf("Expected identifier after '.' in catch type, got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				clause.TypeName += "." + p.peek.Literal
				p.advance()
			}

			if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "as" {
				p.advance()
				if p.peek.Type != TOKEN_IDENT {
					p.hasErrors = true
					errors.NewFatalError("0577",
						fmt.Sprintf("Expected variable name after 'as', got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				clause.VarName = p.peek.Literal
				p.advance()
			}

			if p.peek.Type != TOKEN_RPAREN {
				p.hasErrors = true
				errors.NewFatalError("0578",
					fmt.Sprintf("Expected ')' after catch clause, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
		}

		if p.peek.Type != TOKEN_LBRACE {
			p.hasErrors = true
			errors.NewFatalError("0575",
				fmt.Sprintf("Expected '{' after 'catch', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		clause.Body = p.parseBlock()
		if clause.Body == nil {
			return nil
		}

		catches = append(catches, clause)
	}

	if len(catches) == 0 {
		p.hasErrors = true
		errors.NewFatalError("0519",
			"try requires at least one catch clause",
			pos.Line, pos.Column, p.FileName)
		return nil
	}

	return &TryStmt{Position: pos, Body: body, Catches: catches}
}

func (p *Parser) parseIncludeC() *IncludeC {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // includeC

	if p.peek.Type != TOKEN_TILDE {
		p.hasErrors = true
		errors.NewFatalError("0510",
			fmt.Sprintf("Expected ~~~ after includeC, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	code := p.peek.Literal
	p.advance()

	return &IncludeC{Position: pos, Code: code}
}

func (p *Parser) parseIf() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // if

	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	cond := p.parseExpression()
	if cond == nil {
		return nil
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0541",
			fmt.Sprintf("Expected ')' after if condition, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	then := p.parseBlock()
	if then == nil {
		return nil
	}

	elsifs := []*Elsif{}

	for p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "elsif" {
		elsifPos := p.pos()
		p.advance()

		p.expect(TOKEN_LPAREN)
		if p.hasErrors || errors.HasFatal() {
			return nil
		}

		elsifCond := p.parseExpression()
		if elsifCond == nil {
			return nil
		}

		if p.peek.Type != TOKEN_RPAREN {
			p.hasErrors = true
			errors.NewFatalError("0541",
				fmt.Sprintf("Expected ')' after elsif condition, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()

		elsifThen := p.parseBlock()
		if elsifThen == nil {
			return nil
		}

		elsifs = append(elsifs, &Elsif{
			Position:  elsifPos,
			Condition: elsifCond,
			Then:      elsifThen,
		})
	}

	var elseBlock *Block
	if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "else" {
		p.advance()
		elseBlock = p.parseBlock()
		if elseBlock == nil {
			return nil
		}
	}

	return &IfStmt{
		Position:  pos,
		Condition: cond,
		Then:      then,
		Elsifs:    elsifs,
		Else:      elseBlock,
	}
}

func (p *Parser) parseCase() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // case
	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	value := p.parseExpression()
	if value == nil {
		return nil
	}

	p.expect(TOKEN_RPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	p.expect(TOKEN_LBRACE)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	branches := []*CaseBranch{}
	var defaultBlock *Block

	for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}

		branchPos := p.pos()

		if p.peek.Type == TOKEN_IDENT && p.peek.Literal == "_" {
			p.advance()
			defaultBlock = p.parseBlock()
			if defaultBlock == nil {
				return nil
			}

			if p.peek.Type != TOKEN_COMMA {
				p.hasErrors = true
				errors.NewFatalError("0572",
					fmt.Sprintf("Expected ',' after default branch (at %d:%d)", p.peek.Line, p.peek.Column),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
			break
		}

		patterns := []Node{}
		debug.Debug("parseCase: about to parse pattern, peek=%s (type=%s), enumValueNames=%v\n", p.peek.Literal, p.peek.Type, p.enumValueNames)
		if p.peek.Type == TOKEN_LPAREN {
			p.advance()

			for {
				pat := p.parseExpression()
				if pat == nil {
					return nil
				}
				patterns = append(patterns, pat)

				if p.peek.Type == TOKEN_COMMA {
					p.advance()
					continue
				}
				break
			}

			if p.peek.Type != TOKEN_RPAREN {
				p.hasErrors = true
				errors.NewFatalError("0599",
					fmt.Sprintf("Expected ')' after multi-pattern, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
		} else {
			pat := p.parseExpression()
			if pat == nil {
				return nil
			}
			patterns = append(patterns, pat)
		}

		debug.Debug("parseCase: parsed %d pattern(s), peek=%s (type=%s)\n", len(patterns), p.peek.Literal, p.peek.Type)
		body := p.parseBlock()
		if body == nil {
			return nil
		}
		debug.Debug("parseCase: parsed body block\n")
		branches = append(branches, &CaseBranch{
			Position: branchPos,
			Patterns: patterns,
			Body:     body,
		})

		if p.peek.Type == TOKEN_COMMA {
			p.advance()
		} else {
			p.hasErrors = true
			errors.NewFatalError("0512",
				fmt.Sprintf("Expected ',' after case branch (at %d:%d)", p.peek.Line, p.peek.Column),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
	}

	if len(branches) == 0 && defaultBlock == nil {
		p.hasErrors = true
		errors.NewFatalError("0522",
			"Empty case statement — at least one branch is required",
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	if p.peek.Type == TOKEN_EOF {
		p.hasErrors = true
		errors.NewFatalError("0523",
			"Unexpected end of file — expected '}' in case statement",
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}

	p.expect(TOKEN_RBRACE)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	return &CaseStmt{
		Position: pos,
		Value:    value,
		Branches: branches,
		Default:  defaultBlock,
	}
}

func (p *Parser) parseWhile() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // while

	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	cond := p.parseExpression()
	if cond == nil {
		return nil
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0541",
			fmt.Sprintf("Expected ')' after while condition, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	body := p.parseBlock()
	if body == nil {
		return nil
	}

	return &WhileStmt{Position: pos, Condition: cond, Body: body}
}

func (p *Parser) parseForIn() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	pos := p.pos()
	p.advance() // for
	if p.peek.Type != TOKEN_LPAREN {
		p.hasErrors = true
		errors.NewFatalError("0507",
			fmt.Sprintf("Expected '(' after 'for', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	var vars []ForInVar
	for {
		if !p.isType(p.peek) {
			p.hasErrors = true
			errors.NewFatalError("0502",
				fmt.Sprintf("Expected element type in for-in, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		vType := p.parseType()
		if vType == "" {
			return nil
		}
		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0503",
				fmt.Sprintf("Expected element name in for-in, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		vName := p.peek.Literal
		p.advance()
		vars = append(vars, ForInVar{Type: vType, Name: vName})

		if p.peek.Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}

	if len(vars) == 0 || len(vars) > 2 {
		p.hasErrors = true
		errors.NewFatalError("0631",
			"for-in supports exactly 1 or 2 variables (e.g., 'int i' or 'string k, any v')",
			pos.Line, pos.Column, p.FileName)
		return nil
	}

	if p.peek.Type != TOKEN_KEYWORD || p.peek.Literal != "in" {
		p.hasErrors = true
		errors.NewFatalError("0630",
			fmt.Sprintf("Expected 'in' in for-in, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance() // in

	iterable := p.parseExpression()
	if iterable == nil {
		return nil
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0541",
			fmt.Sprintf("Expected ')' in for-in, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	body := p.parseBlock()
	if body == nil {
		return nil
	}

	return &ForInStmt{
		Position: pos,
		Vars:     vars,
		Iterable: iterable,
		Body:     body,
	}
}

func (p *Parser) parseReturn() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // return

	var expr Node
	if p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_SEMICOLON {
		expr = p.parseExpression()
		if expr == nil {
			return nil
		}
	}

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	return &ReturnStmt{Position: pos, Expr: expr}
}

func (p *Parser) parseVarDecl() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	pos := p.pos()
	if !p.isType(p.peek) {
		p.hasErrors = true
		errors.NewFatalError("0504",
			fmt.Sprintf("Expected type, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	varType := p.parseType()
	if varType == "" {
		return nil
	}
	_, isRef, ok := p.parseDeclModifiers(false)
	if !ok {
		return nil
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0504",
			fmt.Sprintf("Expected variable name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	p.advance()

	var expr Node
	if p.peek.Type == TOKEN_EQUALS {
		p.advance()
		expr = p.parseExpression()
		if expr == nil {
			return nil
		}
	}
	if isRef && expr == nil {
		p.hasErrors = true
		errors.NewFatalError("0557",
			fmt.Sprintf("Reference '%s' requires a target: '%s &%s = target'", varType, varType, name),
			pos.Line, pos.Column, p.FileName)
		return nil
	}
	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	if strings.HasPrefix(varType, "arr") {
		elemType := parseArrayElemTypeFromFullType(varType)
		if elemType == "" {
			elemType = "any"
		}
		return &VarDecl{
			Position: pos,
			Name:     name,
			Type:     "arr",
			ElemType: elemType,
			Expr:     expr,
			IsArray:  true,
			IsRef:    isRef,
		}
	}
	return &VarDecl{
		Position: pos,
		Name:     name,
		Type:     varType,
		Expr:     expr,
		IsArray:  false,
		IsRef:    isRef,
	}
}

func (p *Parser) parseAssignmentOrCall() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	name := p.peek.Literal
	p.advance()

	if p.peek.Type == TOKEN_PLUSPLUS || p.peek.Type == TOKEN_MINUSMINUS {
		op := p.peek.Literal
		p.advance()
		if p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
		return &PostfixExpr{Position: pos, VarName: name, Op: op}
	}

	if p.peek.Type == TOKEN_DOT {
		p.advance()
		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0520",
				fmt.Sprintf("Expected field or method name after '.', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		fieldName := p.peek.Literal
		p.advance()
		if p.peek.Type == TOKEN_LPAREN {
			if name == "this" || name == "self" || p.objectNames[name] {
				args := p.parseArgList()
				if args == nil {
					return nil
				}
				return &CallExpr{
					Position:     pos,
					Name:         fieldName,
					Args:         args,
					Receiver:     name,
					ReceiverNode: &Ident{Position: pos, Name: name},
				}
			}
			return p.parseCall(name+"."+fieldName, pos)
		}

		op := p.peekAssignmentOp()
		if op != "" {
			p.advance()
			value := p.parseExpression()
			if value == nil {
				return nil
			}
			if p.peek.Type == TOKEN_SEMICOLON {
				p.advance()
			}
			return &Assign{
				Position: pos,
				Name:     name,
				Field:    fieldName,
				Expr:     value,
				Op:       op,
			}
		}

		if p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
		return &FieldAccess{Position: pos, Object: name, Field: fieldName}
	}

	if p.peek.Type == TOKEN_LPAREN {
		return p.parseCall(name, pos)
	}

	if p.peek.Type == TOKEN_LBRACKET {
		p.advance()
		index := p.parseExpression()
		if index == nil {
			return nil
		}
		if p.peek.Type != TOKEN_RBRACKET {
			p.hasErrors = true
			errors.NewFatalError("0516",
				fmt.Sprintf("Expected ']', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()

		op := p.peekAssignmentOp()
		if op == "" {
			p.hasErrors = true
			errors.NewFatalError("0516",
				fmt.Sprintf("Expected assignment operator after array index, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()

		value := p.parseExpression()
		if value == nil {
			return nil
		}
		if p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
		return &Assign{
			Position: pos,
			Name:     name,
			Index:    index,
			Expr:     value,
			Op:       op,
		}
	}

	op := p.peekAssignmentOp()
	if op != "" {
		p.advance()
		expr := p.parseExpression()
		if expr == nil {
			return nil
		}
		if p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
		return &Assign{
			Position: pos,
			Name:     name,
			Expr:     expr,
			Op:       op,
		}
	}

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
		return &Ident{Position: pos, Name: name}
	}

	p.hasErrors = true
	errors.NewFatalError("0597",
		fmt.Sprintf("Unexpected token after identifier '%s': '%s'", name, p.peek.Literal),
		p.peek.Line, p.peek.Column, p.FileName)
	return nil
}

func (p *Parser) peekAssignmentOp() string {
	switch p.peek.Type {
	case TOKEN_EQUALS:
		return "="
	case TOKEN_PLUSEQ:
		return "+="
	case TOKEN_MINUSEQ:
		return "-="
	case TOKEN_STAREQ:
		return "*="
	case TOKEN_SLASHEQ:
		return "/="
	case TOKEN_PERCENTEQ:
		return "%="
	case TOKEN_POWEQ:
		return "**="
	}
	return ""
}

// parseArgList разбирает "(" expr ("," expr)* ")".
//
// Единая точка для:
//   - parseCall             — прямой вызов функции: f(a, b)
//   - parsePostfix          — вызов метода/поля: obj.m(a, b)
//   - parseExpression       — range-call: (1..5).func(a, b)
//
// В отличие от старого разбора через p.expect(TOKEN_RPAREN) — теперь
// недостающая ')' даёт 0602, а не 0541 (однородность с диагностикой).
//
// Возвращает nil при ошибке. Пустой список (нет аргументов) — валиден
// и возвращается как пустой срез, не nil.
func (p *Parser) parseArgList() []Node {
	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	args := []Node{}
	if p.peek.Type != TOKEN_RPAREN {
		for {
			arg := p.parseExpression()
			if arg == nil {
				return nil
			}
			args = append(args, arg)
			if p.peek.Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
	}

	if p.peek.Type != TOKEN_RPAREN {
		p.hasErrors = true
		errors.NewFatalError("0602",
			fmt.Sprintf("Expected ')' after arguments, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	return args
}

func (p *Parser) parseCall(name string, pos Position) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	args := p.parseArgList()
	if args == nil {
		return nil
	}

	return &CallExpr{Position: pos, Name: name, Args: args}
}

func (p *Parser) parseTypeOf() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // type
	p.expect(TOKEN_LPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	expr := p.parseExpression()
	if expr == nil {
		return nil
	}

	p.expect(TOKEN_RPAREN)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	return &TypeOf{Position: pos, Expr: expr}
}

func (p *Parser) parseExpression() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	cond := p.parseBinary(0)
	if cond == nil {
		return nil
	}

	// 1..4.test() → CallRangeExpr
	if rangeExpr, ok := cond.(*RangeExpr); ok && p.peek.Type == TOKEN_DOT {
		p.advance() // .
		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0520",
				fmt.Sprintf("Expected method name after '.'"),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		funcName := p.peek.Literal
		funcPos := p.pos()
		p.advance()

		if p.peek.Type != TOKEN_LPAREN {
			p.hasErrors = true
			errors.NewFatalError("0520",
				fmt.Sprintf("Expected '(' after '%s'", funcName),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}

		callArgs := p.parseArgList()
		if callArgs == nil {
			return nil
		}

		return &CallRangeExpr{
			Position: funcPos,
			Name:     funcName,
			Range:    rangeExpr,
			Extra:    callArgs,
		}
	}

	if p.peek.Type == TOKEN_QUESTION {
		pos := p.pos()
		p.advance()
		thenExpr := p.parseExpression()
		if thenExpr == nil {
			return nil
		}

		if p.peek.Type != TOKEN_COLON {
			p.hasErrors = true
			errors.NewFatalError("0521",
				fmt.Sprintf("Expected ':' in ternary, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()

		elseExpr := p.parseExpression()
		if elseExpr == nil {
			return nil
		}

		return &TernaryExpr{Position: pos, Condition: cond, Then: thenExpr, Else: elseExpr}
	}

	return cond
}

func (p *Parser) parseUnary() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()

	// --- & (ссылка) ---
	if p.peek.Type == TOKEN_AMPERSAND {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "&", Expr: expr}
	}
	// --- * (разыменование) ---
	if p.peek.Type == TOKEN_STAR {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "*", Expr: expr}
	}
	// --- NOT (побитовое) ---
	if p.peek.Type == TOKEN_BIT_NOT {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "NOT", Expr: expr}
	}

	if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "await" {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &AwaitExpr{Position: pos, Expr: expr}
	}

	if p.peek.Type == TOKEN_DOLLAR {
		p.advance()
		// $:{ ... } — RawLiteral
		if p.peek.Type == TOKEN_COLON {
			p.advance()
			return p.parseRawLiteral(pos)
		}
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "$", Expr: expr}
	}

	if p.peek.Type == TOKEN_NOT {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "!", Expr: expr}
	}
	if p.peek.Type == TOKEN_MINUS {
		p.advance()
		expr := p.parseUnary()
		if expr == nil {
			return nil
		}
		return &UnaryExpr{Position: pos, Op: "-", Expr: expr}
	}

	expr := p.parsePrimary()
	if expr == nil {
		return nil
	}

	expr = p.parsePostfix(expr)
	if expr == nil {
		return nil
	}

	if p.peek.Type == TOKEN_CARET {
		return p.parseFormatSuffix(expr)
	}

	return expr
}

func (p *Parser) parseRawLiteral(pos Position) Node {
	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0750",
			fmt.Sprintf("Expected '{' after '$:', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	body := p.parseBlock()
	if body == nil {
		return nil
	}
	return &RawLiteral{Position: pos, Body: body}
}

func (p *Parser) parseFormatSuffix(expr Node) Node {
	if p.peek.Type != TOKEN_CARET {
		return expr
	}

	pos := p.pos()
	p.advance() // ^

	if p.peek.Type == TOKEN_NUMBER {
		val := p.peek.Literal
		p.advance()

		if !strings.HasSuffix(val, "f") && !strings.HasSuffix(val, "F") {
			p.hasErrors = true
			errors.NewFatalError("0620",
				fmt.Sprintf("Expected 'f' after precision in ^%s", val),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}

		nStr := val[:len(val)-1]
		n, err := strconv.Atoi(nStr)
		if err != nil || n < 0 {
			p.hasErrors = true
			errors.NewFatalError("0621",
				fmt.Sprintf("Invalid precision '%s' in format", nStr),
				pos.Line, pos.Column, p.FileName)
			return nil
		}
		if n > 20 {
			p.hasErrors = true
			errors.NewFatalError("0622",
				fmt.Sprintf("Precision %d too large (max 20)", n),
				pos.Line, pos.Column, p.FileName)
			return nil
		}

		return &FormatExpr{
			Position: pos,
			Expr:     expr,
			Mode:     "Nf",
			N:        n,
		}
	}

	if p.peek.Type == TOKEN_IDENT && strings.HasPrefix(p.peek.Literal, "X") {
		val := p.peek.Literal[1:]
		p.advance()

		if p.peek.Type == TOKEN_LBRACE {
			p.advance()

			trimSet := ""
			for p.peek.Type == TOKEN_NUMBER {
				trimSet += p.peek.Literal
				p.advance()
				if p.peek.Type == TOKEN_COMMA {
					p.advance()
				}
			}

			if p.peek.Type != TOKEN_RBRACE {
				p.hasErrors = true
				errors.NewFatalError("0623",
					fmt.Sprintf("Expected '}' in ^X{...}, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()

			if trimSet == "" {
				p.hasErrors = true
				errors.NewFatalError("0624",
					"Empty trim set in ^X{}",
					pos.Line, pos.Column, p.FileName)
				return nil
			}

			return &FormatExpr{
				Position: pos,
				Expr:     expr,
				Mode:     "X",
				TrimSet:  trimSet,
			}
		}

		if val == "" {
			p.hasErrors = true
			errors.NewFatalError("0624",
				"Expected digits after 'X' in format",
				pos.Line, pos.Column, p.FileName)
			return nil
		}

		return &FormatExpr{
			Position: pos,
			Expr:     expr,
			Mode:     "X",
			TrimSet:  val,
		}
	}

	p.hasErrors = true
	errors.NewFatalError("0625",
		fmt.Sprintf("Expected 'Nf' or 'X...' after '^', got '%s'", p.peek.Literal),
		p.peek.Line, p.peek.Column, p.FileName)
	return nil
}

func (p *Parser) parseBinary(prec int) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	left := p.parseUnary()
	if left == nil {
		return nil
	}

	for {
		if p.hasErrors || errors.HasFatal() {
			break
		}

		op := p.peek.Literal
		opPos := p.pos()
		var nextPrec int
		switch p.peek.Type {
		case TOKEN_DOTDOT:
			nextPrec = 6
		case TOKEN_POW:
			nextPrec = 5
		case TOKEN_SHL, TOKEN_SHR:
			nextPrec = 5
		case TOKEN_STAR, TOKEN_SLASH, TOKEN_PERCENT:
			nextPrec = 4
		case TOKEN_PLUS, TOKEN_MINUS:
			nextPrec = 3
		case TOKEN_BIT_AND:
			nextPrec = 3
		case TOKEN_BIT_XOR:
			nextPrec = 2
		case TOKEN_LT, TOKEN_GT, TOKEN_EQUALS,
			TOKEN_NEQ, TOKEN_EQEQ, TOKEN_LTE, TOKEN_GTE:
			nextPrec = 2
		case TOKEN_BIT_OR, TOKEN_BIT_NAND:
			nextPrec = 1
		case TOKEN_AND:
			nextPrec = 1
		case TOKEN_OR:
			nextPrec = 0
		default:
			return left
		}

		if nextPrec < prec {
			break
		}

		p.advance()

		nextMinPrec := nextPrec + 1
		if nextPrec == 5 {
			nextMinPrec = nextPrec
		}
		right := p.parseBinary(nextMinPrec)
		if right == nil {
			return nil
		}

		if op == ".." {
			left = &RangeExpr{Position: opPos, Start: left, End: right}
		} else {
			left = &BinaryExpr{Position: opPos, Left: left, Op: op, Right: right}
		}
	}
	return left
}

func (p *Parser) parsePrimary() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	switch p.peek.Type {
	case TOKEN_NUMBER:
		pos := p.pos()
		val := p.peek.Literal
		p.advance()
		return &Number{Position: pos, Value: val}

	case TOKEN_UNICODE_LIT:
		pos := p.pos()
		hex := p.peek.Literal
		p.advance()

		cp, err := strconv.ParseUint(hex, 16, 32)
		if err != nil {
			p.hasErrors = true
			errors.NewFatalError("0124",
				fmt.Sprintf("Invalid Unicode codepoint '%s'", hex),
				pos.Line, pos.Column, p.FileName)
			return nil
		}
		if cp > 0x10FFFF {
			p.hasErrors = true
			errors.NewFatalError("0125",
				fmt.Sprintf("Unicode codepoint out of range: %s (max 10FFFF)", hex),
				pos.Line, pos.Column, p.FileName)
			return nil
		}
		if cp >= 0xD800 && cp <= 0xDFFF {
			p.hasErrors = true
			errors.NewFatalError("0126",
				fmt.Sprintf("Unicode codepoint %s is in surrogate range (D800-DFFF) — not valid UTF-8", hex),
				pos.Line, pos.Column, p.FileName)
			return nil
		}

		return &UnicodeLiteral{Position: pos, Codepoint: uint32(cp)}

	case TOKEN_LBRACE:
		pos := p.pos()
		p.advance()
		elements := []*DictElement{}
		if p.peek.Type != TOKEN_RBRACE {
			for {
				var keyName string
				isStringKey := false
				keyPos := p.pos()

				if p.peek.Type == TOKEN_IDENT {
					keyName = p.peek.Literal
					p.advance()
				} else if p.peek.Type == TOKEN_STRING {
					keyName = p.peek.Literal
					isStringKey = true
					p.advance()
				} else {
					p.hasErrors = true
					errors.NewFatalError("0650",
						fmt.Sprintf("Expected key in dict literal, got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}

				if p.peek.Type != TOKEN_COLON {
					p.hasErrors = true
					errors.NewFatalError("0651",
						fmt.Sprintf("Expected ':' after key, got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				p.advance()

				value := p.parseExpression()
				if value == nil {
					return nil
				}

				elements = append(elements, &DictElement{
					Position:    keyPos,
					Key:         keyName,
					IsStringKey: isStringKey,
					Value:       value,
				})

				if p.peek.Type == TOKEN_COMMA {
					p.advance()
					continue
				}
				break
			}
		}
		if p.peek.Type != TOKEN_RBRACE {
			p.hasErrors = true
			errors.NewFatalError("0652",
				fmt.Sprintf("Expected '}' in dict literal, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()
		return &DictLiteral{Position: pos, Elements: elements}

	case TOKEN_STRING:
		pos := p.pos()
		val := p.peek.Literal
		p.advance()
		return &String{Position: pos, Value: val}

	case TOKEN_CHARLIT:
		pos := p.pos()
		val := p.peek.Literal
		p.advance()
		if len(val) == 0 {
			p.hasErrors = true
			errors.NewFatalError("0112", "Empty char literal",
				pos.Line, pos.Column, p.FileName)
			return nil
		}
		return &CharLiteral{Position: pos, Value: val[0]}

	case TOKEN_IDENT:
		pos := p.pos()
		name := p.peek.Literal
		p.advance()

		if p.peek.Type == TOKEN_PLUSPLUS || p.peek.Type == TOKEN_MINUSMINUS {
			op := p.peek.Literal
			p.advance()
			return &PostfixExpr{Position: pos, VarName: name, Op: op}
		}

		if p.peek.Type == TOKEN_LBRACE {
			debug.Debug("parsePrimary: IDENT '%s' followed by '{', objectNames=%v, enumValueNames=%v\n", name, p.objectNames, p.enumValueNames)
			if p.objectNames[name] {
				debug.Debug("parsePrimary: '%s' is object name\n", name)
				return p.parseObjectInstance(name, pos)
			}
			if p.enumValueNames[name] {
				debug.Debug("parsePrimary: '%s' is enum value, returning Ident\n", name)
				return &Ident{Position: pos, Name: name}
			}
			debug.Debug("parsePrimary: '%s' not found in objectNames or enumValueNames, parsing as error instance\n", name)
			return p.parseErrorInstance(name, pos)
		}

		if p.peek.Type == TOKEN_LPAREN {
			return p.parseCall(name, pos)
		}

		return &Ident{Position: pos, Name: name}

	case TOKEN_KEYWORD:
		pos := p.pos()
		if p.peek.Literal == "this" || p.peek.Literal == "self" {
			name := p.peek.Literal
			p.advance()
			return &Ident{Position: pos, Name: name}
		}
		if p.peek.Literal == "new" {
			p.hasErrors = true
			errors.NewFatalError("0599",
				"'new' is only allowed at module level for error type declarations: 'new Name{...} inherit Parent'",
				p.peek.Line, p.peek.Column, p.FileName)
			p.advance()
			return nil
		}

		if p.peek.Literal == "null" {
			p.advance()
			return &NullLiteral{Position: pos}
		}

		if p.peek.Literal == "true" || p.peek.Literal == "false" {
			val := p.peek.Literal
			p.advance()
			return &Ident{Position: pos, Name: val}
		}
		if p.peek.Literal == "const" {
			p.advance()
			return p.parsePrimary()
		}
		if p.peek.Literal == "type" {
			return p.parseTypeOf()
		}
		if p.peek.Literal == "Error" {
			pos := p.pos()
			p.advance() // Error
			if p.peek.Type != TOKEN_LBRACE {
				p.hasErrors = true
				errors.NewFatalError("0590",
					"Expected '{' after 'Error'",
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			return p.parseErrorInstance("Error", pos)
		}

		if p.peek.Literal == "notready" {
			litPos := p.pos()
			p.advance()
			// 'notready' не может быть функцией или индексироваться.
			if p.peek.Type == TOKEN_LPAREN || p.peek.Type == TOKEN_LBRACKET {
				p.hasErrors = true
				errors.NewFatalError("0662",
					"'notready' is not a type and not callable",
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			return &NotReady{Position: litPos}
		}
		p.hasErrors = true
		errors.NewFatalError("0505",
			fmt.Sprintf("Unexpected keyword in expression: '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		p.advance()
		return nil

	case TOKEN_LPAREN:
		pos := p.pos()
		p.advance()
		first := p.parseExpression()
		if first == nil {
			return nil
		}

		if p.peek.Type == TOKEN_COMMA {
			items := []Node{first}
			for p.peek.Type == TOKEN_COMMA {
				p.advance()
				item := p.parseExpression()
				if item == nil {
					return nil
				}
				items = append(items, item)
			}
			p.expect(TOKEN_RPAREN)
			if p.hasErrors || errors.HasFatal() {
				return nil
			}
			return &ArrayLiteral{Position: pos, Elements: items}
		}

		p.expect(TOKEN_RPAREN)
		if p.hasErrors || errors.HasFatal() {
			return nil
		}

		return first

	case TOKEN_LBRACKET:
		pos := p.pos()
		p.advance()
		elements := []Node{}
		if p.peek.Type != TOKEN_RBRACKET {
			for {
				expr := p.parseExpression()
				if expr == nil {
					return nil
				}
				elements = append(elements, expr)
				if p.peek.Type == TOKEN_COMMA {
					p.advance()
					continue
				} else {
					break
				}
			}
		}
		if p.peek.Type != TOKEN_RBRACKET {
			p.hasErrors = true
			errors.NewFatalError("0515",
				fmt.Sprintf("Expected ']', got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		p.advance()
		return &ArrayLiteral{Position: pos, Elements: elements}

	default:
		p.hasErrors = true

		if p.peek.Type == TOKEN_EOF {
			errors.NewFatalError("0523",
				"Unexpected end of file — expected an expression",
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}

		errors.NewFatalError("0506",
			fmt.Sprintf("Unexpected token in expression: '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		p.advance()
		return nil
	}
}

func (p *Parser) parseArrayType() string {
	if p.peek.Type != TOKEN_LBRACKET {
		return "arr"
	}

	p.advance()

	var innerType string
	if p.peek.Type == TOKEN_IDENT {
		innerType = p.peek.Literal
		p.advance()
	} else if p.peek.Type == TOKEN_KEYWORD {
		switch p.peek.Literal {
		case "int", "string", "float", "double", "bool", "char", "any", "Object":
			innerType = p.peek.Literal
			p.advance()
		case "void":
			p.hasErrors = true
			errors.NewFatalError("0560",
				"Array element type cannot be 'void'",
				p.peek.Line, p.peek.Column, p.FileName)
			return ""
		case "arr":
			p.advance()
			innerType = p.parseArrayType()
		default:
			p.hasErrors = true
			errors.NewFatalError("0561",
				fmt.Sprintf("Unknown element type in arr[], got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return ""
		}
	} else {
		p.hasErrors = true
		errors.NewFatalError("0561",
			fmt.Sprintf("Unknown element type in arr[], got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return ""
	}

	if p.peek.Type != TOKEN_RBRACKET {
		p.hasErrors = true
		errors.NewFatalError("0514",
			fmt.Sprintf("Expected ']', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return ""
	}
	p.advance()

	return "arr[" + innerType + "]"
}

func parseArrayElemTypeFromFullType(fullType string) string {
	if fullType == "arr" {
		return ""
	}
	if !strings.HasPrefix(fullType, "arr[") {
		return fullType
	}
	return fullType[4 : len(fullType)-1]
}

// parseErrorDecl — разбирает error-тип: new Name{...} inherit Parent
// (вызывается после того, как `new` уже съеден).
func (p *Parser) parseErrorDecl(pos Position) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	// Имя типа — с заглавной
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0580",
			fmt.Sprintf("Expected error type name after 'new', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	namePos := p.pos()
	p.advance()

	if name[0] < 'A' || name[0] > 'Z' {
		p.hasErrors = true
		errors.NewFatalError("0581",
			fmt.Sprintf("Error type name must start with uppercase letter, got '%s'", name),
			namePos.Line, namePos.Column, p.FileName)
		return nil
	}

	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0582",
			fmt.Sprintf("Expected '{' after error type name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	fields := []*ErrorField{}

	if p.peek.Type != TOKEN_RBRACE {
		for {
			fieldPos := p.pos()

			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0583",
					fmt.Sprintf("Expected field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldName := p.peek.Literal
			p.advance()

			if p.peek.Type != TOKEN_COLON {
				p.hasErrors = true
				errors.NewFatalError("0584",
					fmt.Sprintf("Expected ':' after field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()

			if !p.isType(p.peek) {
				p.hasErrors = true
				errors.NewFatalError("0585",
					fmt.Sprintf("Expected field type, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldType := p.peek.Literal
			p.advance()

			var defaultValue Node
			if p.peek.Type == TOKEN_LBRACKET {
				p.advance()
				defaultValue = p.parseExpression()
				if defaultValue == nil {
					return nil
				}
				if p.peek.Type != TOKEN_RBRACKET {
					p.hasErrors = true
					errors.NewFatalError("0586",
						fmt.Sprintf("Expected ']' after default value, got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return nil
				}
				p.advance()
			}

			fields = append(fields, &ErrorField{
				Position:     fieldPos,
				Name:         fieldName,
				Type:         fieldType,
				DefaultValue: defaultValue,
			})

			if p.peek.Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
	}

	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0587",
			fmt.Sprintf("Expected '}' after error fields, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	// inherit Parent
	if p.peek.Type != TOKEN_KEYWORD || p.peek.Literal != "inherit" {
		p.hasErrors = true
		errors.NewFatalError("0597",
			fmt.Sprintf("Expected 'inherit' after error fields, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	if p.peek.Type != TOKEN_IDENT && !(p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "Error") {
		p.hasErrors = true
		errors.NewFatalError("0589",
			fmt.Sprintf("Expected parent error type after 'inherit', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	parent := p.peek.Literal
	p.advance()

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	return &ErrorDecl{
		Position: pos,
		Name:     name,
		Fields:   fields,
		Parent:   parent,
	}
}

func (p *Parser) parseErrorInstance(typeName string, pos Position) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	p.advance() // {

	fields := make(map[string]Node)

	if p.peek.Type != TOKEN_RBRACE {
		for {
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0591",
					fmt.Sprintf("Expected field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldName := p.peek.Literal
			p.advance()

			if p.peek.Type != TOKEN_COLON {
				p.hasErrors = true
				errors.NewFatalError("0592",
					fmt.Sprintf("Expected ':' after field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()

			value := p.parseExpression()
			if value == nil {
				return nil
			}

			if _, exists := fields[fieldName]; exists {
				p.hasErrors = true
				errors.NewFatalError("0594",
					fmt.Sprintf("Duplicate field '%s' in error instance", fieldName),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fields[fieldName] = value

			if p.peek.Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
	}

	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0593",
			fmt.Sprintf("Expected '}' after error fields, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()

	return &ErrorInstance{
		Position: pos,
		TypeName: typeName,
		Fields:   fields,
	}
}

func (p *Parser) parseThrow() Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}

	pos := p.pos()
	p.advance() // throw

	if p.peek.Type == TOKEN_SEMICOLON || p.peek.Type == TOKEN_RBRACE || p.peek.Type == TOKEN_EOF {
		p.hasErrors = true
		errors.NewFatalError("0579",
			"throw requires an expression",
			pos.Line, pos.Column, p.FileName)
		return nil
	}

	expr := p.parseExpression()
	if expr == nil {
		return nil
	}

	if p.peek.Type == TOKEN_SEMICOLON {
		p.advance()
	}

	return &ThrowStmt{Position: pos, Expr: expr}
}

// parseType читает тип: простое имя, arr[...], T<...>.
func (p *Parser) parseType() string {
	if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "T" {
		return p.parseUnionType()
	}

	if p.peek.Literal == "arr" {
		p.advance()
		if p.peek.Type == TOKEN_LBRACKET {
			return p.parseArrayType()
		}
		return "arr[any]"
	}

	if !p.isType(p.peek) {
		return ""
	}

	typ := p.peek.Literal
	p.advance()
	return typ
}

// parseUnionType читает T<A, B, ...>.
func (p *Parser) parseUnionType() string {
	p.advance() // T

	if p.peek.Type != TOKEN_LT {
		p.hasErrors = true
		errors.NewFatalError("0608",
			fmt.Sprintf("Expected '<' after 'T', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return ""
	}
	p.advance()

	types := []string{}
	for {
		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "T" {
			p.hasErrors = true
			errors.NewFatalError("0611",
				"Cannot nest T<...> inside T<...>",
				p.peek.Line, p.peek.Column, p.FileName)
			return ""
		}

		t := p.parseType()
		if t == "" {
			return ""
		}
		types = append(types, t)

		if p.peek.Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}

	if len(types) == 0 {
		p.hasErrors = true
		errors.NewFatalError("0610",
			"T<...> requires at least one type",
			p.peek.Line, p.peek.Column, p.FileName)
		return ""
	}

	if p.peek.Type != TOKEN_GT {
		p.hasErrors = true
		errors.NewFatalError("0609",
			fmt.Sprintf("Expected '>' after T<...>, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return ""
	}
	p.advance()

	if len(types) == 1 {
		return types[0]
	}
	return "T<" + strings.Join(types, ",") + ">"
}

// parsePostfix обрабатывает цепочку постфиксных операций:
//
//	expr.field
//	expr.method(args)
//	expr.length
//	expr[index]
func (p *Parser) parsePostfix(expr Node) Node {
	if p.hasErrors || errors.HasFatal() {
		return expr
	}
	for {
		if p.hasErrors || errors.HasFatal() {
			return nil
		}
		// Проверка на notready ТОЛЬКО если дальше идет [ или .
		if _, isNR := expr.(*NotReady); isNR {
			if p.peek.Type == TOKEN_LBRACKET || p.peek.Type == TOKEN_DOT {
				p.hasErrors = true
				errors.NewFatalError("0662",
					"'notready' is not a type and not callable/indexable",
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			return expr
		}
		// A{...} / mod.A{...} — копия объекта
		if id, ok := expr.(*Ident); ok && p.peek.Type == TOKEN_LBRACE {
			if p.objectNames[id.Name] || p.qualObjectNames[id.Name] {
				return p.parseObjectInstance(id.Name, id.Position)
			}
			return expr
		}
		if p.peek.Type == TOKEN_LBRACKET {
			p.advance()
			indexPos := p.pos()
			index := p.parseExpression()
			if index == nil {
				return nil
			}
			if p.peek.Type != TOKEN_RBRACKET {
				p.hasErrors = true
				errors.NewFatalError("0516",
					fmt.Sprintf("Expected ']', got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
			if ident, ok := expr.(*Ident); ok {
				expr = &ArrayIndex{
					Position: ident.Position,
					Name:     ident.Name,
					Index:    index,
				}
			} else {
				p.hasErrors = true
				errors.NewFatalError("0516",
					"Array indexing is only supported on identifiers",
					indexPos.Line, indexPos.Column, p.FileName)
				return nil
			}
			continue
		}
		if p.peek.Type != TOKEN_DOT {
			return expr
		}
		p.advance()
		if p.peek.Type == TOKEN_IDENT && p.peek.Literal == "length" {
			p.advance()
			lenPos := p.pos()
			if ident, ok := expr.(*Ident); ok {
				expr = &ArrayLength{
					Position: ident.Position,
					Name:     ident.Name,
				}
			} else {
				p.hasErrors = true
				errors.NewFatalError("0520",
					".length is only supported on identifiers",
					lenPos.Line, lenPos.Column, p.FileName)
				return nil
			}
			continue
		}
		if p.peek.Type == TOKEN_IDENT {
			methodName := p.peek.Literal
			methodPos := p.pos()
			p.advance()
			// mod.A ... → синтетический Ident "mod.A"; цикл разберёт
			// .field / .method() / {...} уже относительно него.
			// Только если дальше '.' или '{' (иначе это вызов mod.func()).
			if id, ok := expr.(*Ident); ok && p.importQualifiers[id.Name] &&
				(p.peek.Type == TOKEN_DOT || p.peek.Type == TOKEN_LBRACE) {
				qual := id.Name + "." + methodName
				p.qualObjectNames[qual] = true
				expr = &Ident{Position: id.Position, Name: qual}
				continue
			}
			if p.peek.Type == TOKEN_LPAREN {
				callArgs := p.parseArgList()
				if callArgs == nil {
					return nil
				}
				var recvName string
				if id, ok := expr.(*Ident); ok {
					recvName = id.Name
				}
				expr = &CallExpr{
					Position:     methodPos,
					Name:         methodName,
					Args:         callArgs,
					Receiver:     recvName,
					ReceiverNode: expr,
				}
				continue
			}
			if ident, ok := expr.(*Ident); ok {
				expr = &FieldAccess{
					Position: ident.Position,
					Object:   ident.Name,
					Field:    methodName,
				}
			} else {
				p.hasErrors = true
				errors.NewFatalError("0520",
					"Field access is only supported on identifiers",
					methodPos.Line, methodPos.Column, p.FileName)
				return nil
			}
			continue
		}
		p.hasErrors = true
		errors.NewFatalError("0520",
			fmt.Sprintf("Expected field or method name after '.', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
}

// ============================================================================
// True-OOP: object / class / object instance
// ============================================================================

// parseObjectDecl разбирает object [*]Name include { ... } (после `object`).
func (p *Parser) parseObjectDecl(pos Position) *ObjectDecl {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	isExport := true
	if p.peek.Type == TOKEN_STAR {
		isExport = false
		p.advance()
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0710",
			fmt.Sprintf("Expected object name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	namePos := p.pos()
	p.advance()
	if p.peek.Type != TOKEN_KEYWORD || p.peek.Literal != "include" {
		p.hasErrors = true
		errors.NewFatalError("0711",
			fmt.Sprintf("Expected 'include' after object name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance() // include
	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0712",
			fmt.Sprintf("Expected '{' after 'include', got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance() // {
	od := &ObjectDecl{
		Position: pos,
		NamePos:  namePos,
		Name:     name,
		IsExport: isExport,
		File:     p.FileName,
		Fields:   []*ObjectField{},
		Classes:  []string{},
		Errors:   []string{},
	}
	for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}
		switch {
		case p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "class":
			p.advance() // class
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0714",
					fmt.Sprintf("Expected class name in include, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			od.Classes = append(od.Classes, p.peek.Literal)
			p.advance()
		case p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "err":
			p.advance() // err
			if p.peek.Type != TOKEN_IDENT && !(p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "Error") {
				p.hasErrors = true
				errors.NewFatalError("0715",
					fmt.Sprintf("Expected error type after 'err', got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			od.Errors = append(od.Errors, p.peek.Literal)
			p.advance()
		case p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "const":
			p.advance() // const
			if !p.isType(p.peek) {
				p.hasErrors = true
				errors.NewFatalError("0716",
					fmt.Sprintf("Expected type after 'const' in object, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldType := p.parseType()
			fieldPos := p.pos()
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0717",
					fmt.Sprintf("Expected constant name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldName := p.peek.Literal
			p.advance()
			if p.peek.Type != TOKEN_EQUALS {
				p.hasErrors = true
				errors.NewFatalError("0718",
					fmt.Sprintf("Object constant '%s' requires an initializer", fieldName),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
			val := p.parseExpression()
			if val == nil {
				return nil
			}
			od.Fields = append(od.Fields, &ObjectField{
				Position:     fieldPos,
				Name:         fieldName,
				Type:         fieldType,
				DefaultValue: val,
				IsConst:      true,
			})
		case p.isType(p.peek):
			fieldType := p.parseType()
			fieldPos := p.pos()
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0717",
					fmt.Sprintf("Expected field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldName := p.peek.Literal
			p.advance()
			var def Node
			if p.peek.Type == TOKEN_EQUALS {
				p.advance()
				def = p.parseExpression()
				if def == nil {
					return nil
				}
			}
			od.Fields = append(od.Fields, &ObjectField{
				Position:     fieldPos,
				Name:         fieldName,
				Type:         fieldType,
				DefaultValue: def,
			})
		default:
			p.hasErrors = true
			errors.NewFatalError("0713",
				fmt.Sprintf("Unexpected member in object include: '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		if p.peek.Type == TOKEN_COMMA || p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
	}
	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0719",
			fmt.Sprintf("Expected '}' after object include, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	return od
}

// parseClassDecl разбирает class Name { methods } (после `class`). Всегда приватный.
func (p *Parser) parseClassDecl(pos Position) *ClassDecl {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0720",
			fmt.Sprintf("Expected class name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	namePos := p.pos()
	p.advance()
	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0721",
			fmt.Sprintf("Expected '{' after class name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance() // {
	cd := &ClassDecl{
		Position: pos,
		NamePos:  namePos,
		Name:     name,
		File:     p.FileName,
		Methods:  []*Function{},
	}
	for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}
		isAsyncStart := p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "async"
		if !p.isType(p.peek) && !isAsyncStart {
			p.hasErrors = true
			errors.NewFatalError("0722",
				fmt.Sprintf("Expected method declaration in class '%s', got '%s'", name, p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		fn := p.parseFunction()
		if fn == nil {
			return nil
		}
		fn.ClassName = name
		fn.IsExport = false
		cd.Methods = append(cd.Methods, fn)
	}
	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0723",
			fmt.Sprintf("Expected '}' after class body, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	return cd
}

// parseImportTail — '&alias' и/или '{ ... }' после пути, в любом порядке.
func (p *Parser) parseImportTail(imp *Import) {
	if p.selectivePaths == nil {
		p.selectivePaths = make(map[string]bool)
	}
	for {
		if p.peek.Type == TOKEN_AMPERSAND {
			p.advance()
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0551",
					fmt.Sprintf("Expected alias name after '&', got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return
			}
			imp.Alias = p.peek.Literal
			p.advance()
			continue
		}
		if p.peek.Type == TOKEN_LBRACE {
			if p.selectivePaths[imp.Path] {
				p.hasErrors = true
				errors.NewFatalError("0729",
					fmt.Sprintf("Module '%s' is already imported selectively — list all names in one '{ ... }'", imp.Path),
					p.peek.Line, p.peek.Column, p.FileName)
				return
			}
			p.selectivePaths[imp.Path] = true
			p.advance() // {
			seen := make(map[string]bool)
			for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
				if p.peek.Type != TOKEN_IDENT &&
					!(p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "Error") {
					p.hasErrors = true
					errors.NewFatalError("0730",
						fmt.Sprintf("Expected name in import list, got '%s'", p.peek.Literal),
						p.peek.Line, p.peek.Column, p.FileName)
					return
				}
				itemPos := p.pos()
				name := p.peek.Literal
				p.advance()
				isFunc := false
				if p.peek.Type == TOKEN_LPAREN {
					isFunc = true
					p.advance()
					if p.peek.Type != TOKEN_RPAREN {
						p.hasErrors = true
						errors.NewFatalError("0731",
							fmt.Sprintf("Arguments are not allowed in import list: use '%s()', not '%s(...)'", name, name),
							p.peek.Line, p.peek.Column, p.FileName)
						return
					}
					p.advance()
				}
				if seen[name] {
					p.hasErrors = true
					errors.NewFatalError("0733",
						fmt.Sprintf("Duplicate name '%s' in import list", name),
						itemPos.Line, itemPos.Column, p.FileName)
					return
				}
				seen[name] = true
				imp.Items = append(imp.Items, &ImportItem{
					Position: itemPos, Name: name, IsFunc: isFunc,
				})
				if p.peek.Type == TOKEN_COMMA {
					p.advance()
					continue
				}
				break
			}
			if p.peek.Type != TOKEN_RBRACE {
				p.hasErrors = true
				errors.NewFatalError("0734",
					fmt.Sprintf("Expected '}' after import list, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return
			}
			p.advance()
			continue
		}
		break
	}
}

// parseEnumDecl разбирает enum [*]Name { Val, VAL } (после `enum`).
func (p *Parser) parseEnumDecl(pos Position) *EnumDecl {
	debug.Debug("parseEnumDecl: ENTERED, hasErrors=%v, hasFatal=%v, peek=%s(%s)\n", p.hasErrors, errors.HasFatal(), p.peek.Literal, p.peek.Type)
	debug.Debug("parseEnumDecl: ENTERED, peek=%s (%s)\n", p.peek.Literal, p.peek.Type)
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	isExport := true
	if p.peek.Type == TOKEN_STAR {
		isExport = false
		p.advance()
	}
	if p.peek.Type != TOKEN_IDENT {
		p.hasErrors = true
		errors.NewFatalError("0735",
			fmt.Sprintf("Expected enum name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	name := p.peek.Literal
	namePos := p.pos()
	p.advance()
	if p.peek.Type != TOKEN_LBRACE {
		p.hasErrors = true
		errors.NewFatalError("0736",
			fmt.Sprintf("Expected '{' after enum name, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance() // {
	ed := &EnumDecl{
		Position: pos,
		NamePos:  namePos,
		Name:     name,
		IsExport: isExport,
		File:     p.FileName,
		Values:   []*EnumValue{},
	}
	seen := make(map[string]bool)
	for p.peek.Type != TOKEN_RBRACE && p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}
		if p.peek.Type != TOKEN_IDENT {
			p.hasErrors = true
			errors.NewFatalError("0737",
				fmt.Sprintf("Expected enum value name, got '%s'", p.peek.Literal),
				p.peek.Line, p.peek.Column, p.FileName)
			return nil
		}
		vpos := p.pos()
		vname := p.peek.Literal
		p.advance()
		if seen[vname] {
			p.hasErrors = true
			errors.NewFatalError("0738",
				fmt.Sprintf("Duplicate value '%s' in enum '%s'", vname, name),
				vpos.Line, vpos.Column, p.FileName)
			return nil
		}
		seen[vname] = true
		if p.enumValueNames == nil {
			p.enumValueNames = make(map[string]bool)
		}
		p.enumValueNames[vname] = true
		debug.Debug("parseEnumDecl: registered '%s', map now has %d entries\n", vname, len(p.enumValueNames))
		debug.Debug("parseEnumDecl: registered enum value '%s' for enum '%s'\n", vname, name)
		ed.Values = append(ed.Values, &EnumValue{Position: vpos, Name: vname})
		if p.peek.Type == TOKEN_COMMA || p.peek.Type == TOKEN_SEMICOLON {
			p.advance()
		}
	}
	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0739",
			fmt.Sprintf("Expected '}' after enum values, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	return ed
}

// parseObjectInstance разбирает A{field: value, ...} (копия объекта).
func (p *Parser) parseObjectInstance(name string, pos Position) Node {
	if p.hasErrors || errors.HasFatal() {
		return nil
	}
	p.advance() // {
	fields := make(map[string]Node)
	if p.peek.Type != TOKEN_RBRACE {
		for {
			if p.peek.Type != TOKEN_IDENT {
				p.hasErrors = true
				errors.NewFatalError("0725",
					fmt.Sprintf("Expected field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fieldName := p.peek.Literal
			p.advance()
			if p.peek.Type != TOKEN_COLON {
				p.hasErrors = true
				errors.NewFatalError("0726",
					fmt.Sprintf("Expected ':' after field name, got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			p.advance()
			value := p.parseExpression()
			if value == nil {
				return nil
			}
			if _, exists := fields[fieldName]; exists {
				p.hasErrors = true
				errors.NewFatalError("0727",
					fmt.Sprintf("Duplicate field '%s' in object instance", fieldName),
					p.peek.Line, p.peek.Column, p.FileName)
				return nil
			}
			fields[fieldName] = value
			if p.peek.Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
	}
	if p.peek.Type != TOKEN_RBRACE {
		p.hasErrors = true
		errors.NewFatalError("0728",
			fmt.Sprintf("Expected '}' after object fields, got '%s'", p.peek.Literal),
			p.peek.Line, p.peek.Column, p.FileName)
		return nil
	}
	p.advance()
	return &ObjectInstance{
		Position:   pos,
		ObjectName: name,
		Fields:     fields,
	}
}

// AddEnumValue регистрирует имя значения enum из импорта.
// Нужно, чтобы `VAL {` разбиралось как значение + блок, а не error-инстанс.
func (p *Parser) AddEnumValue(name string) {
	if p.enumValueNames == nil {
		p.enumValueNames = make(map[string]bool)
	}
	p.enumValueNames[name] = true
}

// initMaps — ленивая инициализация словарей (вызывается один раз).
func (p *Parser) initMaps() {
	if p.objectNames == nil {
		p.objectNames = make(map[string]bool)
	}
	if p.qualObjectNames == nil {
		p.qualObjectNames = make(map[string]bool)
	}
	if p.importQualifiers == nil {
		p.importQualifiers = make(map[string]bool)
	}
	if p.enumValueNames == nil {
		p.enumValueNames = make(map[string]bool)
	}
	if p.selectivePaths == nil {
		p.selectivePaths = make(map[string]bool)
	}
}

// AddObjectName регистрирует имя объекта из импорта.
func (p *Parser) AddObjectName(name string) {
	if p.objectNames == nil {
		p.objectNames = make(map[string]bool)
	}
	p.objectNames[name] = true
}

// AddQualObjectName регистрирует квалифицированное имя объекта (mod.A).
func (p *Parser) AddQualObjectName(name string) {
	if p.qualObjectNames == nil {
		p.qualObjectNames = make(map[string]bool)
	}
	p.qualObjectNames[name] = true
}

// ParseImports — первый проход: читает только use-импорты.
// Лексер останавливается на первом токене после импортов.
func (p *Parser) ParseImports() []*Import {
	p.advance()
	if errors.HasFatal() {
		return nil
	}
	p.initMaps()

	var imports []*Import
	for p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "use" {
		if p.hasErrors || errors.HasFatal() {
			break
		}
		imp := p.parseImport()
		if imp != nil {
			imports = append(imports, imp)
		}
		if errors.HasFatal() {
			break
		}
	}
	return imports
}

// ParseRest — второй проход: парсит объявления и тела функций.
// Вызывается после того, как импорты загружены и их enum-значения/объекты
// зарегистрированы в парсере через AddEnumValue/AddObjectName.
func (p *Parser) ParseRest(imports []*Import) *Program {
	prog := &Program{
		Position:   p.pos(),
		Imports:    imports,
		Functions:  []*Function{},
		GlobalVars: []*VarDecl{},
		Objects:    []*ObjectDecl{},
		Classes:    []*ClassDecl{},
	}

	// === Цикл объявлений верхнего уровня ===
	for {
		debug.Debug("Second loop top: peek=%q type=%s hasErrors=%v hasFatal=%v\n",
			p.peek.Literal, p.peek.Type, p.hasErrors, errors.HasFatal())
		if p.hasErrors || errors.HasFatal() {
			break
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "const" {
			pos := p.pos()
			p.advance()
			if p.isType(p.peek) {
				node := p.parseConstVarDeclAfterConst(pos, true)
				if vd, ok := node.(*VarDecl); ok && vd != nil {
					prog.GlobalVars = append(prog.GlobalVars, vd)
				}
			} else {
				p.hasErrors = true
				errors.NewFatalError("0502",
					fmt.Sprintf("Expected type after 'const', got '%s'", p.peek.Literal),
					p.peek.Line, p.peek.Column, p.FileName)
				return prog
			}
			if errors.HasFatal() {
				return prog
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "new" {
			pos := p.pos()
			p.advance()
			node := p.parseErrorDecl(pos)
			if ed, ok := node.(*ErrorDecl); ok && ed != nil {
				prog.ErrorDecls = append(prog.ErrorDecls, ed)
			}
			if errors.HasFatal() {
				return prog
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "enum" {
			pos := p.pos()
			p.advance()
			ed := p.parseEnumDecl(pos)
			if ed != nil {
				prog.Enums = append(prog.Enums, ed)
			}
			if errors.HasFatal() {
				return prog
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "object" {
			pos := p.pos()
			p.advance()
			od := p.parseObjectDecl(pos)
			if od != nil {
				prog.Objects = append(prog.Objects, od)
				p.objectNames[od.Name] = true
			}
			if errors.HasFatal() {
				return prog
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "class" {
			pos := p.pos()
			p.advance()
			cd := p.parseClassDecl(pos)
			if cd != nil {
				prog.Classes = append(prog.Classes, cd)
			}
			if errors.HasFatal() {
				return prog
			}
			continue
		}

		break
	}

	// === Цикл функций и оставшихся объявлений ===
	funcCount := 0
	for p.peek.Type != TOKEN_EOF {
		if p.hasErrors || errors.HasFatal() {
			break
		}

		if p.peek.Type == TOKEN_INCLUDE_C {
			inc := p.parseIncludeC()
			if inc != nil {
				prog.GlobalIncludeC = append(prog.GlobalIncludeC, inc.Code)
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "enum" {
			pos := p.pos()
			p.advance()
			ed := p.parseEnumDecl(pos)
			if ed != nil {
				prog.Enums = append(prog.Enums, ed)
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "object" {
			pos := p.pos()
			p.advance()
			od := p.parseObjectDecl(pos)
			if od != nil {
				prog.Objects = append(prog.Objects, od)
				p.objectNames[od.Name] = true
			}
			continue
		}

		if p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "class" {
			pos := p.pos()
			p.advance()
			cd := p.parseClassDecl(pos)
			if cd != nil {
				prog.Classes = append(prog.Classes, cd)
			}
			continue
		}

		isAsyncStart := p.peek.Type == TOKEN_KEYWORD && p.peek.Literal == "async"
		if p.isType(p.peek) || isAsyncStart {
			lexPos, lexLine, lexCol, lexComment := p.lexer.Snapshot()
			savedCurrent := p.current
			savedPeek := p.peek
			savedHasErrors := p.hasErrors
			fn := p.parseFunction()
			if fn != nil && !p.hasErrors {
				prog.Functions = append(prog.Functions, fn)
				funcCount++
			} else {
				p.lexer.Restore(lexPos, lexLine, lexCol, lexComment)
				p.current = savedCurrent
				p.peek = savedPeek
				p.hasErrors = savedHasErrors
				errors.ClearFatal()
				vd := p.parseGlobalVarDecl()
				if vd != nil {
					prog.GlobalVars = append(prog.GlobalVars, vd)
				} else {
					p.advance()
				}
			}
		} else {
			p.advance()
		}
	}
	return prog
}

// parseDeclModifiers — модификаторы между типом и именем:
//
//	'*' — приватность (только на уровне модуля, allowStar)
//	'&' — ссылка
//
// Порядок любой: 'int &*f', 'int *&f'. Повтор одного и того же — ошибка.
func (p *Parser) parseDeclModifiers(allowStar bool) (isExport bool, isRef bool, ok bool) {
	isExport = true
	seenStar, seenAmp := false, false
	for {
		switch p.peek.Type {
		case TOKEN_STAR:
			if !allowStar {
				p.hasErrors = true
				errors.NewFatalError("0562",
					"Unexpected '*' — private names are only allowed at module level",
					p.peek.Line, p.peek.Column, p.FileName)
				return false, false, false
			}
			if seenStar {
				p.hasErrors = true
				errors.NewFatalError("0562", "Duplicate '*' modifier",
					p.peek.Line, p.peek.Column, p.FileName)
				return false, false, false
			}
			seenStar = true
			isExport = false
			p.advance()
		case TOKEN_AMPERSAND:
			if seenAmp {
				p.hasErrors = true
				errors.NewFatalError("0562", "Duplicate '&' modifier — references to references do not exist",
					p.peek.Line, p.peek.Column, p.FileName)
				return false, false, false
			}
			seenAmp = true
			isRef = true
			p.advance()
		default:
			return isExport, isRef, true
		}
	}
}
