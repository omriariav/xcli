// Package guard decides, from a shell command line alone, whether running it
// may make xcli send a request that needs approval or change local data. It
// backs `xcli guard claude-code`, a Claude Code PreToolUse hook that turns
// such a command into a question for the user even when their settings
// pre-approve xcli.
//
// This is best-effort by nature: a shell is a programming language, and a
// command line can build any command at run time. The guard is right on
// ordinary command lines and errs towards asking when it cannot tell, but a
// determined command line can still get past it: an alias, function or
// variable defined in an earlier tool call; a script file, Makefile, npm
// script, git alias or other program that runs xcli itself; a renamed or
// linked copy of the binary; a name built entirely at run time ($CMD, or
// $(printf ...)) on a line without the text "xcli"; interpreter code (a
// one-liner or a here-document) that builds the name at run time, from
// pieces, escapes or the working directory (cd .../xcli && python3 - with
// os.path.basename(os.getcwd())), or that loads a module or script file
// that runs xcli.
//
// Rules, applied to each simple command of the line:
//
//  1. The line is lexed like a POSIX shell: quotes ('..', "..", $'..' with
//     its escapes decoded), backslash escapes, comments, line continuations,
//     the separators ; && || | |& & and newlines, redirections,
//     here-documents (their bodies are data; an unquoted body's $(..) and
//     `..` still run and are checked; a body ends where bash and zsh end
//     it: "EOF\r" is not "EOF", and an unquoted body's backslash-newline
//     joins lines first), and nested commands in $(..), `..`, <(..), >(..),
//     ( .. ), { ..; } and the bodies of if/for/while/until/case. A
//     here-document opened inside $(..) or <(..) with its body after it
//     does not parse (bash reads the body, zsh runs those lines). Leading
//     VAR=value assignments are skipped.
//  2. A simple command runs xcli when its command word, after quote
//     decoding, has the base name xcli (any case), also after the wrappers
//     command, builtin, exec, env, nohup, time, timeout, nice, stdbuf,
//     noglob, sudo, busybox and toybox. A command word with a glob or bracket
//     expression whose base-name pattern matches "xcli" (./[x]cli, bin/xc*,
//     ./x*) is treated as xcli, and asks for any command that is not
//     read-only. A command word with a run-time expansion whose literal
//     pieces (three characters or more) still fit "xcli" (x${z}cli, xcl$I,
//     ${X}cli) may be xcli: ask when it passes --yes or an expansion.
//  3. An xcli command asks (naming the effect) when any argument, before or
//     after "--" (pflag takes "--" as the value of a flag that wants one),
//     is --yes or --yes=V with V not false as pflag parses booleans; when it
//     has --output FILE (not -); and for auth setup, login, bearer and
//     logout and spec update, which change local data without --yes. --help
//     wins only when nothing could undo it. Never asked about: preview, and
//     the ReadOnlyCommands (read, search, auth status, ...), whatever their
//     arguments, as long as nothing before the command word is an expansion.
//  4. Cannot be ruled out, ask: an xcli command with an argument from an
//     unquoted or double-quoted expansion, a brace expansion, or a glob that
//     could match a flag; an xcli command that gets more arguments at run
//     time (xargs, find -exec, parallel); and, when the line mentions xcli,
//     a command named by an expansion, a script read by a shell from stdin
//     (a pipe or here-document), source and ., tmux, screen, at, an awk
//     program that runs commands, interpreter one-liners or code on stdin
//     (python, node, perl, ruby, php, osascript, ...), runners given text
//     built at run time, and a line the lexer cannot parse. Runners given
//     static text are classified like the line itself: sh -c 'TEXT', eval
//     TEXT, env -S TEXT, su/runuser/script/flock -c TEXT, ssh HOST TEXT,
//     watch TEXT, parallel TEMPLATE (arguments added), alias NAME=TEXT, and
//     the argv of xargs, find -exec, flock and watch -x. Interpreter
//     one-liners ask only when the code can run a command (system,
//     subprocess, popen, exec, spawn, backticks except in Python, os.,
//     eval, getattr, ...; execTokens, with pty, eval and compile as whole
//     words) and mentions xcli. Interpreter code read from a here-document
//     is classified the same way when that here-document is the command's
//     only standard input (no pipe into it, no other <, <<<, <& or second
//     <<, not on another fd) and its text is fixed (a quoted delimiter, or
//     an unquoted one with no $ or ` in the body): silent when the code
//     cannot run a command (execTokens; for a body also loading code:
//     import, require, use, ..., where a Python import of only allowlisted
//     standard-library modules, pythonSafeModules, does not count), else
//     an ask when xcli may be named, in the body or anywhere on the line
//     except the arguments of cd, pushd and git -C and "xcli" inside a
//     directory component followed by more path (/code/xcli/internal/x.go;
//     /code/xcli/xcli and ./xcli still name it). Code that may not read as
//     it looks asks: a Python coding declaration on line 1 or 2 other
//     than utf-8, a non-ASCII character outside harmlessRunes (it may
//     NFKC-fold to an ASCII identifier), JavaScript \u escapes. Any other
//     code on stdin (a pipe, a file, a here-string, an expanding
//     here-document) asks. Which options give code or take a value is per
//     interpreter (interpCodeFlags, interpValued: python -W ignore -, ruby
//     -rjson -). Any other command not in QuietCommands may run its
//     arguments (caffeinate, arch, docker exec, op run --, npx, uv run,
//     ...): a shell among them with -c TEXT has TEXT classified, the first
//     interpreter among them gets the interpreter rules (code on stdin only
//     when the command has a stdin source, so brew install python is not
//     code), any argument that mentions xcli and contains whitespace is
//     classified as a command line, and an argument that is xcli followed
//     by a write asks. Quiet commands have
//     only their program-valued options classified (git -c/--exec, git
//     bisect run, git submodule foreach, man -P, bat --pager, rg --pre,
//     sort --compress-program). Programs set through environment variables
//     (PAGER, GIT_SSH_COMMAND, ...) or config files are not followed.
//  5. Everything else: no opinion. A line that does not mention xcli (any
//     case, after decoding quotes and escapes) and has no command name that
//     may be xcli never gets one.
package guard

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Decision is what Classify concluded: Ask with a one-sentence Reason, or
// no opinion (the zero value).
type Decision struct {
	Ask    bool
	Reason string
}

// GlobalValueFlags are xcli's global flags that take a separate value
// (--auth oauth1). A cmd test keeps this equal to the root command's.
var GlobalValueFlags = []string{"auth"}

const maxDepth = 64

var errSyntax = errors.New("guard: cannot parse")

const reasonParse = "This command line mentions xcli and could not be parsed, so an xcli write cannot be ruled out; check it before approving."

type kind int

const (
	kindWrite kind = iota + 1
	kindUncertain
)

type finding struct {
	kind   kind
	reason string
}

type classifier struct {
	findings []finding
	depth    int
	mentions bool // a decoded word contains "xcli", or a command name may spell it
	tail     int  // >0 while classifying a template that gets arguments at run time

	// For code fed to an interpreter in a here-document (resolveBodies).
	root   *lexer      // the lexer of the whole line
	names  bool        // a decoded word may name xcli (namesXcli), not counting directory arguments
	excl   [][2]int    // spans of the line's directory arguments (cd, pushd, git -C)
	bodies []bodyCheck // here-documents fed to interpreters, checked once the line is read
	io     *cmdIO      // standard input of the simple command being classified
}

// bodyCheck is an interpreter reading its code from a here-document.
type bodyCheck struct {
	canon string
	body  *hereBody
}

func (c *classifier) add(f finding) {
	if f.kind != 0 {
		c.findings = append(c.findings, f)
	}
}

// Classify decides whether the shell command line may run an xcli command
// that sends with approval or changes local data. It never panics.
func Classify(command string) (d Decision) {
	defer func() {
		if recover() != nil {
			d = Decision{}
			if mentionsXcli(command) {
				d = Decision{Ask: true, Reason: reasonParse}
			}
		}
	}()
	c := &classifier{}
	err := c.run(command)
	c.resolveBodies(command, false)
	if !c.mentions && !mentionsXcli(command) {
		return Decision{}
	}
	for _, f := range c.findings {
		if f.kind == kindWrite {
			return Decision{Ask: true, Reason: f.reason}
		}
	}
	if len(c.findings) > 0 {
		return Decision{Ask: true, Reason: c.findings[0].reason}
	}
	if err != nil {
		return Decision{Ask: true, Reason: reasonParse}
	}
	return Decision{}
}

// quoteChars are removed before looking for the text "xcli", so quoting
// inside the name (x""cli, x'c'li, xc\li) does not hide it. Line
// continuations (backslash-newline) are removed before them.
var quoteChars = strings.NewReplacer(`"`, "", `'`, "", `\`, "", "$", "")

func mentionsXcli(s string) bool {
	return strings.Contains(strings.ToLower(quoteChars.Replace(strings.ReplaceAll(s, "\\\n", ""))), "xcli")
}

// namesXcli is mentionsXcli without the mentions that cannot name the
// command: "xcli" inside a directory component, that is followed by "/"
// and more path (/code/xcli/internal/x.go, plugins-xcli/README.md). A path
// that ends in xcli (/code/xcli/xcli, ./xcli, bin/xcli, /code/xcli/) and
// the bare word still count. Line continuations and quote characters are
// removed first, as for mentionsXcli.
func namesXcli(s string) bool {
	s = strings.ToLower(quoteChars.Replace(strings.ReplaceAll(s, "\\\n", "")))
	for i := 0; ; {
		k := strings.Index(s[i:], "xcli")
		if k < 0 {
			return false
		}
		pos := i + k
		if !inDirComponent(s, pos+len("xcli")) {
			return true
		}
		i = pos + 1
	}
}

// inDirComponent: the path component that continues at s[j] is followed by
// "/" and then more path.
func inDirComponent(s string, j int) bool {
	for j < len(s) && s[j] != '/' && !pathDelim(s[j]) {
		j++
	}
	if j >= len(s) || s[j] != '/' {
		return false
	}
	for j < len(s) && s[j] == '/' {
		j++
	}
	return j < len(s) && !pathDelim(s[j])
}

func pathDelim(ch byte) bool {
	return ch <= ' ' || strings.IndexByte(";&|()<>,[]{}=:`!*?#~+", ch) >= 0
}

// run classifies a command line (also a nested one: a -c string, a remote
// ssh command) with the same classifier.
func (c *classifier) run(src string) error {
	c.depth++
	defer func() { c.depth-- }()
	if c.depth > maxDepth {
		return errSyntax
	}
	l := &lexer{s: src, c: c}
	if c.root == nil {
		c.root = l
	}
	return (&parser{l: l}).list(false)
}

// opaqueCode: the interpreter may read the text as something else than it
// looks, so exec tokens and names could be hidden in it: Python decodes a
// source coding declaration (utf-7 can spell any ASCII) and NFKC-folds
// non-ASCII identifiers (os.system in fullwidth letters); JavaScript
// decodes \u escapes in identifiers.
func opaqueCode(canon, text string) bool {
	switch canon {
	case "python", "pypy":
		if m := pyCodingRe.FindStringSubmatch(text); m != nil {
			switch strings.ToLower(m[1]) {
			case "utf-8", "utf8", "utf_8":
			default:
				return true
			}
		}
		for _, r := range text {
			if r >= 0x80 && !harmlessRune(r) {
				return true
			}
		}
	case "node", "nodejs", "deno", "bun":
		return strings.Contains(strings.ToLower(text), `\u`)
	}
	return false
}

// pyCodingRe is a PEP 263 coding declaration on line 1 or 2 (what Python
// reads; "encoding=" elsewhere is not one), unless it names utf-8, which
// is what the text already is.
var pyCodingRe = regexp.MustCompile(`\A(?:[^\n]*\n)?[ \t\f]*#[^\n]*?coding[:=][ \t]*([-\w.]*)`)

// harmlessRunes are non-ASCII ranges none of whose characters NFKC-fold to
// an ASCII letter, digit or underscore, so they cannot spell a hidden
// Python identifier: Latin-1 symbols and letters (not ª º ¹ ² ³ ¼ ½ ¾),
// general punctuation (dashes, quotes, ellipsis), currency signs (not ₨),
// arrows, mathematical operators, technical symbols, box drawing, block
// elements, geometric shapes, miscellaneous symbols, dingbats (not the
// circled digits), Hebrew letters and points, the emoji blocks, the
// emoji variation selector and the keycap mark. Anything else may fold
// (fullwidth forms, mathematical letters, superscripts, ligatures, ...).
var harmlessRunes = [][2]rune{
	{0x00A0, 0x00A9}, {0x00AB, 0x00B1}, {0x00B4, 0x00B8}, {0x00BB, 0x00BB}, {0x00BF, 0x00FF},
	{0x0590, 0x05FF},
	{0x2000, 0x206F},
	{0x20A0, 0x20A7}, {0x20A9, 0x20CF}, {0x20E3, 0x20E3},
	{0x2190, 0x21FF}, {0x2200, 0x22FF}, {0x2300, 0x23FF},
	{0x2500, 0x25FF}, {0x2600, 0x26FF}, {0x2700, 0x2775}, {0x2794, 0x27BF},
	{0x27F0, 0x27FF}, {0x2900, 0x297F}, {0x2B00, 0x2BFF},
	{0xFE0F, 0xFE0F},
	{0x1F300, 0x1F64F}, {0x1F680, 0x1F6FF}, {0x1F900, 0x1F9FF}, {0x1FA70, 0x1FAFF},
}

func harmlessRune(r rune) bool {
	for _, rg := range harmlessRunes {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

// resolveBodies classifies the code of each interpreter that reads a
// here-document (collected while parsing, because a body follows the line
// that uses it). src is the line the spans in c.excl refer to; assume
// treats the line as naming xcli (for a line nested in an argument).
//
// The body's text must be fixed (knownText), else ask. Code that cannot run
// a command (codeCanRun) is silent. Code that can asks when xcli may be
// named: in the body, or anywhere else on the line except the arguments of
// cd, pushd and git -C and directory components (namesXcli).
func (c *classifier) resolveBodies(src string, assume bool) {
	if len(c.bodies) == 0 {
		return
	}
	named := assume || c.names
	if !named {
		masked := []byte(src)
		for _, sp := range c.excl {
			for k := sp[0]; k < sp[1] && k < len(masked); k++ {
				masked[k] = ' '
			}
		}
		named = namesXcli(string(masked))
	}
	for _, b := range c.bodies {
		text, ok := b.body.knownText()
		switch {
		case !ok || opaqueCode(b.canon, text):
			c.add(runner("feeds code to " + b.canon + " on stdin"))
		case codeCanRun(b.canon, text, true) && (named || namesXcli(text)):
			c.add(runner("feeds code that can run commands to " + b.canon + " on stdin"))
		}
	}
	c.bodies = nil
}

// ---- words and tokens ----

type word struct {
	text     string // after quote removal; expansions keep their source form
	pattern  string // glob pattern form: quoted glob characters escaped
	quoted   bool   // some part was quoted
	expanded bool   // contains a parameter, command or arithmetic expansion
	glob     bool   // contains an unquoted * ? or [
	brace    bool   // looks like an unquoted brace expansion {a,b} / {1..3}
	assign   bool   // NAME=value with an unquoted name
	shape    string // text with each expansion and glob character as \x00
	names    bool   // the text may name xcli (namesXcli)
}

type wordBuilder struct {
	text, pat, shape  strings.Builder
	quoted, expanded  bool
	glob, brace       bool
	braceOpen, impure bool
	eqPos             int
	sawEq, lastWasDot bool
}

func (b *wordBuilder) unquoted(ch byte) {
	switch ch {
	case '*', '?', '[':
		b.glob = true
	case '{':
		b.braceOpen = true
	case ',':
		if b.braceOpen {
			b.brace = true
		}
	case '.':
		if b.braceOpen && b.lastWasDot {
			b.brace = true
		}
	case '=':
		if !b.sawEq && !b.impure {
			b.sawEq = true
			b.eqPos = b.text.Len()
		}
	}
	b.lastWasDot = ch == '.'
	b.pat.WriteByte(ch)
	b.text.WriteByte(ch)
	if ch == '*' || ch == '?' || ch == '[' {
		b.shape.WriteByte(0)
	} else {
		b.shape.WriteByte(ch)
	}
}

func (b *wordBuilder) quotedChar(ch byte) {
	b.quoted = true
	b.impure = true
	b.lastWasDot = false
	if strings.IndexByte(`*?[\`, ch) >= 0 {
		b.pat.WriteByte('\\')
	}
	b.pat.WriteByte(ch)
	b.text.WriteByte(ch)
	b.shape.WriteByte(ch)
}

// procsub: a process substitution expands to a path such as /dev/fd/63,
// so the name it starts can only end in what follows it.
func (b *wordBuilder) procsub() {
	str := b.shape.String()
	b.shape.Reset()
	b.shape.WriteString(str[:len(str)-1])
	b.shape.WriteString("/dev/fd/63")
}

func (b *wordBuilder) expansion(src string) {
	b.expanded = true
	b.impure = true
	b.lastWasDot = false
	b.text.WriteString(src)
	b.pat.WriteString("*")
	b.shape.WriteByte(0)
}

var assignNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^\]]*\])?\+?$`)

func (b *wordBuilder) word() word {
	text := b.text.String()
	w := word{text: text, pattern: b.pat.String(), quoted: b.quoted, expanded: b.expanded, glob: b.glob, brace: b.brace, shape: b.shape.String()}
	if b.sawEq && b.eqPos > 0 && assignNameRe.MatchString(text[:b.eqPos]) {
		w.assign = true
	}
	return w
}

type tokKind int

const (
	tEOF tokKind = iota
	tWord
	tOp
)

type token struct {
	kind       tokKind
	op         string
	fd         string // the file descriptor digits before a redirection operator (2>, 0<<)
	w          word
	start, end int // a word's byte span in its lexer's input
}

type heredoc struct {
	delim          string
	strip, literal bool
	body           *hereBody
}

// hereBody is a here-document's body, filled in when the lexer reaches it.
type hereBody struct {
	text          string
	done, literal bool
}

// knownText returns the text the command reads from the here-document,
// when it is fixed: a quoted delimiter, or an unquoted one whose body has
// no $ or ` (so no expansion) once \$, \`, \\ and \newline are decoded.
func (h *hereBody) knownText() (string, bool) {
	if h == nil || !h.done {
		return "", false
	}
	if h.literal {
		return h.text, true
	}
	var b strings.Builder
	s := h.text
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; ch {
		case '$', '`':
			return "", false
		case '\\':
			if i+1 < len(s) {
				switch nx := s[i+1]; nx {
				case '$', '`', '\\':
					b.WriteByte(nx)
					i++
					continue
				case '\n':
					i++
					continue
				}
			}
			b.WriteByte(ch)
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), true
}

// cmdIO is what the parser saw of one simple command's standard input.
type cmdIO struct {
	piped   bool      // the command reads a pipe (| or |& before it)
	sources int       // redirections of fd 0
	here    *hereBody // the here-document among them, if any
}

// heredoc returns the here-document that is the command's only standard
// input, or nil. A pipe plus a redirection counts as two inputs: zsh (with
// MULTIOS, its default) reads both, one after the other.
func (io *cmdIO) heredoc() *hereBody {
	if io == nil || io.piped || io.sources != 1 {
		return nil
	}
	return io.here
}

// ---- lexer ----

type lexer struct {
	s       string
	i       int
	c       *classifier
	pending []heredoc
}

var operators = []string{";;&", ";;", ";&", "&&", "&>>", "&>", "||", "|&", "<<<", "<<-", "<<", "<&", "<>", ">>", ">&", ">|", ";", "&", "|", "(", ")", "<", ">"}

func isDigit(ch byte) bool     { return ch >= '0' && ch <= '9' }
func isNameStart(ch byte) bool { return ch == '_' || (ch|0x20 >= 'a' && ch|0x20 <= 'z') }
func isNameChar(ch byte) bool  { return isNameStart(ch) || isDigit(ch) }
func isBlank(ch byte) bool     { return ch == ' ' || ch == '\t' || ch == '\r' }
func isOpChar(ch byte) bool    { return strings.IndexByte(";&|()<>", ch) >= 0 }

func (l *lexer) next() (token, error) {
	for {
		for l.i < len(l.s) {
			if isBlank(l.s[l.i]) {
				l.i++
				continue
			}
			if l.s[l.i] == '\\' && l.i+1 < len(l.s) && l.s[l.i+1] == '\n' {
				l.i += 2
				continue
			}
			break
		}
		if l.i >= len(l.s) {
			return token{kind: tEOF}, nil
		}
		ch := l.s[l.i]
		switch {
		case ch == '#':
			for l.i < len(l.s) && l.s[l.i] != '\n' {
				l.i++
			}
			continue
		case ch == '\n':
			l.i++
			if err := l.readHeredocs(); err != nil {
				return token{}, err
			}
			return token{kind: tOp, op: "\n"}, nil
		case isDigit(ch):
			j := l.i
			for j < len(l.s) && isDigit(l.s[j]) {
				j++
			}
			if j < len(l.s) && (l.s[j] == '<' || l.s[j] == '>') && !(j+1 < len(l.s) && l.s[j+1] == '(') {
				fd := l.s[l.i:j]
				l.i = j
				t := l.operator()
				t.fd = fd
				return t, nil
			}
		case (ch == '<' || ch == '>') && l.i+1 < len(l.s) && l.s[l.i+1] == '(':
			return l.word()
		case isOpChar(ch):
			return l.operator(), nil
		}
		return l.word()
	}
}

func (l *lexer) operator() token {
	for _, op := range operators {
		if strings.HasPrefix(l.s[l.i:], op) {
			l.i += len(op)
			return token{kind: tOp, op: op}
		}
	}
	l.i++
	return token{kind: tOp, op: l.s[l.i-1 : l.i]}
}

func (l *lexer) word() (token, error) {
	b := &wordBuilder{}
	start := l.i
	for l.i < len(l.s) {
		ch := l.s[l.i]
		if l.i == start && (ch == '<' || ch == '>') && l.i+1 < len(l.s) && l.s[l.i+1] == '(' {
			l.i += 2
			b.expansion("<(…)")
			b.procsub()
			if err := l.nested(); err != nil {
				return token{}, err
			}
			continue
		}
		if isBlank(ch) || ch == '\n' || isOpChar(ch) {
			break
		}
		var err error
		switch ch {
		case '\\':
			switch {
			case l.i+1 >= len(l.s):
				b.unquoted('\\')
				l.i++
			case l.s[l.i+1] == '\n':
				l.i += 2
			default:
				b.quotedChar(l.s[l.i+1])
				l.i += 2
			}
		case '\'':
			end := strings.IndexByte(l.s[l.i+1:], '\'')
			if end < 0 {
				return token{}, errSyntax
			}
			b.quoted = true
			for k := l.i + 1; k < l.i+1+end; k++ {
				b.quotedChar(l.s[k])
			}
			l.i += end + 2
		case '"':
			l.i++
			b.quoted = true
			b.impure = true
			err = l.double(b, '"')
		case '$':
			err = l.dollar(b, false)
		case '`':
			err = l.backtick(b)
		default:
			b.unquoted(ch)
			l.i++
		}
		if err != nil {
			return token{}, err
		}
	}
	w := b.word()
	if strings.Contains(strings.ToLower(w.text), "xcli") {
		l.c.mentions = true
	}
	w.names = namesXcli(w.text)
	return token{kind: tWord, w: w, start: start, end: l.i}, nil
}

// double reads the inside of "..." (term '"') or an unquoted here-document
// body (term 0, to the end of the input).
func (l *lexer) double(b *wordBuilder, term byte) error {
	for {
		if l.i >= len(l.s) {
			if term == 0 {
				return nil
			}
			return errSyntax
		}
		ch := l.s[l.i]
		if term != 0 && ch == term {
			l.i++
			return nil
		}
		var err error
		switch ch {
		case '\\':
			if l.i+1 < len(l.s) {
				nx := l.s[l.i+1]
				if nx == '\n' {
					l.i += 2
					continue
				}
				if nx == '$' || nx == '`' || nx == '\\' || (nx == '"' && term == '"') {
					b.quotedChar(nx)
					l.i += 2
					continue
				}
			}
			b.quotedChar('\\')
			l.i++
		case '$':
			err = l.dollar(b, true)
		case '`':
			err = l.backtick(b)
		default:
			b.quotedChar(ch)
			l.i++
		}
		if err != nil {
			return err
		}
	}
}

func (l *lexer) dollar(b *wordBuilder, inDouble bool) error {
	i := l.i
	lit := func() {
		if inDouble {
			b.quotedChar('$')
		} else {
			b.unquoted('$')
		}
		l.i++
	}
	if i+1 >= len(l.s) {
		lit()
		return nil
	}
	nx := l.s[i+1]
	switch {
	case nx == '\'' && !inDouble:
		l.i += 2
		return l.ansiC(b)
	case nx == '"' && !inDouble:
		l.i += 2
		b.quoted = true
		b.impure = true
		return l.double(b, '"')
	case nx == '(' && i+2 < len(l.s) && l.s[i+2] == '(':
		l.i += 3
		b.expansion("$((…))")
		return l.arith()
	case nx == '(':
		l.i += 2
		b.expansion("$(…)")
		return l.nested()
	case nx == '{':
		l.i += 2
		b.expansion("${…}")
		return l.braceParam()
	case isNameStart(nx):
		j := i + 1
		for j < len(l.s) && isNameChar(l.s[j]) {
			j++
		}
		b.expansion(l.s[i:j])
		l.i = j
	case isDigit(nx) || strings.IndexByte("@*#?-$!", nx) >= 0:
		b.expansion(l.s[i : i+2])
		l.i += 2
	default:
		lit()
	}
	return nil
}

// nested parses a command list up to the matching ")" on this lexer. A
// here-document started inside it whose body is not inside it is read by
// bash from the following lines, while zsh gives it an empty body and runs
// those lines as commands: the shells disagree, so it does not parse.
func (l *lexer) nested() error {
	l.c.depth++
	defer func() { l.c.depth-- }()
	if l.c.depth > maxDepth {
		return errSyntax
	}
	n := len(l.pending)
	if err := (&parser{l: l}).list(true); err != nil {
		return err
	}
	if len(l.pending) > n {
		return errSyntax
	}
	return nil
}

func (l *lexer) arith() error {
	depth := 0
	for l.i < len(l.s) {
		var err error
		switch ch := l.s[l.i]; ch {
		case '(':
			depth++
			l.i++
		case ')':
			if depth == 0 {
				if l.i+1 < len(l.s) && l.s[l.i+1] == ')' {
					l.i += 2
					return nil
				}
				return errSyntax
			}
			depth--
			l.i++
		case '$':
			err = l.dollar(&wordBuilder{}, true)
		case '`':
			err = l.backtick(&wordBuilder{})
		case '"':
			l.i++
			err = l.double(&wordBuilder{}, '"')
		case '\\':
			l.i += 2
		default:
			l.i++
		}
		if err != nil {
			return err
		}
	}
	return errSyntax
}

func (l *lexer) braceParam() error {
	depth := 1
	for l.i < len(l.s) {
		var err error
		switch ch := l.s[l.i]; ch {
		case '\\':
			l.i += 2
		case '\'':
			end := strings.IndexByte(l.s[l.i+1:], '\'')
			if end < 0 {
				return errSyntax
			}
			l.i += end + 2
		case '"':
			l.i++
			err = l.double(&wordBuilder{}, '"')
		case '$':
			err = l.dollar(&wordBuilder{}, true)
		case '`':
			err = l.backtick(&wordBuilder{})
		case '{':
			depth++
			l.i++
		case '}':
			depth--
			l.i++
			if depth == 0 {
				return nil
			}
		default:
			l.i++
		}
		if err != nil {
			return err
		}
	}
	return errSyntax
}

func (l *lexer) backtick(b *wordBuilder) error {
	l.i++
	var sb strings.Builder
	for l.i < len(l.s) {
		ch := l.s[l.i]
		if ch == '\\' && l.i+1 < len(l.s) {
			if nx := l.s[l.i+1]; nx == '`' || nx == '\\' || nx == '$' {
				sb.WriteByte(nx)
				l.i += 2
				continue
			}
		}
		if ch == '`' {
			l.i++
			b.expansion("`…`")
			return l.c.run(sb.String())
		}
		sb.WriteByte(ch)
		l.i++
	}
	return errSyntax
}

func (l *lexer) ansiC(b *wordBuilder) error {
	b.quoted = true
	b.impure = true
	for l.i < len(l.s) {
		ch := l.s[l.i]
		if ch == '\'' {
			l.i++
			return nil
		}
		if ch != '\\' || l.i+1 >= len(l.s) {
			b.quotedChar(ch)
			l.i++
			continue
		}
		nx := l.s[l.i+1]
		l.i += 2
		simple := map[byte]byte{'a': 7, 'b': 8, 'e': 27, 'E': 27, 'f': 12, 'n': 10, 'r': 13, 't': 9, 'v': 11, '\\': '\\', '\'': '\'', '"': '"', '?': '?'}
		if v, ok := simple[nx]; ok {
			b.quotedChar(v)
			continue
		}
		switch {
		case nx == 'x' || nx == 'u' || nx == 'U':
			max := map[byte]int{'x': 2, 'u': 4, 'U': 8}[nx]
			j := l.i
			for j < len(l.s) && j-l.i < max && strings.IndexByte("0123456789abcdefABCDEF", l.s[j]) >= 0 {
				j++
			}
			if j == l.i {
				b.quotedChar('\\')
				b.quotedChar(nx)
				continue
			}
			v, _ := strconv.ParseUint(l.s[l.i:j], 16, 32)
			l.i = j
			if nx == 'x' {
				b.quotedChar(byte(v))
			} else {
				for _, bb := range []byte(string(rune(v))) {
					b.quotedChar(bb)
				}
			}
		case nx >= '0' && nx <= '7':
			v := int(nx - '0')
			for k := 0; k < 2 && l.i < len(l.s) && l.s[l.i] >= '0' && l.s[l.i] <= '7'; k++ {
				v = v*8 + int(l.s[l.i]-'0')
				l.i++
			}
			b.quotedChar(byte(v))
		case nx == 'c' && l.i < len(l.s):
			b.quotedChar(l.s[l.i] & 0x1f)
			l.i++
		default:
			b.quotedChar('\\')
			b.quotedChar(nx)
		}
	}
	return errSyntax
}

// heredocLine returns the next line of the input (without its newline)
// and moves past it.
func (l *lexer) heredocLine() string {
	end := strings.IndexByte(l.s[l.i:], '\n')
	if end < 0 {
		line := l.s[l.i:]
		l.i = len(l.s)
		return line
	}
	line := l.s[l.i : l.i+end]
	l.i += end + 1
	return line
}

func oddTrailingBackslashes(s string) bool {
	n := 0
	for n < len(s) && s[len(s)-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

func (l *lexer) readHeredocs() error {
	pend := l.pending
	l.pending = nil
	for _, h := range pend {
		var body strings.Builder
		for l.i < len(l.s) {
			line := l.heredocLine()
			// As bash and zsh do: in an unquoted body a backslash-newline
			// joins the next line before the delimiter is compared, and a
			// carriage return is part of the line ("EOF\r" is not "EOF").
			for !h.literal && oddTrailingBackslashes(line) && l.i < len(l.s) {
				line = line[:len(line)-1] + l.heredocLine()
			}
			cmp := line
			if h.strip {
				cmp = strings.TrimLeft(cmp, "\t")
			}
			if cmp == h.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		if h.body != nil {
			h.body.text = body.String()
			h.body.done = true
		}
		if h.literal {
			continue
		}
		l.c.depth++
		if l.c.depth > maxDepth {
			l.c.depth--
			return errSyntax
		}
		sub := &lexer{s: body.String(), c: l.c}
		err := sub.double(&wordBuilder{}, 0)
		l.c.depth--
		if err != nil {
			return err
		}
	}
	return nil
}

// ---- parser: splits the token stream into simple commands ----

type caseState int

const (
	caseSubject caseState = iota
	casePattern
	caseBody
)

type parser struct{ l *lexer }

func isRedirect(op string) bool {
	switch op {
	case "<", ">", ">>", "<<", "<<-", "<<<", "<&", ">&", "<>", ">|", "&>", "&>>":
		return true
	}
	return false
}

func isKeyword(w word, kw string) bool { return !w.quoted && !w.expanded && w.text == kw }

// stdinRedirect: a redirection that sets the command's standard input (no
// fd number or 0 before <, <<, <<-, <<<, <&, <>, and any redirection of 0).
func stdinRedirect(op, fd string) bool {
	if fd == "0" {
		return true
	}
	if fd != "" {
		return false
	}
	switch op {
	case "<", "<<", "<<-", "<<<", "<&", "<>":
		return true
	}
	return false
}

// dirArg: the next word of the command in args is a directory argument
// (of cd or pushd, or the value of git -C), which cannot name a command.
func dirArg(args []word) bool {
	if len(args) == 0 {
		return false
	}
	switch base(args[0].text) {
	case "cd", "pushd":
		return true
	case "git":
		return args[len(args)-1].text == "-C"
	}
	return false
}

func (p *parser) list(inSub bool) error {
	var args []word
	var cases []caseState
	redir, redirFD := "", ""
	paren := 0
	forSkip, nameSkip := false, false
	var io cmdIO
	piped := false
	flush := func() {
		if len(args) > 0 {
			io.piped = piped
			p.l.c.io = &io
			p.l.c.simple(args, false)
			p.l.c.io = nil
			piped = false
		}
		args = nil
		io = cmdIO{}
	}
	for {
		t, err := p.l.next()
		if err != nil {
			flush()
			return err
		}
		inCase := len(cases) > 0
		var top caseState
		if inCase {
			top = cases[len(cases)-1]
		}
		switch t.kind {
		case tEOF:
			flush()
			if inSub {
				return errSyntax
			}
			return nil
		case tOp:
			redir, redirFD = "", ""
			if isRedirect(t.op) {
				redir, redirFD = t.op, t.fd
				if stdinRedirect(t.op, t.fd) {
					io.sources++
				}
				continue
			}
			if inCase && top != caseBody {
				if t.op == ")" && top == casePattern {
					cases[len(cases)-1] = caseBody
				}
				continue
			}
			switch t.op {
			case "(":
				flush()
				paren++
			case ")":
				flush()
				if paren > 0 {
					paren--
					continue
				}
				if inSub {
					return nil
				}
				return errSyntax
			case ";;", ";&", ";;&":
				flush()
				if inCase {
					cases[len(cases)-1] = casePattern
				}
			default:
				flush()
				forSkip = false
				// A newline may follow | before the next command.
				if t.op == "|" || t.op == "|&" {
					piped = true
				} else if t.op != "\n" {
					piped = false
				}
			}
		case tWord:
			w := t.w
			// A word that may name xcli counts for here-document code
			// (resolveBodies) unless it is a directory argument.
			if redir == "" && dirArg(args) {
				if p.l == p.l.c.root {
					p.l.c.excl = append(p.l.c.excl, [2]int{t.start, t.end})
				}
			} else if w.names {
				p.l.c.names = true
			}
			if redir != "" {
				if redir == "<<" || redir == "<<-" {
					hb := &hereBody{literal: w.quoted}
					p.l.pending = append(p.l.pending, heredoc{delim: w.text, strip: redir == "<<-", literal: w.quoted, body: hb})
					if stdinRedirect(redir, redirFD) {
						io.here = hb
					}
				}
				redir, redirFD = "", ""
				continue
			}
			if inCase && top == caseSubject {
				if isKeyword(w, "in") {
					cases[len(cases)-1] = casePattern
				}
				continue
			}
			if inCase && top == casePattern {
				if isKeyword(w, "esac") {
					cases = cases[:len(cases)-1]
				}
				continue
			}
			if forSkip {
				if isKeyword(w, "do") {
					forSkip = false
				}
				continue
			}
			if nameSkip {
				nameSkip = false
				continue
			}
			if len(args) == 0 && !w.quoted && !w.expanded {
				switch w.text {
				case "if", "then", "else", "elif", "fi", "do", "done", "while", "until", "!", "{", "}", "coproc":
					continue
				case "case":
					cases = append(cases, caseSubject)
					continue
				case "esac":
					if inCase {
						cases = cases[:len(cases)-1]
					}
					continue
				case "for", "select":
					forSkip = true
					continue
				case "function":
					nameSkip = true
					continue
				}
			}
			if len(args) == 0 && w.assign {
				continue
			}
			args = append(args, w)
		}
	}
}

// ---- classification of one simple command ----

func base(s string) string {
	s = strings.TrimRight(s, "/")
	if s == "" {
		return ""
	}
	return path.Base(s)
}

func isXcli(w word) bool { return strings.EqualFold(base(w.text), "xcli") }

// mayBeXcli reports whether a command name built at run time (expansions
// or glob characters between literal pieces) could still be xcli: its
// literal pieces, at least three characters in all, fit into "xcli" in
// order (x${z}cli, xcl$I, ${X}cli).
// A name that is nothing but an expansion ($CMD) does not count.
func mayBeXcli(w word) bool {
	if !w.expanded {
		return false
	}
	s := strings.ToLower(w.shape)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	pieces := strings.Split(s, "\x00")
	if len(pieces) < 2 || len(strings.Join(pieces, "")) < 3 {
		return false
	}
	const target = "xcli"
	first, last := pieces[0], pieces[len(pieces)-1]
	if !strings.HasPrefix(target, first) {
		return false
	}
	pos := len(first)
	for _, p := range pieces[1 : len(pieces)-1] {
		i := strings.Index(target[pos:], p)
		if i < 0 {
			return false
		}
		pos += i + len(p)
	}
	return strings.HasSuffix(target, last) && len(target)-len(last) >= pos
}

// globMayBeXcli reports whether a command name with glob characters (and
// no expansion) could match xcli: the pattern of its base name is matched
// against "xcli", ignoring case (./[x]cli, bin/xc*, ./x*i, ./x*).
func globMayBeXcli(w word) bool {
	if !w.glob || w.expanded {
		return false
	}
	pat := w.pattern
	if i := strings.LastIndexByte(pat, '/'); i >= 0 {
		pat = pat[i+1:]
	}
	ok, err := path.Match(strings.ToLower(pat), "xcli")
	return ok && err == nil
}

// wrappers maps a transparent wrapper to its flags that take a value.
var wrappers = map[string]map[string]bool{
	"command": {}, "builtin": {}, "nohup": {}, "noglob": {}, "time": {}, "busybox": {}, "toybox": {},
	"exec":    {"-a": true},
	"env":     {"-u": true, "-C": true, "-P": true},
	"nice":    {"-n": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true},
	"timeout": {"-s": true, "-k": true},
	"sudo":    {"-u": true, "-g": true, "-C": true, "-D": true, "-h": true, "-p": true, "-r": true, "-t": true, "-T": true, "-U": true, "-R": true},
}

func validAssign(t string) bool {
	i := strings.IndexByte(t, '=')
	return i > 0 && assignNameRe.MatchString(t[:i])
}

func texts(ws []word) string {
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = w.text
	}
	return strings.Join(parts, " ")
}

func anyExpanded(ws []word) bool {
	for _, w := range ws {
		if w.expanded || w.brace || w.glob {
			return true
		}
	}
	return false
}

// nested classifies text another program runs as a shell command line (a
// -c string, a remote ssh command). Text that is not static asks.
func (c *classifier) nested(ws []word, what string) {
	if len(ws) == 0 {
		return
	}
	if anyExpanded(ws) {
		c.add(runner(what + " with text built at run time"))
		return
	}
	if err := c.run(texts(ws)); err != nil {
		c.add(runner(what + " with text that could not be parsed"))
	}
}

// unwrap returns the index of the command word after any wrappers, or -1
// when there is none (or the wrapper only looks a command up, or runs a
// string, which unwrap classifies itself).
func (c *classifier) unwrap(args []word) int {
	i := 0
	for i < len(args) {
		if args[i].expanded {
			return i
		}
		name := strings.ToLower(base(args[i].text))
		vf, ok := wrappers[name]
		if !ok {
			return i
		}
		i++
		for i < len(args) {
			a := args[i]
			t := a.text
			if a.expanded {
				return i
			}
			if t == "--" {
				i++
				break
			}
			if name == "env" && validAssign(t) {
				i++
				continue
			}
			if len(t) < 2 || t[0] != '-' {
				break
			}
			if name == "command" && strings.ContainsAny(t[1:], "vV") {
				return -1
			}
			if name == "env" && (strings.HasPrefix(t, "--split-string") || (!strings.HasPrefix(t, "--") && strings.ContainsRune(t, 'S'))) {
				// env -S STRING ARGS...: STRING is split like a command line.
				j := i + 1
				var parts []word
				if k := strings.IndexByte(t, '='); k >= 0 {
					parts = append(parts, word{text: t[k+1:]})
				} else if !strings.HasSuffix(t, "S") {
					parts = append(parts, word{text: t[strings.IndexByte(t, 'S')+1:]})
				} else if j < len(args) {
					parts = append(parts, args[j])
					j++
				}
				c.nested(append(parts, args[j:]...), "runs a command with env -S")
				return -1
			}
			if vf[t] {
				i += 2
			} else {
				i++
			}
		}
		if name == "timeout" && i < len(args) {
			i++ // the duration
		}
	}
	return -1
}

// simple classifies one simple command. tailUnknown: more arguments are
// appended at run time (the command of xargs, find -exec, parallel).
func (c *classifier) simple(args []word, tailUnknown bool) {
	// The parser's view of standard input belongs to this command only, not
	// to a command it runs with other input (xargs, find -exec, ...).
	io := c.io
	c.io = nil
	i := c.unwrap(args)
	if i < 0 || i >= len(args) {
		return
	}
	cmd, rest := args[i], args[i+1:]
	tailUnknown = tailUnknown || c.tail > 0
	if isXcli(cmd) {
		c.add(analyzeXcli(rest, "", tailUnknown))
		return
	}
	if globMayBeXcli(cmd) {
		c.mentions = true
		if f := analyzeXcli(rest, "", tailUnknown); f.kind != 0 {
			c.add(f)
		} else if !exemptXcli(rest) {
			c.add(finding{kindUncertain, "This command's name is a glob that may match xcli, so it may run an xcli command that changes data; check it before approving."})
		}
		return
	}
	if mayBeXcli(cmd) {
		for _, a := range rest {
			if isYesFlag(a.text) || a.expanded {
				c.mentions = true
				c.add(finding{kindUncertain, "This command's name is built at run time and may be xcli, and it may pass --yes, so it may send a request that changes data on X; check it before approving."})
				return
			}
		}
		return
	}
	if cmd.expanded {
		c.add(runner("runs a command whose name comes from a shell expansion"))
		return
	}
	name := strings.ToLower(base(cmd.text))
	if c.runner(name, rest, tailUnknown, io) {
		return
	}
	if quiet[name] {
		c.quietPrograms(name, rest)
		return
	}
	// Any other command may run its arguments (caffeinate, arch, docker
	// exec, op run --, npx, uv run, ...): (a) a shell among them with a -c
	// text has that text classified; (b) the first interpreter among them
	// gets the interpreter rules, with code on stdin only when the command
	// has a stdin source; (c) an argument that mentions xcli and has
	// whitespace is classified as a command line.
	for j, a := range rest {
		if a.expanded {
			continue
		}
		if shells[strings.ToLower(base(a.text))] {
			if code, ok := dashC(rest[j+1:]); ok {
				c.nested(code, "runs text as code with "+strings.ToLower(base(a.text))+" -c")
				return
			}
		}
	}
	for j, a := range rest {
		if canon, ok := wrappedInterpreter(a); ok {
			c.interpreter(canon, rest[j+1:], io, true)
			break
		}
	}
	for _, a := range rest {
		if !a.expanded && strings.ContainsAny(a.text, " \t\n") && strings.Contains(strings.ToLower(a.text), "xcli") {
			sub := &classifier{depth: c.depth, tail: c.tail}
			_ = sub.run(a.text)
			sub.resolveBodies(a.text, true)
			for _, f := range sub.findings {
				c.add(f)
			}
		}
	}
	// An argument that is xcli itself, followed by a write.
	for j, a := range rest {
		if isXcli(a) {
			if f := analyzeXcli(rest[j+1:], name, false); f.kind == kindWrite {
				c.add(f)
			}
			return
		}
	}
}

// programFlags are the options of quiet commands whose value is a command
// line the command runs (git rebase --exec, man -P, rg --pre); git -c takes
// KEY=VALUE, and an alias value starts with "!".
var programFlags = map[string]map[string]bool{
	"git":  {"-c": true, "--exec": true, "-x": true, "--extcmd": true},
	"man":  {"-P": true, "--pager": true, "-H": true, "--html": true},
	"bat":  {"--pager": true},
	"rg":   {"--pre": true},
	"sort": {"--compress-program": true},
}

// quietPrograms classifies the few arguments of quiet commands that are a
// program to run rather than data: the values of programFlags, git bisect
// run ARGV and git submodule foreach TEXT. Values built at run time are
// left alone, so git -c user.name=$NAME stays silent.
func (c *classifier) quietPrograms(name string, rest []word) {
	flags := programFlags[name]
	for j := 0; j < len(rest); j++ {
		a := rest[j]
		if a.expanded {
			continue
		}
		t := a.text
		if name == "git" {
			switch t {
			case "run":
				if j > 0 && rest[j-1].text == "bisect" {
					c.simple(rest[j+1:], false)
					return
				}
			case "foreach":
				if j > 0 && rest[j-1].text == "submodule" {
					k := j + 1
					for k < len(rest) && strings.HasPrefix(rest[k].text, "-") {
						k++
					}
					c.nested(rest[k:], "runs text as code with git submodule foreach")
					return
				}
			}
		}
		var val string
		switch {
		case flags[t] && j+1 < len(rest):
			j++
			if rest[j].expanded {
				continue
			}
			val = rest[j].text
		case strings.HasPrefix(t, "--") && strings.Contains(t, "=") && flags[t[:strings.IndexByte(t, '=')]]:
			val = t[strings.IndexByte(t, '=')+1:]
		default:
			continue
		}
		if name == "git" && t == "-c" {
			k := strings.IndexByte(val, '=')
			if k < 0 {
				continue
			}
			val = strings.TrimPrefix(strings.TrimSpace(val[k+1:]), "!")
		}
		if strings.Contains(strings.ToLower(val), "xcli") {
			c.nested([]word{{text: val}}, "runs a program given to "+name)
		}
	}
}

// quiet commands only print or search text; an "xcli" argument to them is
// data.
var quiet = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range QuietCommands {
		m[n] = true
	}
	return m
}()

// QuietCommands only print, search, transform or transmit text, or are
// commit, PR and issue tools; an "xcli" in their arguments is data, except
// for the program-valued options in programFlags. (Not open: open -a APP
// --args runs a program with arguments.) (sed's
// e command and curl/wget fetching a script to pipe into a shell are among
// the documented gaps; the pipe into the shell itself asks.)
var QuietCommands = []string{
	"echo", "printf", "print", "cat", "tee", "head", "tail", "less", "more", "bat",
	"grep", "egrep", "fgrep", "rg", "ag", "ack", "sed", "jq", "yq", "sort", "uniq", "cut", "tr",
	"wc", "column", "diff", "cmp", "comm", "fold", "fmt", "nl", "rev", "base64", "xxd", "od",
	"ls", "cd", "pwd", "file", "stat", "du", "df", "tree", "realpath", "readlink", "basename", "dirname",
	"mkdir", "touch", "cp", "mv", "ln", "rm", "chmod",
	"man", "info", "tldr", "which", "whereis", "type", "whatis", "apropos", "test", "[", "[[",
	"export", "declare", "local", "readonly", "typeset", "unset", "read", "true", "false", ":",
	"git", "gh", "glab", "hub", "tea", "jira", "linear", "bkt",
	"curl", "wget", "http", "https", "pbcopy", "pbpaste", "say", "code", "brew",
}

func runner(what string) finding {
	return finding{kindUncertain, "This command line mentions xcli and " + what + ", so it may run an xcli write; check it before approving."}
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "mksh": true, "ash": true, "hush": true, "fish": true}

func isInterpreter(name string) (string, bool) {
	for _, p := range []string{"python", "pypy"} {
		if strings.HasPrefix(name, p) {
			return p, true
		}
	}
	switch name {
	case "node", "nodejs", "perl", "ruby", "php", "osascript", "lua", "deno", "bun", "rscript", "tclsh":
		return name, true
	}
	return "", false
}

// skipOptions returns the index of the first operand, skipping options and
// the values of those in valued (also accepted as --opt=value).
func skipOptions(args []word, valued map[string]bool) int {
	i := 0
	for i < len(args) {
		t := args[i].text
		if args[i].expanded {
			return i
		}
		if t == "--" {
			return i + 1
		}
		if len(t) < 2 || t[0] != '-' {
			return i
		}
		if valued[t] {
			i += 2
			continue
		}
		i++
	}
	return i
}

var (
	sshValued   = set("-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-J", "-L", "-l", "-m", "-O", "-o", "-p", "-Q", "-R", "-S", "-W", "-w", "-B")
	watchValued = set("-n", "--interval", "-q", "--equexit")
	xargsValued = set("-I", "-L", "-l", "-n", "-P", "-s", "-d", "-E", "-e", "-a", "--arg-file", "--delimiter", "--max-args", "--max-procs", "--max-chars", "--max-lines", "--replace", "--eof", "--process-slot-var")
	parValued   = set("-j", "-S", "--jobs", "--sshlogin", "-a", "--arg-file", "--delay", "--timeout", "-I", "--colsep", "--joblog", "--results", "--workdir", "--tmpdir")
)

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// runner handles commands that run other commands. It returns false for
// any other command. A command it can see (a literal -c string, a literal
// argv) is classified; one it cannot asks. io is the command's standard
// input as parsed (nil when unknown).
func (c *classifier) runner(name string, args []word, tailUnknown bool, io *cmdIO) bool {
	switch name {
	case "eval":
		c.nested(args, "runs text as code with eval")
	case "source", ".":
		c.add(runner("runs a script with " + name))
	case "alias":
		// alias NAME='xcli post … --yes' defines a later write: classify it.
		for _, a := range args {
			if k := strings.IndexByte(a.text, '='); k > 0 {
				c.nested([]word{{text: a.text[k+1:], expanded: a.expanded}}, "defines an alias")
			}
		}
	case "tmux", "screen", "at", "batch":
		c.add(runner("runs commands through " + name))
	case "ssh":
		i := skipOptions(args, sshValued)
		if i < len(args) {
			c.nested(args[i+1:], "runs a command on another machine with ssh")
		}
	case "watch":
		i := skipOptions(args, watchValued)
		exec := false
		for _, a := range args[:i] {
			if a.text == "-x" || a.text == "--exec" {
				exec = true
			}
		}
		if exec {
			c.simple(args[i:], false)
		} else {
			c.nested(args[i:], "runs a command through watch")
		}
	case "xargs":
		c.simple(args[skipOptions(args, xargsValued):], true)
	case "parallel":
		inner := args[skipOptions(args, parValued):]
		for j, a := range inner {
			if a.text == ":::" || a.text == "::::" || a.text == ":::+" {
				inner = inner[:j]
				break
			}
		}
		if len(inner) > 0 {
			// The template (one quoted string or words) runs through a
			// shell, with the arguments added or substituted for {}.
			c.tail++
			c.nested(inner, "runs commands with parallel")
			c.tail--
		}
	case "find":
		for j := 0; j < len(args); j++ {
			switch args[j].text {
			case "-exec", "-execdir", "-ok", "-okdir":
				k := j + 1
				for k < len(args) && args[k].text != ";" && args[k].text != "+" {
					k++
				}
				if k >= len(args) {
					c.add(runner("runs commands with find " + args[j].text))
					return true
				}
				c.simple(args[j+1:k], true)
				j = k
			}
		}
	case "su", "runuser", "script":
		for j, a := range args {
			if isCFlag(a.text) || a.text == "--command" || a.text == "--session-command" {
				if j+1 < len(args) {
					c.nested(args[j+1:j+2], "runs text as code with "+name+" -c")
				} else {
					c.add(runner("runs text as code with " + name + " -c"))
				}
				return true
			}
			if v, ok := strings.CutPrefix(a.text, "--command="); ok {
				c.nested([]word{{text: v, expanded: a.expanded}}, "runs text as code with "+name+" -c")
				return true
			}
		}
	case "flock":
		i := skipOptions(args, set("-w", "--timeout", "-E", "--conflict-exit-code"))
		for j, a := range args[:min(i, len(args))] {
			if isCFlag(a.text) || a.text == "--command" {
				c.nested(args[j+1:min(j+2, len(args))], "runs text as code with flock -c")
				return true
			}
		}
		if i+1 < len(args) {
			if isCFlag(args[i+1].text) || args[i+1].text == "--command" {
				c.nested(args[i+2:min(i+3, len(args))], "runs text as code with flock -c")
			} else {
				c.simple(args[i+1:], tailUnknown)
			}
		}
	case "awk", "gawk", "mawk", "nawk":
		for _, a := range args {
			if strings.Contains(a.text, "system") || strings.Contains(a.text, "| \"") || strings.Contains(a.text, "|\"") || strings.Contains(a.text, "getline") {
				c.add(runner("runs commands from an awk program"))
				break
			}
		}
	default:
		if shells[name] {
			c.shell(name, args, tailUnknown)
			return true
		}
		if canon, ok := isInterpreter(name); ok {
			c.interpreter(canon, args, io, false)
			return true
		}
		return false
	}
	return true
}

// interpreter applies the interpreter rules to canon run with args.
// wrapped: the interpreter is an argument of another command (uv run
// python -, caffeinate python3 -c ...); then code on stdin counts only when
// the command has a standard input source (pipe, <, <<, <<<, ...), so
// "brew install python" is not code on stdin.
func (c *classifier) interpreter(canon string, args []word, io *cmdIO, wrapped bool) {
	code, stdin := interpMode(canon, args)
	switch {
	case code:
		if interpMayRunXcli(canon, args) {
			c.add(runner("runs a " + canon + " one-liner that can run commands"))
		}
		// A here-document given as well is classified as code too, in
		// case the option was not what it looked like.
		if h := io.heredoc(); h != nil {
			c.bodies = append(c.bodies, bodyCheck{canon, h})
		}
	case stdin:
		if wrapped && (io == nil || (!io.piped && io.sources == 0)) {
			return
		}
		// Code in a here-document that is the only input is classified
		// once its body is read (resolveBodies).
		if h := io.heredoc(); h != nil && !namedFD(args) {
			c.bodies = append(c.bodies, bodyCheck{canon, h})
		} else {
			c.add(runner("feeds code to " + canon + " on stdin"))
		}
	}
}

// wrappedInterpreter: the canonical interpreter an argument names, by its
// base name: python, python3, python3.12, pypy3, node, ruby, ... (stricter
// than a command word: python-dateutil is not python).
func wrappedInterpreter(w word) (string, bool) {
	if w.expanded {
		return "", false
	}
	name := strings.ToLower(base(w.text))
	for _, p := range []string{"python", "pypy"} {
		if rest, ok := strings.CutPrefix(name, p); ok {
			if strings.Trim(rest, "0123456789.") == "" {
				return p, true
			}
			return "", false
		}
	}
	return isInterpreter(name)
}

// isCFlag: a short option cluster that contains c (-c, -lc, -qc).
func isCFlag(t string) bool {
	return len(t) > 1 && t[0] == '-' && t[1] != '-' && strings.ContainsRune(t[1:], 'c')
}

// dashC finds a -c option (any cluster) before the first operand and
// returns the code argument after it (nil if missing). ok is false when
// there is no -c.
func dashC(args []word) (code []word, ok bool) {
	for i := 0; i < len(args); i++ {
		t := args[i].text
		if args[i].expanded || len(t) < 2 || (t[0] != '-' && t[0] != '+') || t == "--" {
			return nil, false
		}
		if !isCFlag(t) {
			if strings.HasPrefix(t, "--rcfile") || strings.HasPrefix(t, "--init-file") || (t[0] != '+' && !strings.HasPrefix(t, "--") && strings.ContainsAny(t[1:], "oO")) {
				i++
			}
			continue
		}
		j := i + 1
		for j < len(args) && len(args[j].text) > 1 && args[j].text[0] == '-' && !args[j].expanded {
			j++
			if args[j-1].text == "--" {
				break
			}
		}
		if j >= len(args) {
			return nil, true
		}
		return args[j : j+1], true
	}
	return nil, false
}

// shell classifies sh/bash/... : a literal -c string is classified; a
// script read from stdin (a pipe or here-document) asks; a script file is
// out of sight.
func (c *classifier) shell(name string, args []word, tailUnknown bool) {
	for i := 0; i < len(args); i++ {
		t := args[i].text
		switch {
		case args[i].expanded:
			return
		case t == "-" || t == "-s":
			c.add(runner("feeds a script to " + name + " on stdin"))
			return
		case t == "--":
			if i+1 >= len(args) {
				c.add(runner("feeds a script to " + name + " on stdin"))
			}
			return
		case t == "--version" || t == "--help":
			return
		case strings.HasPrefix(t, "--"):
			if t == "--rcfile" || t == "--init-file" {
				i++
			}
		case len(t) > 1 && (t[0] == '-' || t[0] == '+'):
			if isCFlag(t) {
				code, _ := dashC(args[i:])
				if code == nil {
					c.add(runner("runs text as code with " + name + " -c"))
					return
				}
				c.nested(code, "runs text as code with "+name+" -c")
				if tailUnknown {
					c.add(runner("runs text as code with " + name + " -c and arguments added at run time"))
				}
				return
			}
			if strings.ContainsAny(t[1:], "oO") {
				i++
			}
		default:
			return // a script file
		}
	}
	if !tailUnknown {
		c.add(runner("feeds a script to " + name + " on stdin"))
	}
}

// execTokens are text (lower case) in interpreter code that can run a
// command, or reach something that can by a name built at run time:
// process APIs (os.system, os.exec*, os.spawn*, os.popen, subprocess, pty,
// child_process, IO.popen, Open3, Deno.run, Bun.$, proc_open, passthru),
// backticks, qx and %x, eval, exec and compile, dynamic imports and
// attribute access (__import__, importlib, getattr, __dict__, globals(),
// sys.modules, ...), runpy, ctypes and cffi.
var execTokens = []string{
	"system", "subprocess", "popen", "exec", "spawn", "`", "os.", "child_process", "qx", "%x", "pty",
	"do shell script", "command(", "shell",
	"eval", "compile", "__import__", "importlib", "import_module", "runpy", "ctypes", "cffi", "dlopen",
	"getattr", "__dict__", "__builtins__", "globals(", "vars(", "attrgetter", "methodcaller", "sys.modules",
	"open3", "readpipe", "syscall", "passthru", "proc_open", "deno.run", "bun.$", "new function",
	"process.binding", "pexpect", "plumbum",
	"breakpoint", // calls $PYTHONBREAKPOINT, which may be os.system
}

// loadTokens load other code (a module or library may run commands, such
// as Python's sh or Node's execa). Here-document bodies are longer than a
// one-liner and are not seen at approval time, so they count there.
var loadTokens = []string{"import", "require", "include", "use ", "load(", "dofile", "source("}

// pipeOpenInterps can run a command by opening "|cmd" or "cmd|" (perl
// open, Ruby Kernel#open and IO.read, Tcl open), so any "|" counts.
var pipeOpenInterps = map[string]bool{"perl": true, "ruby": true, "tclsh": true}

// wordTokens are execTokens matched as whole words only (not inside a
// longer identifier: "empty", "literal_eval", "evaluate"). For "compile" a
// method call (re.compile) does not count either: the builtin compile only
// makes a code object, which needs exec or eval (both tokens) to run.
var wordTokens = map[string]bool{"pty": true, "eval": true, "compile": true}

func isIdentChar(ch byte) bool { return isNameChar(ch) || ch >= 0x80 }

// containsWord: w occurs in t with no identifier character just before or
// after it (and, if noMethod, not right after a ".").
func containsWord(t, w string, noMethod bool) bool {
	for i := 0; ; {
		k := strings.Index(t[i:], w)
		if k < 0 {
			return false
		}
		s, e := i+k, i+k+len(w)
		before := s == 0 || (!isIdentChar(t[s-1]) && !(noMethod && t[s-1] == '.'))
		after := e >= len(t) || !isIdentChar(t[e])
		if before && after {
			return true
		}
		i = s + 1
	}
}

func isPython(canon string) bool { return canon == "python" || canon == "pypy" }

// codeCanRun reports whether interpreter code (one-liner text, or a
// here-document body when body is true) may run a command. Python has no
// backquote syntax (Python 2's was only repr), so a backquote counts for
// every interpreter but Python.
func codeCanRun(canon, code string, body bool) bool {
	t := strings.ToLower(code)
	py := isPython(canon)
	for _, tok := range execTokens {
		switch {
		case tok == "`" && py:
		case wordTokens[tok]:
			if containsWord(t, tok, tok == "compile") {
				return true
			}
		case strings.Contains(t, tok):
			return true
		}
	}
	if pipeOpenInterps[canon] && strings.Contains(t, "|") {
		return true
	}
	if !body {
		return false
	}
	if py {
		return !pythonImportsSafe(code)
	}
	for _, tok := range loadTokens {
		if strings.Contains(t, tok) {
			return true
		}
	}
	return false
}

// pythonSafeModules are standard-library modules that cannot run a
// command themselves; importing only these does not count as loading code
// (codeCanRun). Tokens in the rest of the code still apply.
var pythonSafeModules = set(
	"re", "json", "sys", "pathlib", "collections", "io", "textwrap", "csv", "math", "datetime", "itertools",
	"string", "difflib", "glob", "hashlib", "time", "html", "statistics", "random", "decimal", "functools",
	"typing", "dataclasses", "copy", "pprint", "unicodedata", "base64", "struct", "fnmatch", "tomllib",
	"__future__",
)

// pythonRiskyNames may not be imported by name even from a safe module
// (from glob import os): modules that run commands or load code, and *.
var pythonRiskyNames = set("*", "os", "subprocess", "pty", "posix", "nt", "_posixsubprocess", "shutil",
	"importlib", "builtins", "ctypes", "multiprocessing", "runpy", "webbrowser", "platform", "pickle", "marshal")

var pyIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pythonImportsSafe reports whether every import statement in code is
// understood and imports only pythonSafeModules: "import a, b.c as d",
// "from a.b import (c, d as e)", several statements joined with ";", and
// backslash continuations. Any other use of the word import (inside an
// expression, a string or a comment, a relative import) counts as unsafe.
func pythonImportsSafe(code string) bool {
	s := strings.ReplaceAll(code, "\\\n", " ")
	for i := 0; ; {
		k := strings.Index(s[i:], "import")
		if k < 0 {
			return true
		}
		at := i + k
		i = at + 1
		end := at + len("import")
		if (at > 0 && isIdentChar(s[at-1])) || (end < len(s) && isIdentChar(s[end])) {
			continue // __import__, importlib, import_module: tokens of their own
		}
		start := strings.LastIndexAny(s[:at], "\n;") + 1
		prefix := strings.Fields(s[start:at])
		switch {
		case len(prefix) == 0:
			// import a, b.c as d
			names := s[end:]
			if e := strings.IndexAny(names, "\n;#"); e >= 0 {
				names = names[:e]
			}
			for _, item := range strings.Split(names, ",") {
				f := strings.Fields(item)
				if !(len(f) == 1 || (len(f) == 3 && f[1] == "as" && pyIdentRe.MatchString(f[2]))) || !safeModulePath(f[0]) {
					return false
				}
			}
		case len(prefix) == 2 && prefix[0] == "from":
			// from a.b import c, d as e   /   from a import (c,\n d)
			if !safeModulePath(prefix[1]) {
				return false
			}
			names := strings.TrimLeft(s[end:], " \t")
			if strings.HasPrefix(names, "(") {
				e := strings.IndexByte(names, ')')
				if e < 0 {
					return false
				}
				names = names[1:e]
			} else if e := strings.IndexAny(names, "\n;#"); e >= 0 {
				names = names[:e]
			}
			for _, item := range strings.Split(names, ",") {
				f := strings.Fields(item)
				if len(f) == 0 && strings.TrimSpace(item) == "" {
					continue // a trailing comma in a parenthesised list
				}
				if !(len(f) == 1 || (len(f) == 3 && f[1] == "as" && pyIdentRe.MatchString(f[2]))) ||
					!(pyIdentRe.MatchString(f[0]) || f[0] == "*") || pythonRiskyNames[f[0]] {
					return false
				}
			}
		default:
			return false
		}
	}
}

// safeModulePath: a dotted module path whose top-level module is in
// pythonSafeModules (relative imports are not).
func safeModulePath(p string) bool {
	parts := strings.Split(p, ".")
	for _, part := range parts {
		if !pyIdentRe.MatchString(part) {
			return false
		}
	}
	return pythonSafeModules[parts[0]]
}

// interpMayRunXcli: a one-liner asks only when its arguments contain
// something that can run a command and something that mentions xcli (or
// come from an expansion).
func interpMayRunXcli(canon string, args []word) bool {
	canRun, mentions := false, false
	for _, a := range args {
		if a.expanded {
			return true
		}
		if codeCanRun(canon, a.text, false) {
			canRun = true
		}
		if strings.Contains(strings.ToLower(a.text), "xcli") {
			mentions = true
		}
	}
	return canRun && mentions
}

var namedFDRe = regexp.MustCompile(`^\{[A-Za-z_][A-Za-z0-9_]*\}$`)

// namedFD: an argument such as {fd} may be bash's named file descriptor
// before a redirection ({fd}<<EOF), so the here-document is not stdin.
func namedFD(args []word) bool {
	for _, a := range args {
		if namedFDRe.MatchString(a.text) {
			return true
		}
	}
	return false
}

// interpCodeFlags are the short options (also inside a cluster such as -ne)
// that give an interpreter its code on the command line. The letters
// differ: -c checks syntax in perl, ruby and node, -E is an encoding in
// ruby and ignores the environment in python, -r loads a library in node
// and ruby.
var interpCodeFlags = map[string]string{
	"python": "c", "pypy": "c", "node": "ep", "nodejs": "ep", "bun": "ep", "perl": "eE", "ruby": "e",
	"php": "rBRE", "lua": "e", "rscript": "e", "osascript": "e",
}

// interpValued are interpreter options that take the next argument as
// their value (so it is not the script).
var interpValued = map[string]map[string]bool{
	"python":    set("-W", "-X", "-Q", "--check-hash-based-pycs"),
	"pypy":      set("-W", "-X", "-Q", "--check-hash-based-pycs"),
	"node":      set("-r", "--require", "--import", "--loader", "--experimental-loader", "--input-type", "--title", "-C", "--conditions", "--env-file", "--inspect-port"),
	"nodejs":    set("-r", "--require", "--import", "--loader", "--experimental-loader", "--input-type", "--title", "-C", "--conditions", "--env-file", "--inspect-port"),
	"bun":       set("-r", "--preload", "--cwd", "--env-file", "--config"),
	"ruby":      set("-I", "-C", "-r", "-E", "-F"),
	"perl":      set("-I", "-M", "-m"),
	"php":       set("-c", "-d", "-z"),
	"osascript": set("-l", "-s"),
	"lua":       set("-l"),
}

func interpMode(canon string, args []word) (code, stdin bool) {
	codeFlags, valued := interpCodeFlags[canon], interpValued[canon]
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := a.text
		switch {
		case a.expanded:
			return false, false
		case t == "-":
			return false, true
		case t == "--eval" || t == "--print" || strings.HasPrefix(t, "--eval=") || strings.HasPrefix(t, "--print=") || t == "eval":
			return true, false
		case (canon == "deno" || canon == "bun") && t == "run":
			// deno run / bun run: the script (or - for stdin) follows.
		case t == "--":
			if i+1 < len(args) && args[i+1].text == "-" {
				return false, true
			}
			return false, i+1 >= len(args)
		case strings.HasPrefix(t, "--"):
			if valued[t] {
				i++
			}
		case len(t) > 1 && t[0] == '-':
			if codeFlags != "" && strings.ContainsAny(t[1:], codeFlags) {
				return true, false
			}
			if t == "-m" && (canon == "python" || canon == "pypy") {
				return false, false // a module
			}
			if canon == "php" && t == "-f" {
				return false, false // a script file
			}
			if valued[t] {
				i++
			}
		default:
			return false, false // a script file
		}
	}
	return false, true
}

// ---- xcli arguments ----

// ReadOnlyCommands are the xcli commands (by command path) that never send
// a write and never change local data except caches, whatever their
// arguments; an invocation of one is never asked about. A cmd test ties
// this list to the real command tree.
var ReadOnlyCommands = []string{
	"read", "timeline", "mentions", "likes", "search", "user", "whoami", "bookmarks", "balance", "count",
	"ops", "describe", "version", "help", "completion", "guard",
	"dm list", "auth status", "auth check", "auth scopes", "spec version", "spec diff",
	// cache clear is here although it deletes files: it only empties the
	// local post cache, which the next read rebuilds; nothing on X changes
	// and nothing irreplaceable is lost.
	"cache stats", "cache clear",
}

// WriteCommands are the curated commands that change data on X (with
// --yes), with what they do. A cmd test checks that every curated command
// is in exactly one of ReadOnlyCommands and WriteCommands.
var WriteCommands = map[string]string{
	"post": "publish to X", "thread": "publish to X", "delete": "delete a post on X", "upload": "upload media to X",
	"like": "like a post on X", "unlike": "remove a like on X", "repost": "repost a post on X", "unrepost": "undo a repost on X",
	"bookmark": "change your bookmarks on X", "unbookmark": "change your bookmarks on X",
	"follow": "follow a user on X", "unfollow": "unfollow a user on X", "mute": "mute a user on X", "unmute": "unmute a user on X",
	"block": "block a user on X", "unblock": "unblock a user on X", "hide-reply": "hide a reply on X", "unhide-reply": "unhide a reply on X",
	"dm send": "send a direct message on X",
}

// localWrites are commands that change local data without --yes.
var localWrites = map[string]string{
	"auth setup":  "change xcli's stored X credentials",
	"auth login":  "change xcli's stored X credentials (and sign in to X)",
	"auth bearer": "change xcli's stored X credentials (and call X's token endpoint)",
	"auth logout": "remove stored X credentials",
	"spec update": "download the X API spec and replace xcli's local copy",
}

var readOnly = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range ReadOnlyCommands {
		m[c] = true
	}
	return m
}()

func isYesFlag(t string) bool {
	if t == "--yes" {
		return true
	}
	if v, ok := strings.CutPrefix(t, "--yes="); ok {
		b, err := strconv.ParseBool(v)
		return err != nil || b
	}
	return false
}

// globCouldBeFlag reports whether an unquoted glob could expand to a flag
// that matters here (a file named like one in the current directory).
func globCouldBeFlag(w word) bool {
	if !w.glob || strings.Contains(w.pattern, "/") {
		return false
	}
	for _, cand := range []string{"--yes", "--yes=1", "--yes=t", "--yes=T", "--yes=true", "--yes=TRUE", "--yes=True", "--yes=x", "--help=false", "--output", "--output=x"} {
		ok, err := path.Match(w.pattern, cand)
		if ok || err != nil {
			return true
		}
	}
	return false
}

var (
	cmdWordRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	opIDRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,47}$`)
	kebabRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)+$`)
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,24}$`)
)

var apiMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true}

// describeXcli is "xcli post" / "xcli dm send" / "xcli call createPosts":
// at most two command words, checked against strict patterns so no free
// text (or credential) is ever echoed.
func describeXcli(pos []word) (desc, path string) {
	w1, w2 := "", ""
	if len(pos) > 0 && !pos[0].expanded && cmdWordRe.MatchString(pos[0].text) {
		w1 = pos[0].text
	}
	if w1 != "" && len(pos) > 1 && !pos[1].expanded {
		t := pos[1].text
		switch {
		case w1 == "call" && opIDRe.MatchString(t):
			w2 = t
		case w1 == "api" && apiMethods[strings.ToUpper(t)]:
			w2 = strings.ToUpper(t)
		case (w1 == "dm" || w1 == "auth" || w1 == "spec") && cmdWordRe.MatchString(t):
			w2 = t
		case WriteCommands[w1] == "" && !readOnly[w1] && kebabRe.MatchString(t) && len(t) <= 40:
			w2 = t
		}
	}
	desc = "xcli"
	path = w1
	if w1 != "" {
		desc += " " + w1
	}
	if w2 != "" {
		desc += " " + w2
		path += " " + w2
	}
	return desc, path
}

func effect(path string) string {
	if e := WriteCommands[path]; e != "" {
		return e
	}
	if e := localWrites[path]; e != "" {
		return e
	}
	w1, _, _ := strings.Cut(path, " ")
	if e := WriteCommands[w1]; e != "" {
		return e
	}
	switch w1 {
	case "dm":
		return "send a direct message on X"
	case "auth":
		return "change xcli's stored X credentials"
	case "spec":
		return "replace xcli's local copy of the X API spec"
	}
	return "send a request that changes data on X"
}

// analyzeXcli classifies the arguments of one xcli invocation. via is the
// command that runs xcli ("" when xcli is the command word); tailUnknown:
// more arguments are appended at run time.
//
// Every argument is scanned, also after "--": pflag takes "--" as the value
// of a flag that wants one (--output -- --yes), and the guard does not
// model each command's flags.
func analyzeXcli(args []word, via string, tailUnknown bool) finding {
	var yes, help, helpUndone, unsafe, beforeCmd bool
	output := false
	var pos []word
	skipValue := false
	for k, a := range args {
		t := a.text
		risky := a.expanded || a.brace || globCouldBeFlag(a)
		if risky {
			unsafe = true
			if len(pos) == 0 {
				beforeCmd = true
			}
		}
		if isYesFlag(t) {
			yes = true
		}
		switch {
		case t == "--help" || t == "-h":
			help = true
		case strings.HasPrefix(t, "--help=") || strings.HasPrefix(t, "-h="):
			helpUndone = true
		case t == "--output":
			if k+1 >= len(args) || args[k+1].text != "-" || args[k+1].expanded {
				output = true
			}
		case strings.HasPrefix(t, "--output="):
			if t != "--output=-" || a.expanded {
				output = true
			}
		}
		if skipValue {
			skipValue = false
			continue
		}
		if !a.expanded && len(t) > 1 && t[0] == '-' {
			if len(pos) == 0 {
				for _, f := range GlobalValueFlags {
					if t == "--"+f {
						skipValue = true
					}
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	desc, path := describeXcli(pos)
	if !beforeCmd && len(pos) > 0 && !pos[0].expanded {
		w1 := pos[0].text
		w2 := ""
		if len(pos) > 1 && !pos[1].expanded {
			w2 = w1 + " " + pos[1].text
		}
		if w1 == "preview" || readOnly[w1] || (w2 != "" && readOnly[w2]) {
			return finding{}
		}
		if w2 != "" && localWrites[w2] != "" {
			return writeFinding(via, desc, "", localWrites[w2])
		}
	}
	// --help wins over --yes only when nothing can undo it (--help=false).
	helpOnly := help && !helpUndone && !unsafe && !tailUnknown
	if yes && !helpOnly {
		return writeFinding(via, desc, " --yes", effect(path))
	}
	if output && !helpOnly {
		return writeFinding(via, desc+" … --output FILE", "", "write or overwrite a local file")
	}
	if via != "" {
		return finding{}
	}
	switch {
	case unsafe:
		return finding{kindUncertain, fmt.Sprintf("`%s …` takes an argument from a shell expansion or glob that may carry --yes, so it may %s; approve only if you know what it expands to.", desc, effect(path))}
	case tailUnknown:
		return finding{kindUncertain, fmt.Sprintf("`%s …` gets more arguments at run time (xargs, find -exec, parallel) that may include --yes, so it may %s; approve only if you know what they are.", desc, effect(path))}
	}
	return finding{}
}

// exemptXcli reports whether an xcli invocation with these arguments is
// preview or a read-only command named literally, with no expansion before
// the command word.
func exemptXcli(args []word) bool {
	var pos []word
	skip := false
	for _, a := range args {
		if len(pos) == 2 {
			break
		}
		if (a.expanded || a.brace || globCouldBeFlag(a)) && len(pos) == 0 {
			return false
		}
		if skip {
			skip = false
			continue
		}
		if !a.expanded && len(a.text) > 1 && a.text[0] == '-' {
			for _, f := range GlobalValueFlags {
				if len(pos) == 0 && a.text == "--"+f {
					skip = true
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) == 0 || pos[0].expanded {
		return false
	}
	if pos[0].text == "preview" || readOnly[pos[0].text] {
		return true
	}
	return len(pos) > 1 && !pos[1].expanded && readOnly[pos[0].text+" "+pos[1].text]
}

func writeFinding(via, desc, yes, eff string) finding {
	cmd := desc
	if yes != "" {
		cmd += " …" + yes
	}
	if via != "" {
		name := "another command"
		if nameRe.MatchString(via) {
			name = "`" + via + "`"
		}
		return finding{kindWrite, fmt.Sprintf("%s appears to run `%s`, which would %s; approve only if you asked for exactly this.", name, cmd, eff)}
	}
	return finding{kindWrite, fmt.Sprintf("`%s` would %s; approve only if you asked for exactly this.", cmd, eff)}
}
