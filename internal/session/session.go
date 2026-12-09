// Package session is the folder tree redial shows, built on a sessions file.
//
// A host's folder is the path prefix of its Host name: "Host a/b/web" is host
// "web" in folder "a/b". Every change edits the underlying sshconfig.File and
// rebuilds the tree from it, so the file stays the single source of truth.
package session

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/taypo/redial/internal/atomicfile"
	"github.com/taypo/redial/internal/sshconfig"
)

// Node is a folder or a host in the tree.
type Node struct {
	Name     string
	Parent   *Node
	Children []*Node          // folders only
	Block    *sshconfig.Block // hosts only
	ReadOnly bool             // from a file redial does not edit
}

// IsFolder reports whether n is a folder.
func (n *Node) IsFolder() bool { return n.Block == nil }

// Path returns the node's full path, e.g. "a/b/web". The root's path is "".
func (n *Node) Path() string {
	if n.Parent == nil {
		return ""
	}
	if p := n.Parent.Path(); p != "" {
		return p + "/" + n.Name
	}
	return n.Name
}

// Hosts returns every host under n, in tree order.
func (n *Node) Hosts() []*Node {
	if !n.IsFolder() {
		return []*Node{n}
	}
	var out []*Node
	for _, c := range n.Children {
		out = append(out, c.Hosts()...)
	}
	return out
}

func (n *Node) child(name string, folder bool) *Node {
	for _, c := range n.Children {
		if c.Name == name && c.IsFolder() == folder {
			return c
		}
	}
	return nil
}

// Sessions is a sessions file and the tree built from it.
type Sessions struct {
	Path string
	File *sshconfig.File
	Root *Node
	// Check, when set, runs under the lock before every save; an error
	// stops the save. Sync uses it to refuse writing through a sessions
	// file the remote turned into a link.
	Check func() error

	emptyFolders []string
	external     []External
	skipped      int
	disk         []byte // the file's content when last read or written
	diskExists   bool
	// savedEmpty is emptyFolders as of the last save, load or reload, for
	// Rollback.
	savedEmpty []string
}

// ErrChanged means the sessions file changed on disk since it was read, for
// example by another redial or by sync; saving would overwrite that change.
var ErrChanged = errors.New("the sessions file changed on disk")

// External is a host from a file redial does not edit, shown read-only.
type External struct {
	Name  string
	Block *sshconfig.Block
}

// ExternalFolder is the name of the read-only folder that holds hosts from
// ~/.ssh/config. It has a space, which a redial name cannot, so it never
// collides with a user's folder.
const ExternalFolder = "ssh config"

// Load reads the sessions file at path. A missing file is an empty one.
func Load(path string) (*Sessions, error) {
	data, exists, err := readFile(path)
	if err != nil {
		return nil, err
	}
	s := &Sessions{Path: path, File: sshconfig.Parse(data), disk: data, diskExists: exists}
	s.rebuild()
	return s, nil
}

// readFile reads path, telling a missing file (no error, exists false) from
// one that cannot be read (an error).
func readFile(path string) (data []byte, exists bool, err error) {
	data, err = os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// Save writes the sessions file atomically. It returns ErrChanged, writing
// nothing, when the file changed on disk since it was read. Every redial
// takes the same lock around the check and the write.
func (s *Sessions) Save() error {
	unlock, err := lock(s.Path)
	if err != nil {
		return err
	}
	defer unlock()
	if s.Check != nil {
		if err := s.Check(); err != nil {
			return err
		}
	}
	changed, err := s.changedOnDisk()
	if err != nil {
		return err
	}
	if changed {
		return ErrChanged
	}
	data := s.File.Bytes()
	if err := atomicfile.Write(s.Path, data, 0o600); err != nil {
		return err
	}
	s.disk, s.diskExists = data, true
	s.savedEmpty = append([]string(nil), s.emptyFolders...)
	return nil
}

// ChangedOnDisk reports whether the file differs from what was last read or
// written. A file that cannot be read counts as changed.
func (s *Sessions) ChangedOnDisk() bool {
	changed, err := s.changedOnDisk()
	return changed || err != nil
}

func (s *Sessions) changedOnDisk() (bool, error) {
	data, exists, err := readFile(s.Path)
	if err != nil {
		return false, err
	}
	return exists != s.diskExists || !bytes.Equal(data, s.disk), nil
}

// Reload reads the file again, dropping unsaved changes. Empty folders and
// external hosts are kept.
func (s *Sessions) Reload() error {
	data, exists, err := readFile(s.Path)
	if err != nil {
		return err
	}
	s.File, s.disk, s.diskExists = sshconfig.Parse(data), data, exists
	s.rebuild()
	s.savedEmpty = append([]string(nil), s.emptyFolders...)
	return nil
}

// Copy returns a detached copy of the sessions as they are in memory, for
// trying changes out: nodes of s stay valid whatever is done to the copy.
func (s *Sessions) Copy() *Sessions {
	c := &Sessions{Path: s.Path, File: sshconfig.Parse(s.File.Bytes()), disk: s.disk, diskExists: s.diskExists,
		emptyFolders: append([]string(nil), s.emptyFolders...), savedEmpty: append([]string(nil), s.savedEmpty...)}
	c.rebuild()
	return c
}

// Rollback drops unsaved changes by going back to the file as it was last
// read or written, without reading it again: it works even when the file
// cannot be read, so a change whose save failed never rides along with a
// later save.
func (s *Sessions) Rollback() {
	s.File = sshconfig.Parse(s.disk)
	s.emptyFolders = append([]string(nil), s.savedEmpty...)
	s.rebuild()
}

// Skipped is the number of Host blocks that are not wildcards but are not
// shown: several names on one Host line, a name with an empty folder, or a
// name defined twice. They stay in the file untouched.
func (s *Sessions) Skipped() int { return s.skipped }

// Folders returns the paths of every folder in the tree.
func (s *Sessions) Folders() []string {
	var out []string
	var walk func(n *Node)
	walk = func(n *Node) {
		for _, c := range n.Children {
			if c.IsFolder() && !c.ReadOnly {
				out = append(out, c.Path())
				walk(c)
			}
		}
	}
	walk(s.Root)
	return out
}

// SetEmptyFolders sets folders that have no host yet. They are shown in the
// tree but not written to the file; the caller keeps them (in state.json).
// A folder that gets a host stops being empty.
func (s *Sessions) SetEmptyFolders(paths []string) {
	s.emptyFolders = append([]string(nil), paths...)
	s.savedEmpty = append([]string(nil), paths...)
	s.rebuild()
}

// SetExternal sets the hosts shown read-only in ExternalFolder.
func (s *Sessions) SetExternal(hosts []External) {
	s.external = append([]External(nil), hosts...)
	s.rebuild()
}

// EmptyFolders returns the folders that are shown but hold no host.
func (s *Sessions) EmptyFolders() []string {
	var out []string
	for _, p := range s.emptyFolders {
		if n := s.Find(p); n != nil && n.IsFolder() && len(n.Hosts()) == 0 {
			out = append(out, p)
		}
	}
	return out
}

// Find returns the node at path, or nil. "" is the root.
func (s *Sessions) Find(path string) *Node {
	n := s.Root
	if path == "" {
		return n
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		last := i == len(parts)-1
		next := n.child(p, true)
		if last && next == nil {
			next = n.child(p, false)
		}
		if next == nil {
			return nil
		}
		n = next
	}
	return n
}

// FindHost returns the host at path, or nil; unlike Find it never returns a
// folder, even when a folder has the same path.
func (s *Sessions) FindHost(path string) *Node {
	i := strings.LastIndex(path, "/")
	parent := s.Root
	if i >= 0 {
		parent = s.FindFolder(path[:i])
	}
	if parent == nil {
		return nil
	}
	return parent.child(path[i+1:], false)
}

// FindFolder returns the folder at path, or nil. "" is the root.
func (s *Sessions) FindFolder(path string) *Node {
	n := s.Root
	if path == "" {
		return n
	}
	for _, p := range strings.Split(path, "/") {
		if n = n.child(p, true); n == nil {
			return nil
		}
	}
	return n
}

// ValidateName checks a full host or folder path.
func ValidateName(path string) error {
	switch {
	case path == "":
		return errors.New("name is empty")
	case strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/"):
		return errors.New("name cannot start or end with /")
	case strings.Contains(path, "//"):
		return errors.New("name has an empty folder")
	case strings.HasPrefix(path, "-"):
		return errors.New("name cannot start with -")
	case strings.ContainsAny(path, " \t\r\n\"*?!@,#=\\"):
		return errors.New(`name cannot contain spaces or any of " * ? ! @ , # = \`)
	}
	return nil
}

// Inherited is a directive a host gets from a wildcard block, such as a
// folder's "Host work/*" settings.
type Inherited struct {
	sshconfig.DirectiveKV
	From       string // the block's Host patterns, e.g. "work/*"
	Overridden bool   // the host, or an earlier block, already sets this key
}

// multiValued keys add up across blocks instead of the first value winning.
var multiValued = map[string]bool{
	"localforward": true, "remoteforward": true, "dynamicforward": true,
	"identityfile": true, "certificatefile": true, "sendenv": true,
}

// Options returns what ssh gets for a host: its own directives, then those
// of every other Host block in the file that matches its name, in file
// order. ssh keeps the first value of a key, so the host's own settings win
// over its folders'. Read-only hosts get only their own block.
func (s *Sessions) Options(n *Node) []sshconfig.DirectiveKV {
	if n.Block == nil {
		return nil
	}
	var out []sshconfig.DirectiveKV
	for _, d := range n.Block.Directives() {
		if commandLine(d.Key) {
			out = append(out, d)
		}
	}
	if n.ReadOnly {
		return out
	}
	// Values the host already sets are left out rather than passed after
	// it: ssh would ignore most of them, but not all (ForwardAgent keeps a
	// socket path from a later value).
	for _, in := range s.Inherited(n) {
		if !in.Overridden {
			out = append(out, in.DirectiveKV)
		}
	}
	return out
}

// commandLine reports whether a directive can be given with ssh -o. Include
// names files and only works inside a config file.
func commandLine(key string) bool {
	switch strings.ToLower(key) {
	case "include", "host", "match":
		return false
	}
	return true
}

// MatchBlocks is the number of Match blocks in the sessions file. redial
// cannot evaluate their conditions, so they do not apply when it connects.
func (s *Sessions) MatchBlocks() int {
	n := 0
	for _, b := range s.File.Blocks {
		if b.Kind == sshconfig.MatchBlock {
			n++
		}
	}
	return n
}

// TopLevel is the number of options above the first Host line. ssh would
// apply them to every host when it reads the file; redial passes only Host
// blocks' options, so the TUI points them out.
func (s *Sessions) TopLevel() int {
	n := 0
	for _, l := range s.File.Preamble {
		if l.Kind == sshconfig.Directive {
			n++
		}
	}
	return n
}

// Inherited returns the directives a host gets from matching wildcard
// blocks, marking those its own block or an earlier block already sets. The
// nearest folder comes first: for work/azure/ci-1, "Host work/azure/*" wins
// over "Host work/*", whatever their order in the file; other matching
// blocks such as "Host *" follow in file order.
func (s *Sessions) Inherited(n *Node) []Inherited {
	if n.Block == nil || n.ReadOnly {
		return nil
	}
	set := map[string]bool{}
	for _, d := range n.Block.Directives() {
		set[strings.ToLower(d.Key)] = true
	}
	var out []Inherited
	for _, b := range s.inheritFrom(n.Path(), n.Block) {
		for _, d := range b.Directives() {
			if !commandLine(d.Key) {
				continue
			}
			k := strings.ToLower(d.Key)
			out = append(out, Inherited{DirectiveKV: d, From: strings.Join(b.Patterns(), " "), Overridden: set[k] && !multiValued[k]})
		}
		for _, d := range b.Directives() {
			set[strings.ToLower(d.Key)] = true
		}
	}
	return out
}

// inheritFrom lists the blocks a host at name, with block own, takes
// defaults from: the nearest folder first, then the other matching wildcard
// blocks in file order.
func (s *Sessions) inheritFrom(name string, own *sshconfig.Block) []*sshconfig.Block {
	var order []*sshconfig.Block
	used := map[*sshconfig.Block]bool{}
	for p := parentPath(name); p != ""; p = parentPath(p) {
		if b := s.FolderSettings(p); b != nil {
			order = append(order, b)
			used[b] = true
		}
	}
	for _, b := range s.File.Hosts() {
		if used[b] || b == own || !b.Matches(name) {
			continue
		}
		if _, single := b.Name(); single {
			continue // another concrete host, e.g. a duplicate name
		}
		order = append(order, b)
	}
	return order
}

// InheritedAt returns what a new host at path would take from folder
// defaults and other wildcard blocks, in the order redial passes it.
func (s *Sessions) InheritedAt(path string) []sshconfig.DirectiveKV {
	var out []sshconfig.DirectiveKV
	for _, b := range s.inheritFrom(path, nil) {
		for _, d := range b.Directives() {
			if commandLine(d.Key) {
				out = append(out, d)
			}
		}
	}
	return out
}

func parentPath(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

// FolderSettings returns the block holding a folder's settings, "Host
// folder/*", or nil.
func (s *Sessions) FolderSettings(path string) *sshconfig.Block {
	want := path + "/*"
	for _, b := range s.File.Hosts() {
		if p := b.Patterns(); len(p) == 1 && strings.Trim(p[0], `"`) == want {
			return b
		}
	}
	return nil
}

// SetFolderSettings makes the folder's "Host folder/*" block hold dirs:
// it is added at the end of the file when missing, and removed when dirs is
// empty.
func (s *Sessions) SetFolderSettings(n *Node, dirs []sshconfig.DirectiveKV) error {
	if err := s.writable(n, true); err != nil {
		return err
	}
	if !n.IsFolder() {
		return errors.New("not a folder")
	}
	var existing []sshconfig.DirectiveKV
	if b := s.FolderSettings(n.Path()); b != nil {
		existing = b.Directives()
	}
	if err := checkChanged(existing, dirs); err != nil {
		return err
	}
	b := s.FolderSettings(n.Path())
	switch {
	case b == nil && len(dirs) > 0:
		s.File.AppendHost(n.Path()+"/*", dirs)
	case b != nil && len(dirs) == 0:
		s.File.Remove(b)
	case b != nil:
		b.SetDirectives(dirs)
	}
	s.rebuild()
	return nil
}

// folderBlocks returns the settings blocks of a folder and its subfolders.
func (s *Sessions) folderBlocks(path string) []*sshconfig.Block {
	var out []*sshconfig.Block
	for _, b := range s.File.Hosts() {
		p := b.Patterns()
		if len(p) != 1 {
			continue
		}
		v := strings.Trim(p[0], `"`)
		if strings.HasPrefix(v, path+"/") && strings.HasSuffix(v, "/*") && !strings.ContainsAny(strings.TrimSuffix(v, "/*"), "*?!") {
			out = append(out, b)
		}
	}
	return out
}

// blocksOf returns the Host blocks of a host, or of every host under a
// folder, in file order. A duplicate name is not in the tree (ssh uses the
// first block), but it goes with its host: left behind, it would come back
// after a removal or keep the old folder after a rename.
func (s *Sessions) blocksOf(n *Node) []*sshconfig.Block {
	path := n.Path()
	var out []*sshconfig.Block
	for _, b := range s.File.Hosts() {
		name, ok := b.Name()
		if !ok || !treeName(name) {
			continue
		}
		if n.IsFolder() && strings.HasPrefix(name, path+"/") || !n.IsFolder() && name == path {
			out = append(out, b)
		}
	}
	return out
}

// treeName reports whether an existing Host name can be placed in the tree.
// It is looser than ValidateName: a file written by redial 0.x may hold
// names with characters new names cannot have, and they are still shown.
func treeName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "/") && !strings.HasSuffix(name, "/") && !strings.Contains(name, "//")
}

// AddHost adds a host at path (folders included) with the given directives.
func (s *Sessions) AddHost(path string, dirs []sshconfig.DirectiveKV) (*Node, error) {
	if err := s.checkFree(path); err != nil {
		return nil, err
	}
	if err := CheckDirectives(dirs); err != nil {
		return nil, err
	}
	s.File.AppendHost(path, dirs)
	s.rebuild()
	return s.Find(path), nil
}

// AddHostAfter adds a host like AddHost, but right after the host after when
// both are in the same folder, so a duplicate sits next to its original.
func (s *Sessions) AddHostAfter(path string, dirs []sshconfig.DirectiveKV, after *Node) (*Node, error) {
	if after == nil || after.ReadOnly || after.IsFolder() || parentOf(path) != parentOf(after.Path()) {
		return s.AddHost(path, dirs)
	}
	if err := s.checkFree(path); err != nil {
		return nil, err
	}
	if err := CheckDirectives(dirs); err != nil {
		return nil, err
	}
	s.File.InsertHostAfter(after.Block, path, dirs)
	s.rebuild()
	return s.Find(path), nil
}

// CheckDirectives refuses directives that would not stay one line of the
// block they are written into: keys that are not ssh keywords, block
// keywords (Host, Match, Include would start or splice another block), and
// values that are empty or hold a line break.
func CheckDirectives(dirs []sshconfig.DirectiveKV) error {
	for _, d := range dirs {
		if d.Key == "" {
			return errors.New("an option has no name")
		}
		for _, r := range d.Key {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
				return fmt.Errorf("%q is not an ssh option name", d.Key)
			}
		}
		switch strings.ToLower(d.Key) {
		case "host", "match", "include":
			return fmt.Errorf("%s cannot be set as an option", d.Key)
		}
		if strings.TrimSpace(d.Value) == "" {
			return fmt.Errorf("%s has no value", d.Key)
		}
		if strings.ContainsAny(d.Value, "\r\n\x00") {
			return fmt.Errorf("%s: a value must be one line", d.Key)
		}
	}
	return nil
}

// checkChanged runs CheckDirectives on the directives that are new or
// changed compared with existing, so a line the file already had (such as a
// valid Include in a host block) never blocks an unrelated edit.
func checkChanged(existing, dirs []sshconfig.DirectiveKV) error {
	had := map[string]int{}
	for _, d := range existing {
		had[strings.ToLower(d.Key)+"\x00"+d.Value]++
	}
	var fresh []sshconfig.DirectiveKV
	for _, d := range dirs {
		k := strings.ToLower(d.Key) + "\x00" + d.Value
		if had[k] > 0 {
			had[k]--
			continue
		}
		fresh = append(fresh, d)
	}
	return CheckDirectives(fresh)
}

func parentOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return ""
}

// EditHost renames the host to path and sets its directives.
func (s *Sessions) EditHost(n *Node, path string, dirs []sshconfig.DirectiveKV) (*Node, error) {
	if err := s.writable(n, false); err != nil {
		return nil, err
	}
	if err := checkChanged(n.Block.Directives(), dirs); err != nil {
		return nil, err
	}
	if path != n.Path() {
		if err := s.checkFree(path); err != nil {
			return nil, err
		}
		// Hidden duplicates of the name go along, or they would come back
		// under the old name.
		for _, b := range s.blocksOf(n) {
			b.Rename(path)
		}
	}
	n.Block.SetDirectives(dirs)
	s.rebuild()
	return s.Find(path), nil
}

// Remove deletes a host, or a folder with every host under it.
func (s *Sessions) Remove(n *Node) error {
	if err := s.writable(n, true); err != nil {
		return err
	}
	for _, b := range s.blocksOf(n) {
		s.File.Remove(b)
	}
	if n.IsFolder() {
		for _, b := range s.folderBlocks(n.Path()) {
			s.File.Remove(b)
		}
		prefix := n.Path()
		var keep []string
		for _, p := range s.emptyFolders {
			if p != prefix && !strings.HasPrefix(p, prefix+"/") {
				keep = append(keep, p)
			}
		}
		s.emptyFolders = keep
	}
	s.rebuild()
	return nil
}

// RenameFolder moves the folder to path, renaming every host under it.
func (s *Sessions) RenameFolder(n *Node, path string) (*Node, error) {
	if err := s.writable(n, true); err != nil {
		return nil, err
	}
	if !n.IsFolder() {
		return nil, errors.New("not a folder")
	}
	old := n.Path()
	if path == old {
		return n, nil
	}
	if err := s.checkFree(path); err != nil {
		return nil, err
	}
	if strings.HasPrefix(path, old+"/") {
		return nil, errors.New("a folder cannot be moved into itself")
	}
	if s.FolderSettings(path) != nil || len(s.folderBlocks(path)) > 0 {
		// The folder has no host, so it is not in the tree, but its
		// settings would merge with the renamed folder's.
		return nil, fmt.Errorf("settings for %s already exist (Host %s/*)", path, path)
	}
	for _, b := range s.folderBlocks(old) {
		// The parsed pattern, not the raw header: a trailing comment or
		// quotes stay where Rename keeps them.
		if p := b.Patterns(); len(p) == 1 {
			b.Rename(path + strings.TrimPrefix(p[0], old))
		}
	}
	for _, b := range s.blocksOf(n) {
		name, _ := b.Name()
		b.Rename(path + strings.TrimPrefix(name, old))
	}
	for i, p := range s.emptyFolders {
		if p == old || strings.HasPrefix(p, old+"/") {
			s.emptyFolders[i] = path + strings.TrimPrefix(p, old)
		}
	}
	s.rebuild()
	return s.Find(path), nil
}

// Move moves a node up (delta -1) or down (delta 1) among its siblings.
// Only the blocks of the two nodes that trade places move in the file. It
// reports whether anything moved: a folder with no host yet has no place in
// the file, so it neither moves nor is moved past.
func (s *Sessions) Move(n *Node, delta int) bool {
	if n.ReadOnly || n.Parent == nil {
		return false
	}
	sib := n.Parent.Children
	i := indexOf(sib, n)
	j := i + delta
	if j < 0 || j >= len(sib) || sib[j].ReadOnly || len(n.Hosts()) == 0 || len(sib[j].Hosts()) == 0 {
		return false
	}
	first, second := sib[min(i, j)], sib[max(i, j)]
	// After the move, second comes first.
	var blocks []*sshconfig.Block
	for _, h := range append(second.Hosts(), first.Hosts()...) {
		blocks = append(blocks, h.Block)
	}
	s.File.Reorder(blocks)
	s.rebuild()
	return true
}

// AddFolder adds an empty folder at path.
func (s *Sessions) AddFolder(path string) (*Node, error) {
	if err := s.checkFree(path); err != nil {
		return nil, err
	}
	s.emptyFolders = append(s.emptyFolders, path)
	s.rebuild()
	return s.Find(path), nil
}

func (s *Sessions) checkFree(path string) error {
	if err := ValidateName(path); err != nil {
		return err
	}
	if s.Find(path) != nil {
		return fmt.Errorf("%s already exists", path)
	}
	// A host cannot sit where a folder is needed: "a" host blocks "a/b".
	parts := strings.Split(path, "/")
	for i := 1; i < len(parts); i++ {
		if n := s.Find(strings.Join(parts[:i], "/")); n != nil && !n.IsFolder() {
			return fmt.Errorf("%s is a host, not a folder", n.Path())
		}
	}
	return nil
}

func (s *Sessions) writable(n *Node, allowFolder bool) error {
	switch {
	case n == nil || n.Parent == nil:
		return errors.New("nothing selected")
	case n.ReadOnly:
		return errors.New("read-only: edit ~/.ssh/config instead")
	case n.IsFolder() && !allowFolder:
		return errors.New("not a host")
	}
	return nil
}

func (s *Sessions) rebuild() {
	root := &Node{}
	s.skipped = 0
	for _, b := range s.File.Hosts() {
		name, ok := b.Name()
		if !ok || !treeName(name) {
			// Kept in the file, not shown. Wildcard blocks such as Host *
			// are meant for every host and are not counted.
			if !strings.ContainsAny(b.Header.Value, "*?!") {
				s.skipped++
			}
			continue
		}
		parts := strings.Split(name, "/")
		parent := root
		for _, p := range parts[:len(parts)-1] {
			parent = ensureFolder(parent, p)
		}
		leaf := parts[len(parts)-1]
		if parent.child(leaf, false) != nil {
			s.skipped++
			continue // duplicate Host: ssh uses the first one, so do we
		}
		parent.Children = append(parent.Children, &Node{Name: leaf, Parent: parent, Block: b})
	}
	for _, p := range s.emptyFolders {
		parent := root
		for _, part := range strings.Split(p, "/") {
			if parent.child(part, false) != nil {
				break
			}
			parent = ensureFolder(parent, part)
		}
	}
	if len(s.external) > 0 {
		ext := &Node{Name: ExternalFolder, Parent: root, ReadOnly: true}
		for _, h := range s.external {
			ext.Children = append(ext.Children, &Node{Name: h.Name, Parent: ext, Block: h.Block, ReadOnly: true})
		}
		root.Children = append(root.Children, ext)
	}
	s.Root = root
}

func ensureFolder(parent *Node, name string) *Node {
	if f := parent.child(name, true); f != nil {
		return f
	}
	f := &Node{Name: name, Parent: parent}
	parent.Children = append(parent.Children, f)
	return f
}

func indexOf(nodes []*Node, n *Node) int {
	for i, x := range nodes {
		if x == n {
			return i
		}
	}
	return -1
}

// ReplaceHost makes the host's block the given one, a block the user edited
// as text: its header (the name, which may move the host) and every line
// under it, comments and order included.
func (s *Sessions) ReplaceHost(n *Node, src *sshconfig.Block) (*Node, error) {
	if err := s.writable(n, false); err != nil {
		return nil, err
	}
	name, ok := src.Name()
	if !ok {
		return nil, errors.New("the Host line must name exactly one host")
	}
	if name != n.Path() {
		if err := s.checkFree(name); err != nil {
			return nil, err
		}
	}
	if src.Get("HostName") == "" {
		return nil, errors.New("HostName is required")
	}
	if name != n.Path() {
		// Hidden duplicates of the old name go along, as in EditHost.
		for _, b := range s.blocksOf(n) {
			if b != n.Block {
				b.Rename(name)
			}
		}
	}
	s.File.ReplaceLines(n.Block, src)
	s.rebuild()
	return s.FindHost(name), nil
}

// Address renders where a host connects to, its folders' settings included:
// user@host, with :port when the port is not 22. A ~/.ssh/config host
// without HostName connects to its alias, so the alias is shown.
func (s *Sessions) Address(n *Node) string {
	if n.Block == nil {
		return ""
	}
	get := func(key string) string {
		for _, d := range s.Options(n) {
			if strings.EqualFold(d.Key, key) {
				if args, _, ok := sshconfig.Args(d.Value); ok && len(args) == 1 {
					return args[0]
				}
				return d.Value
			}
		}
		return ""
	}
	host := get("HostName")
	if host == "" && n.ReadOnly {
		host = n.Name
	}
	if host == "" {
		return ""
	}
	if user := get("User"); user != "" {
		host = user + "@" + host
	}
	if port := get("Port"); port != "" && port != "22" {
		host += ":" + port
	}
	return host
}
