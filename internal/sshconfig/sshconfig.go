// Package sshconfig reads and writes ssh_config files without losing anything.
//
// Every line of the input is kept: comments, blank lines, unknown directives,
// key spelling, indentation and line endings. Parsing a file and writing it
// back without changes gives the same bytes. Edits rewrite only the lines they
// touch.
package sshconfig

import (
	"bytes"
	"slices"
	"strings"
)

// LineKind tells what a line holds.
type LineKind int

const (
	Blank LineKind = iota
	Comment
	Directive
)

// Line is one line of the file. Raw holds its exact text, line terminator
// included ("\n", "\r\n", or nothing for a last line without one).
type Line struct {
	Kind  LineKind
	Raw   string
	Key   string // directive key as written, e.g. "HostName"
	Value string // directive value as written, quotes kept
}

// BlockKind tells whether a block starts with Host or Match.
type BlockKind int

const (
	HostBlock BlockKind = iota
	MatchBlock
)

// Block is a Host or Match section.
//
// Leading holds the comment lines written directly above the header, with no
// blank line between them and the header; they belong to the block and go
// with it when it is moved or removed. Body holds every line after the header
// up to the next block's leading comments or header.
type Block struct {
	Kind    BlockKind
	Leading []Line
	Header  Line
	Body    []Line
}

// File is a parsed ssh_config file.
type File struct {
	Preamble []Line // lines before the first block
	Blocks   []*Block
}

// DirectiveKV is a key and value pair.
type DirectiveKV struct {
	Key   string
	Value string
}

// Parse reads an ssh_config file. It never fails: a line it cannot read as a
// directive is kept as written.
func Parse(data []byte) *File {
	f := &File{}
	var pending []Line // lines not yet given to a block
	var cur *Block

	flush := func(dst *[]Line) {
		*dst = append(*dst, pending...)
		pending = nil
	}

	for _, raw := range splitLines(data) {
		l := parseLine(raw)
		kind, isHeader := headerKind(l)
		if !isHeader {
			pending = append(pending, l)
			continue
		}
		// The comment run directly above the header belongs to the new block.
		cut := len(pending)
		for cut > 0 && pending[cut-1].Kind == Comment {
			cut--
		}
		leading := append([]Line(nil), pending[cut:]...)
		pending = pending[:cut]
		if cur == nil {
			flush(&f.Preamble)
		} else {
			flush(&cur.Body)
		}
		cur = &Block{Kind: kind, Leading: leading, Header: l}
		f.Blocks = append(f.Blocks, cur)
	}
	if cur == nil {
		flush(&f.Preamble)
	} else {
		flush(&cur.Body)
	}
	return f
}

// Bytes writes the file back.
func (f *File) Bytes() []byte {
	var b bytes.Buffer
	writeLines(&b, f.Preamble)
	for _, bl := range f.Blocks {
		writeLines(&b, bl.Leading)
		b.WriteString(bl.Header.Raw)
		writeLines(&b, bl.Body)
	}
	return b.Bytes()
}

// Hosts returns the Host blocks, in file order.
func (f *File) Hosts() []*Block {
	var out []*Block
	for _, b := range f.Blocks {
		if b.Kind == HostBlock {
			out = append(out, b)
		}
	}
	return out
}

// Find returns the Host block whose single pattern is name, or nil.
func (f *File) Find(name string) *Block {
	for _, b := range f.Hosts() {
		if n, ok := b.Name(); ok && n == name {
			return b
		}
	}
	return nil
}

// Patterns returns the header's arguments, e.g. ["web", "db"] for "Host web db".
func (b *Block) Patterns() []string {
	return splitArgs(b.Header.Value)
}

// Name returns the host name when the block is a Host block with exactly one
// pattern and no wildcard or negation, which is the kind redial manages.
func (b *Block) Name() (string, bool) {
	if b.Kind != HostBlock {
		return "", false
	}
	p := b.Patterns()
	if len(p) != 1 || strings.ContainsAny(p[0], "*?!") {
		return "", false
	}
	return p[0], true
}

// Directives returns the block's directives in file order.
func (b *Block) Directives() []DirectiveKV {
	var out []DirectiveKV
	for _, l := range b.Body {
		if l.Kind == Directive {
			out = append(out, DirectiveKV{l.Key, l.Value})
		}
	}
	return out
}

// Get returns the first value of key, matched case-insensitively.
func (b *Block) Get(key string) string {
	for _, l := range b.Body {
		if l.Kind == Directive && strings.EqualFold(l.Key, key) {
			return l.Value
		}
	}
	return ""
}

// GetAll returns every value of key, matched case-insensitively.
func (b *Block) GetAll(key string) []string {
	var out []string
	for _, l := range b.Body {
		if l.Kind == Directive && strings.EqualFold(l.Key, key) {
			out = append(out, l.Value)
		}
	}
	return out
}

// Set makes key hold exactly values. Lines that already hold the same value at
// the same position are kept as written; others are rewritten in place;
// extra old lines are removed and extra new values are added after the last
// directive. An empty values removes the key.
func (b *Block) Set(key string, values ...string) {
	indent := b.indent()
	nl := b.newline()
	var body []Line
	i := 0
	for _, l := range b.Body {
		if l.Kind != Directive || !strings.EqualFold(l.Key, key) {
			body = append(body, l)
			continue
		}
		if i >= len(values) {
			continue // removed
		}
		if l.Value != values[i] {
			l = directiveLine(indent, lineIndent(l.Raw), l.Key, values[i], lineEnding(l.Raw, nl))
		}
		body = append(body, l)
		i++
	}
	if i < len(values) {
		at := lastDirective(body) + 1
		var add []Line
		for _, v := range values[i:] {
			add = append(add, directiveLine(indent, "", key, v, nl))
		}
		if at > 0 && !hasNewline(body[at-1].Raw) {
			body[at-1].Raw += nl
		}
		if at == 0 && !hasNewline(b.Header.Raw) {
			b.Header.Raw += nl
		}
		body = append(body[:at], append(add, body[at:]...)...)
	}
	b.Body = body
}

// SetDirectives makes the block hold exactly dirs: keys missing from dirs are
// removed, and each key gets the values dirs lists for it, in order.
func (b *Block) SetDirectives(dirs []DirectiveKV) {
	var order []string
	values := map[string][]string{}
	spelling := map[string]string{}
	for _, d := range b.Directives() {
		k := strings.ToLower(d.Key)
		if _, ok := values[k]; !ok {
			order = append(order, k)
			values[k] = nil
			spelling[k] = d.Key
		}
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		k := strings.ToLower(d.Key)
		if _, ok := values[k]; !ok {
			order = append(order, k)
			spelling[k] = d.Key
		}
		if !seen[k] {
			values[k] = nil
			seen[k] = true
		}
		values[k] = append(values[k], d.Value)
	}
	for _, k := range order {
		if !seen[k] {
			values[k] = nil
		}
		b.Set(spelling[k], values[k]...)
	}
}

// Rename sets the block's single pattern to name, keeping the header keyword
// and any trailing comment as written, and quoting name when it needs it.
func (b *Block) Rename(name string) {
	kw := b.Header.Key
	rest := ""
	if _, c, _ := Args(b.Header.Value); c >= 0 {
		rest = " " + b.Header.Value[c:]
	}
	b.Header.Value = Quote(name) + rest
	b.Header.Raw = lineIndent(b.Header.Raw) + kw + " " + b.Header.Value + lineEnding(b.Header.Raw, b.newline())
}

// AppendHost adds a Host block at the end of the file and returns it.
func (f *File) AppendHost(name string, dirs []DirectiveKV) *Block {
	nl := f.newline()
	f.endWithNewline(nl)
	if last := f.lastLine(); last != nil && last.Kind != Blank {
		f.appendLine(Line{Kind: Blank, Raw: nl})
	}
	b := &Block{Kind: HostBlock, Header: Line{Kind: Directive, Raw: "Host " + Quote(name) + nl, Key: "Host", Value: Quote(name)}}
	indent := f.indent()
	for _, d := range dirs {
		b.Body = append(b.Body, directiveLine(indent, "", d.Key, d.Value, nl))
	}
	f.Blocks = append(f.Blocks, b)
	return b
}

// InsertHostAfter adds a Host block right after the block after, separated by
// blank lines like its neighbours. With after not in the file, it appends.
func (f *File) InsertHostAfter(after *Block, name string, dirs []DirectiveKV) *Block {
	i := f.index(after)
	if i < 0 || i == len(f.Blocks)-1 {
		return f.AppendHost(name, dirs)
	}
	nl := f.newline()
	b := &Block{Kind: HostBlock, Header: Line{Kind: Directive, Raw: "Host " + Quote(name) + nl, Key: "Host", Value: Quote(name)}}
	indent := f.indent()
	for _, d := range dirs {
		b.Body = append(b.Body, directiveLine(indent, "", d.Key, d.Value, nl))
	}
	f.Blocks = slices.Insert(f.Blocks, i+1, b)
	f.separate([]int{i + 1})
	return b
}

// Remove deletes a block. When the block was the last one, the blank lines that
// separated it from the previous block go too.
func (f *File) Remove(b *Block) {
	i := f.index(b)
	if i < 0 {
		return
	}
	f.Blocks = append(f.Blocks[:i], f.Blocks[i+1:]...)
	if i == len(f.Blocks) {
		f.trimTrailingBlanks()
	}
}

// Swap exchanges the positions of two blocks, keeping each one separated from
// the next by a blank line.
func (f *File) Swap(a, b *Block) {
	i, j := f.index(a), f.index(b)
	if i < 0 || j < 0 || i == j {
		return
	}
	f.Blocks[i], f.Blocks[j] = f.Blocks[j], f.Blocks[i]
	f.separate([]int{i, j})
}

// Reorder puts the given blocks into the positions they currently occupy, in
// the given order. Blocks not listed stay where they are.
func (f *File) Reorder(blocks []*Block) {
	var pos []int
	for _, b := range blocks {
		if i := f.index(b); i >= 0 {
			pos = append(pos, i)
		}
	}
	slices.Sort(pos)
	for k, i := range pos {
		f.Blocks[i] = blocks[k]
	}
	f.separate(pos)
}

// ReplaceLines makes b hold the header and body lines of src, such as a block
// the user edited as text, converted to the file's line endings. b keeps its
// leading comments and its place.
func (f *File) ReplaceLines(b, src *Block) {
	i := f.index(b)
	if i < 0 {
		return
	}
	nl := f.newline()
	conv := func(l Line) Line {
		l.Raw = strings.TrimRight(l.Raw, "\r\n") + nl
		return l
	}
	b.Kind = src.Kind
	b.Header = conv(src.Header)
	b.Body = b.Body[:0]
	for _, l := range src.Body {
		b.Body = append(b.Body, conv(l))
	}
	f.separate([]int{i})
}

// ---- helpers ----

func (f *File) index(b *Block) int {
	for i, x := range f.Blocks {
		if x == b {
			return i
		}
	}
	return -1
}

// separate keeps the blocks at the given positions, and those just before
// them, ending with a newline and separated from the next block by a blank
// line. Other blocks are left exactly as they are.
func (f *File) separate(pos []int) {
	nl := f.newline()
	touched := map[int]bool{}
	for _, p := range pos {
		touched[p], touched[p-1] = true, true
	}
	last := len(f.Blocks) - 1
	for i, b := range f.Blocks {
		if !touched[i] {
			continue
		}
		if i == last {
			// A block moved to the end may carry a separator it no longer needs.
			f.trimTrailingBlanks()
			f.endWithNewline(nl)
			continue
		}
		l := b.lastLine()
		if !hasNewline(l.Raw) {
			l.Raw += nl
		}
		if l.Kind != Blank {
			b.Body = append(b.Body, Line{Kind: Blank, Raw: nl})
		}
	}
}

func (f *File) trimTrailingBlanks() {
	if n := len(f.Blocks); n > 0 {
		b := f.Blocks[n-1]
		for len(b.Body) > 0 && b.Body[len(b.Body)-1].Kind == Blank {
			b.Body = b.Body[:len(b.Body)-1]
		}
		return
	}
	for len(f.Preamble) > 0 && f.Preamble[len(f.Preamble)-1].Kind == Blank {
		f.Preamble = f.Preamble[:len(f.Preamble)-1]
	}
}

func (b *Block) lastLine() *Line {
	if n := len(b.Body); n > 0 {
		return &b.Body[n-1]
	}
	return &b.Header
}

func (f *File) lastLine() *Line {
	if n := len(f.Blocks); n > 0 {
		return f.Blocks[n-1].lastLine()
	}
	if n := len(f.Preamble); n > 0 {
		return &f.Preamble[n-1]
	}
	return nil
}

func (f *File) appendLine(l Line) {
	if n := len(f.Blocks); n > 0 {
		f.Blocks[n-1].Body = append(f.Blocks[n-1].Body, l)
		return
	}
	f.Preamble = append(f.Preamble, l)
}

func (f *File) endWithNewline(nl string) {
	if last := f.lastLine(); last != nil && !hasNewline(last.Raw) {
		last.Raw += nl
	}
}

// newline returns the file's line ending: "\r\n" when the first terminated
// line uses it, "\n" otherwise.
func (f *File) newline() string {
	for _, l := range f.allLines() {
		if strings.HasSuffix(l.Raw, "\r\n") {
			return "\r\n"
		}
		if strings.HasSuffix(l.Raw, "\n") {
			return "\n"
		}
	}
	return "\n"
}

// indent returns the indentation of the first indented directive under a
// header, or a tab.
func (f *File) indent() string {
	for _, b := range f.Blocks {
		for _, l := range b.Body {
			if l.Kind == Directive {
				return lineIndent(l.Raw)
			}
		}
	}
	return "\t"
}

func (f *File) allLines() []Line {
	out := append([]Line(nil), f.Preamble...)
	for _, b := range f.Blocks {
		out = append(out, b.Leading...)
		out = append(out, b.Header)
		out = append(out, b.Body...)
	}
	return out
}

func (b *Block) indent() string {
	for _, l := range b.Body {
		if l.Kind == Directive {
			return lineIndent(l.Raw)
		}
	}
	return "\t"
}

func (b *Block) newline() string {
	for _, l := range append([]Line{b.Header}, b.Body...) {
		if strings.HasSuffix(l.Raw, "\r\n") {
			return "\r\n"
		}
		if strings.HasSuffix(l.Raw, "\n") {
			return "\n"
		}
	}
	return "\n"
}

func lastDirective(lines []Line) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].Kind == Directive {
			return i
		}
	}
	return -1
}

// directiveLine builds a directive line. keep is the indentation of the line
// it replaces; when empty, indent is used.
func directiveLine(indent, keep, key, value, nl string) Line {
	if keep != "" {
		indent = keep
	}
	return Line{Kind: Directive, Raw: indent + key + " " + value + nl, Key: key, Value: value}
}

func writeLines(b *bytes.Buffer, lines []Line) {
	for _, l := range lines {
		b.WriteString(l.Raw)
	}
}

// splitLines cuts data into lines, each keeping its terminator.
func splitLines(data []byte) []string {
	var out []string
	s := string(data)
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func parseLine(raw string) Line {
	text := strings.TrimRight(raw, "\r\n")
	trimmed := strings.TrimSpace(text)
	switch {
	case trimmed == "":
		return Line{Kind: Blank, Raw: raw}
	case strings.HasPrefix(trimmed, "#"):
		return Line{Kind: Comment, Raw: raw}
	}
	// Key ends at whitespace or '='; the separator is whitespace with at most
	// one '=' in it.
	end := strings.IndexAny(trimmed, " \t=")
	if end < 0 {
		return Line{Kind: Directive, Raw: raw, Key: trimmed}
	}
	key := trimmed[:end]
	rest := strings.TrimLeft(trimmed[end:], " \t")
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimLeft(rest[1:], " \t")
	}
	return Line{Kind: Directive, Raw: raw, Key: key, Value: rest}
}

func headerKind(l Line) (BlockKind, bool) {
	if l.Kind != Directive {
		return 0, false
	}
	switch strings.ToLower(l.Key) {
	case "host":
		return HostBlock, true
	case "match":
		return MatchBlock, true
	}
	return 0, false
}

func lineIndent(raw string) string {
	return raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
}

func lineEnding(raw, def string) string {
	switch {
	case strings.HasSuffix(raw, "\r\n"):
		return "\r\n"
	case strings.HasSuffix(raw, "\n"):
		return "\n"
	}
	return def
}

func hasNewline(raw string) bool { return strings.HasSuffix(raw, "\n") }

// Args splits a directive value into arguments exactly as OpenSSH's
// argv_split does for config files: whitespace separates arguments, single
// or double quotes group them, a backslash escapes a quote, a backslash or
// (outside quotes) a space, and a # at the start of an argument begins a
// comment that runs to the end of the line. comment is the byte offset of
// that #, or -1. ok is false for an unterminated quote.
func Args(v string) (args []string, comment int, ok bool) {
	comment = -1
	i := 0
	for i < len(v) {
		if v[i] == ' ' || v[i] == '\t' {
			i++
			continue
		}
		if v[i] == '#' {
			comment = i
			break
		}
		var arg []byte
		var quote byte
		for ; i < len(v); i++ {
			c := v[i]
			switch {
			case c == '\\':
				if i+1 < len(v) && (v[i+1] == '\'' || v[i+1] == '"' || v[i+1] == '\\' || (quote == 0 && v[i+1] == ' ')) {
					i++
				}
				arg = append(arg, v[i])
				continue
			case quote == 0 && (c == ' ' || c == '\t'):
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
				continue
			case quote != 0 && c == quote:
				quote = 0
				continue
			default:
				arg = append(arg, c)
				continue
			}
			break
		}
		if quote != 0 {
			return args, comment, false
		}
		args = append(args, string(arg))
	}
	return args, comment, true
}

// Quote writes s as one config argument: as it is when that is safe,
// double-quoted otherwise.
func Quote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\#") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// splitArgs returns the words of v, or nothing when v is malformed (an
// unclosed quote): ssh rejects such a line, so redial treats it as matching
// nothing rather than guessing.
func splitArgs(v string) []string {
	args, _, ok := Args(v)
	if !ok {
		return nil
	}
	return args
}

// Matches reports whether the Host block applies to name the way ssh decides
// it: some pattern matches and no negated (!) pattern does. Patterns use *
// and ?; * also matches /, so "Host work/*" covers every host under work.
func (b *Block) Matches(name string) bool {
	if b.Kind != HostBlock {
		return false
	}
	return MatchList(b.Patterns(), name)
}

// MatchList reports whether name matches a Host pattern list the way ssh
// reads one: a negated pattern that matches rules the name out, otherwise
// any matching pattern counts. Matching is exact; callers that follow ssh's
// case rules lower both sides.
func MatchList(patterns []string, name string) bool {
	matched := false
	for _, p := range patterns {
		if neg := strings.HasPrefix(p, "!"); neg {
			if glob(p[1:], name) {
				return false
			}
			continue
		}
		if glob(p, name) {
			matched = true
		}
	}
	return matched
}

// glob matches s against a pattern with * (any run) and ? (one character).
func glob(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	pi, ti := 0, 0
	star, mark := -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
