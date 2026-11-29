package policy

import (
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file reads the run block of every step whose exit status or effect
// the policy must know exactly: a step in a job that may hold a credential,
// a pre-tag check of the release job, and a step of the job that verifies a
// pushed tag. Such a step runs exactly one command, so the reader does not
// approximate a shell: it splits one command into words and refuses
// everything else. singleCommand is the one entry point every rule reads
// such a step through. A run block is accepted only when every character belongs
// to a form listed here:
//
//   - unquoted literal characters from a small allowlist (letters, digits,
//     and _ - . / : = @ + , %);
//   - single-quoted text, which the shell never expands;
//   - double-quoted text, whose only expansion is a plain parameter ($NAME
//     or ${NAME});
//   - a backslash before a newline, which joins two lines;
//   - one plain '>' redirection, which a template may allow for its output.
//
// Anything else is refused: a second command, a pipe, a separator, a
// substitution, a here-document, a glob, a brace or tilde expansion, an
// unquoted parameter, any other '$' form, any other escape, a comment, and a
// GitHub expression. An expression is pasted into the script before the shell
// runs, so a value from an earlier job could end a quote and add a command;
// a template reads every value from its env instead. A refused block cannot
// be one template, so it never runs in such a job.

// singleCommand reads a run step as exactly one command and returns its
// words, or why it is not one. The step runs under the runner's default
// bash (no shell override, or only the plain "bash" GitHub runs with -e and
// pipefail): any other shell, or a custom command line such as "bash {0}",
// decides how the block runs and what the step exits with. The run block is
// then split by tokenizeCommand, which refuses a second command, a second
// line, a control operator, a pipe, a background job and every expansion
// that can run code, so the step's exit status is the command's.
func singleCommand(doc, job, step *yaml.Node) ([]templateWord, string) {
	if shell := effectiveShell(step, job, doc); shell != "" && shell != shellBash {
		return nil, "it runs under shell " + quote(shell) + " instead of the runner's default bash, so the shell line decides how the block runs and what the step exits with"
	}
	return tokenizeCommand(stepRunText(step))
}

// singleCommandWithStdin is the opt-in variant of singleCommand used only by
// the gated title guard's check-title step so it may pass the PR title via one
// plain '<' stdin redirection. Every other rule must call singleCommand.
func singleCommandWithStdin(doc, job, step *yaml.Node) ([]templateWord, string) {
	if shell := effectiveShell(step, job, doc); shell != "" && shell != shellBash {
		return nil, "it runs under shell " + quote(shell) + " instead of the runner's default bash, so the shell line decides how the block runs and what the step exits with"
	}
	return tokenizeCommandStdin(stepRunText(step))
}

// params reports whether the word is exactly the given parts: an optional
// literal prefix, one parameter, and an optional literal suffix.
func (w templateWord) params(prefix, name, suffix string) bool {
	var want []wordPart
	if prefix != "" {
		want = append(want, wordPart{partLiteral, prefix})
	}
	want = append(want, wordPart{partParam, name})
	if suffix != "" {
		want = append(want, wordPart{partLiteral, suffix})
	}
	if w.redirect || len(w.parts) != len(want) {
		return false
	}
	for i := range want {
		if w.parts[i] != want[i] {
			return false
		}
	}
	return true
}

// partKind is what one part of a command word is.
type partKind int

const (
	// partLiteral is text the shell passes as written.
	partLiteral partKind = iota + 1
	// partParam is a plain parameter expansion inside double quotes.
	partParam
)

// wordPart is one part of a command word: its kind and its text (the
// literal text or the parameter name).
type wordPart struct {
	kind partKind
	text string
}

// templateWord is one word of the command, or the '>' redirection operator.
type templateWord struct {
	raw      string
	parts    []wordPart
	redirect bool
}

// literal returns the word's text when every part is literal.
func (w templateWord) literal() (string, bool) {
	if w.redirect {
		return "", false
	}
	var b strings.Builder
	for _, p := range w.parts {
		if p.kind != partLiteral {
			return "", false
		}
		b.WriteString(p.text)
	}
	return b.String(), true
}

// literalChars are the characters a word may hold outside quotes.
const literalChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-./:=@+,%"

// commandTokenizer holds one pass over a run block.
type commandTokenizer struct {
	src        string
	i          int
	words      []templateWord
	raw        strings.Builder
	parts      []wordPart
	open       bool
	allowStdin bool
}

// tokenizeCommand splits a credential step's run block into the words of
// its one command. It returns why the block is refused, or "" when every
// character belongs to an accepted form.
func tokenizeCommand(run string) ([]templateWord, string) {
	return tokenizeCommandWith(run, false)
}

// tokenizeCommandStdin is the opt-in variant of tokenizeCommand that also
// accepts one plain '<' input redirection operator.
func tokenizeCommandStdin(run string) ([]templateWord, string) {
	return tokenizeCommandWith(run, true)
}

func tokenizeCommandWith(run string, allowStdin bool) ([]templateWord, string) {
	t := &commandTokenizer{src: strings.TrimSpace(run), allowStdin: allowStdin}
	if why := t.run(); why != "" {
		return nil, why
	}
	if len(t.words) == 0 {
		return nil, "the run block holds no command"
	}
	return t.words, ""
}

func (t *commandTokenizer) run() string {
	src := t.src
	for t.i < len(src) {
		c := src[t.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			t.end()
			t.i++
		case c == '\\':
			if t.i+1 < len(src) && src[t.i+1] == '\n' {
				t.end()
				t.i += 2
				continue
			}
			return "it escapes a character with a backslash, which no template needs"
		case c == '\n':
			return "it runs more than one line, so it is more than one command"
		case c == '\'':
			end := strings.IndexByte(src[t.i+1:], '\'')
			if end < 0 {
				return "it opens a single quote it never closes"
			}
			end += t.i + 1
			// Actions substitutes expressions before the shell parses even
			// single quotes, so a quoted expression is not shell-literal.
			if strings.Contains(src[t.i+1:end], "${{") {
				return expressionRefused
			}
			t.add(src[t.i:end+1], wordPart{partLiteral, src[t.i+1 : end]})
			t.i = end + 1
		case c == '"':
			if why := t.doubleQuoted(); why != "" {
				return why
			}
		case c == '$':
			if strings.HasPrefix(src[t.i:], "${{") {
				return expressionRefused
			}
			return "it uses '$' outside double quotes (a parameter, a substitution or arithmetic), which can run a command or split into more words"
		case c == '>':
			if t.open {
				return "it redirects a numbered file descriptor"
			}
			if t.i+1 < len(src) && strings.IndexByte(">&|", src[t.i+1]) >= 0 {
				return "it uses a redirection other than one plain '>'"
			}
			t.words = append(t.words, templateWord{raw: ">", redirect: true})
			t.i++
		case c == '<' && t.allowStdin:
			if t.open {
				return "it redirects a numbered file descriptor"
			}
			if t.i+1 < len(src) && strings.IndexByte("(<&>", src[t.i+1]) >= 0 {
				return "it holds " + quote(string(c)) + " outside quotes, which is shell syntax no template uses (a separator, a pipe, a substitution, a glob, a brace, a comment)"
			}
			t.words = append(t.words, templateWord{raw: "<", redirect: true})
			t.i++
		case strings.IndexByte(literalChars, c) >= 0:
			t.add(src[t.i:t.i+1], wordPart{partLiteral, src[t.i : t.i+1]})
			t.i++
		default:
			return "it holds " + quote(string(c)) + " outside quotes, which is shell syntax no template uses (a separator, a pipe, a substitution, a glob, a brace, a comment)"
		}
	}
	t.end()
	return ""
}

// doubleQuoted reads a double-quoted span at t.i through its closing quote.
func (t *commandTokenizer) doubleQuoted() string {
	src := t.src
	start := t.i
	t.i++
	for t.i < len(src) {
		c := src[t.i]
		switch {
		case c == '"':
			t.i++
			t.raw.WriteString(src[start:t.i])
			t.open = true
			return ""
		case c == '\\':
			if t.i+1 >= len(src) {
				return "it ends inside a double quote"
			}
			next := src[t.i+1]
			switch next {
			case '\n':
			case '$', '`', '"', '\\':
				t.addPart(wordPart{partLiteral, string(next)})
			default:
				t.addPart(wordPart{partLiteral, src[t.i : t.i+2]})
			}
			t.i += 2
		case c == '`':
			return "it runs a backtick substitution"
		case c == '$':
			if strings.HasPrefix(src[t.i:], "${{") {
				return expressionRefused
			}
			name, why := t.parameter()
			if why != "" {
				return why
			}
			t.addPart(wordPart{partParam, name})
		default:
			t.addPart(wordPart{partLiteral, src[t.i : t.i+1]})
			t.i++
		}
	}
	return "it opens a double quote it never closes"
}

// expressionRefused says why a GitHub expression in a run block is refused.
const expressionRefused = "it interpolates a GitHub expression, which is pasted into the script before the shell runs, so its value could end a quote and add a command; map the value to an env name and pass \"${NAME}\""

// parameter reads $NAME or ${NAME} at t.i. Every other form after '$' runs a
// command or rewrites the value, so it is refused.
func (t *commandTokenizer) parameter() (string, string) {
	src := t.src
	j := t.i + 1
	braced := j < len(src) && src[j] == '{'
	if braced {
		j++
	}
	k := j
	for k < len(src) && isNameChar(src[k], k == j) {
		k++
	}
	if k == j {
		return "", "it uses a '$' form other than $NAME, ${NAME} or a GitHub expression (a substitution, arithmetic, or a special parameter)"
	}
	name := src[j:k]
	if braced {
		if k >= len(src) || src[k] != '}' {
			return "", "it rewrites parameter " + name + " with an operator inside ${...}"
		}
		k++
	}
	t.i = k
	return name, ""
}

func isNameChar(c byte, first bool) bool {
	switch {
	case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		return true
	case c >= '0' && c <= '9':
		return !first
	}
	return false
}

// add appends raw text and one part to the current word.
func (t *commandTokenizer) add(raw string, part wordPart) {
	t.raw.WriteString(raw)
	t.addPart(part)
}

// addPart appends one part, merging adjacent literal parts.
func (t *commandTokenizer) addPart(part wordPart) {
	t.open = true
	if n := len(t.parts); n > 0 && part.kind == partLiteral && t.parts[n-1].kind == partLiteral {
		t.parts[n-1].text += part.text
		return
	}
	t.parts = append(t.parts, part)
}

// end closes the current word.
func (t *commandTokenizer) end() {
	if !t.open {
		return
	}
	t.words = append(t.words, templateWord{raw: t.raw.String(), parts: t.parts})
	t.raw.Reset()
	t.parts = nil
	t.open = false
}

// quote renders a value for a message, escaped so a quote inside it stays
// readable.
func quote(s string) string { return strconv.Quote(s) }
