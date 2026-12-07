package sshconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRoundTripGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.conf")
	if err != nil || len(files) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			in, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if out := Parse(in).Bytes(); string(out) != string(in) {
				t.Fatalf("round trip changed the file\n--- in\n%q\n--- out\n%q", in, out)
			}
		})
	}
}

func TestRoundTripCRLF(t *testing.T) {
	in := "# c\r\nHost a\r\n\tHostName x\r\n\r\nHost b\r\n\tUser y"
	if out := string(Parse([]byte(in)).Bytes()); out != in {
		t.Fatalf("got %q", out)
	}
}

func FuzzRoundTrip(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.conf")
	for _, p := range files {
		b, _ := os.ReadFile(p)
		f.Add(b)
	}
	f.Add([]byte("Host a\r\n\tHostName x"))
	f.Add([]byte("#c\nHost\n=\n  \t\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		if out := Parse(in).Bytes(); string(out) != string(in) {
			t.Fatalf("round trip changed %q into %q", in, out)
		}
	})
}

func readFixture(t *testing.T, name string) *File {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return Parse(b)
}

func TestParseStructure(t *testing.T) {
	f := readFixture(t, "mixed.conf")

	if got := len(f.Preamble); got != 3 {
		t.Errorf("preamble has %d lines, want 3", got)
	}
	if got := len(f.Blocks); got != 5 {
		t.Fatalf("got %d blocks, want 5", got)
	}

	var names []string
	for _, b := range f.Hosts() {
		if n, ok := b.Name(); ok {
			names = append(names, n)
		}
	}
	if want := []string{"prod/bastion", "no/newline"}; !reflect.DeepEqual(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}

	bastion := f.Find("prod/bastion")
	if len(bastion.Leading) != 2 {
		t.Errorf("bastion has %d leading comments, want 2", len(bastion.Leading))
	}
	if got := bastion.Get("hostname"); got != "bastion.example.com" {
		t.Errorf("HostName = %q", got)
	}
	if got := bastion.Get("USER"); got != "deploy" {
		t.Errorf("User = %q", got)
	}
	if got := bastion.Get("ProxyJump"); got != `"jump host"` {
		t.Errorf("ProxyJump = %q", got)
	}
	if got := bastion.GetAll("LocalForward"); !reflect.DeepEqual(got, []string{"5432 db:5432", "6379 cache:6379"}) {
		t.Errorf("LocalForward = %v", got)
	}

	if got := f.Blocks[1].Patterns(); !reflect.DeepEqual(got, []string{"web", "db"}) {
		t.Errorf("patterns = %v", got)
	}
	if f.Blocks[3].Kind != MatchBlock {
		t.Errorf("block 3 should be a Match block")
	}

	nl := f.Find("no/newline")
	if len(nl.Leading) != 0 {
		t.Errorf("a blank line separates the trailing comment from no/newline; it must not be leading")
	}
	if got := nl.Get("Port"); got != "2222" {
		t.Errorf("Port = %q", got)
	}
	if got := nl.Get("SetEnv"); got != `FOO="a b"` {
		t.Errorf("SetEnv = %q", got)
	}
}

func TestSet(t *testing.T) {
	in := "Host a\n" +
		"    HostName old\n" +
		"    # keep me\n" +
		"    User u\n" +
		"\n" +
		"Host b\n" +
		"\tHostName b\n"
	tests := []struct {
		name   string
		key    string
		values []string
		want   string
	}{
		{"change in place", "hostname", []string{"new"}, "Host a\n    HostName new\n    # keep me\n    User u\n\nHost b\n\tHostName b\n"},
		{"same value keeps line", "HostName", []string{"old"}, in},
		{"remove", "User", nil, "Host a\n    HostName old\n    # keep me\n\nHost b\n\tHostName b\n"},
		{"add after last directive", "Port", []string{"22"}, "Host a\n    HostName old\n    # keep me\n    User u\n    Port 22\n\nHost b\n\tHostName b\n"},
		{"repeated", "LocalForward", []string{"1 a:1", "2 b:2"}, "Host a\n    HostName old\n    # keep me\n    User u\n    LocalForward 1 a:1\n    LocalForward 2 b:2\n\nHost b\n\tHostName b\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := Parse([]byte(in))
			f.Find("a").Set(tt.key, tt.values...)
			if got := string(f.Bytes()); got != tt.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestSetShrinksRepeated(t *testing.T) {
	f := Parse([]byte("Host a\n\tLocalForward 1 a:1\n\tLocalForward 2 b:2\n\tLocalForward 3 c:3\n"))
	f.Find("a").Set("LocalForward", "1 a:1", "9 z:9")
	want := "Host a\n\tLocalForward 1 a:1\n\tLocalForward 9 z:9\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestSetOnLastLineWithoutNewline(t *testing.T) {
	f := Parse([]byte("Host a\n\tHostName x"))
	f.Find("a").Set("User", "u")
	if got, want := string(f.Bytes()), "Host a\n\tHostName x\n\tUser u\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	f = Parse([]byte("Host a"))
	f.Find("a").Set("User", "u")
	if got, want := string(f.Bytes()), "Host a\n\tUser u\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSetKeepsCRLF(t *testing.T) {
	f := Parse([]byte("Host a\r\n\tHostName x\r\n"))
	f.Find("a").Set("HostName", "y")
	f.Find("a").Set("User", "u")
	if got, want := string(f.Bytes()), "Host a\r\n\tHostName y\r\n\tUser u\r\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSetDirectives(t *testing.T) {
	f := Parse([]byte("Host a\n\tHostName x\n\tUser u\n\tProxyJump j\n"))
	f.Find("a").SetDirectives([]DirectiveKV{
		{"HostName", "y"},
		{"ProxyJump", "j"},
		{"Port", "2222"},
		{"LocalForward", "1 a:1"},
		{"LocalForward", "2 b:2"},
	})
	want := "Host a\n\tHostName y\n\tProxyJump j\n\tPort 2222\n\tLocalForward 1 a:1\n\tLocalForward 2 b:2\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRename(t *testing.T) {
	f := Parse([]byte("  host old/name\r\n\tHostName x\r\n"))
	f.Find("old/name").Rename("new/name")
	if got, want := string(f.Bytes()), "  host new/name\r\n\tHostName x\r\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if f.Find("new/name") == nil {
		t.Fatal("renamed block not found")
	}
}

func TestAppendHost(t *testing.T) {
	dirs := []DirectiveKV{{"HostName", "h"}, {"User", "u"}}
	tests := []struct {
		name, in, want string
	}{
		{"empty", "", "Host n\n\tHostName h\n\tUser u\n"},
		{"after block", "Host a\n\tHostName x\n", "Host a\n\tHostName x\n\nHost n\n\tHostName h\n\tUser u\n"},
		{"after blank", "Host a\n\tHostName x\n\n", "Host a\n\tHostName x\n\nHost n\n\tHostName h\n\tUser u\n"},
		{"no final newline", "Host a\n\tHostName x", "Host a\n\tHostName x\n\nHost n\n\tHostName h\n\tUser u\n"},
		{"space indent", "Host a\n  HostName x\n", "Host a\n  HostName x\n\nHost n\n  HostName h\n  User u\n"},
		{"crlf", "Host a\r\n\tHostName x\r\n", "Host a\r\n\tHostName x\r\n\r\nHost n\r\n\tHostName h\r\n\tUser u\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := Parse([]byte(tt.in))
			f.AppendHost("n", dirs)
			if got := string(f.Bytes()); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	in := "Host a\n\tHostName 1\n\n# about b\nHost b\n\tHostName 2\n\nHost c\n\tHostName 3\n"
	tests := []struct{ name, host, want string }{
		{"first", "a", "# about b\nHost b\n\tHostName 2\n\nHost c\n\tHostName 3\n"},
		{"middle takes its comment", "b", "Host a\n\tHostName 1\n\nHost c\n\tHostName 3\n"},
		{"last drops separator", "c", "Host a\n\tHostName 1\n\n# about b\nHost b\n\tHostName 2\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := Parse([]byte(in))
			f.Remove(f.Find(tt.host))
			if got := string(f.Bytes()); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSwap(t *testing.T) {
	f := Parse([]byte("Host a\n\tHostName 1\n\n# about b\nHost b\n\tHostName 2"))
	f.Swap(f.Find("a"), f.Find("b"))
	want := "# about b\nHost b\n\tHostName 2\n\nHost a\n\tHostName 1\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestReorder(t *testing.T) {
	// Only a and c are reordered; the Match block between them stays put.
	f := Parse([]byte("Host a\n\tHostName 1\n\nMatch all\n\tUser m\n\nHost c\n\tHostName 3\n"))
	f.Reorder([]*Block{f.Find("c"), f.Find("a")})
	want := "Host c\n\tHostName 3\n\nMatch all\n\tUser m\n\nHost a\n\tHostName 1\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNameRejectsPatterns(t *testing.T) {
	for _, h := range []string{"Host *", "Host a b", "Host !a", "Host a?"} {
		f := Parse([]byte(h + "\n"))
		if _, ok := f.Blocks[0].Name(); ok {
			t.Errorf("%q should not have a name", h)
		}
	}
	f := Parse([]byte(`Host "quoted/name"` + "\n"))
	if n, ok := f.Blocks[0].Name(); !ok || n != "quoted/name" {
		t.Errorf("quoted name = %q, %v", n, ok)
	}
}

func TestPythonFixtureHosts(t *testing.T) {
	f := readFixture(t, "python.conf")
	var got []string
	for _, b := range f.Hosts() {
		n, _ := b.Name()
		got = append(got, n+"="+b.Get("HostName"))
	}
	want := "home/laptop=192.168.1.10 acme/azure/ci-1=10.0.0.4 vps/backup=192.0.2.34"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
}

func TestMatches(t *testing.T) {
	tests := []struct {
		header, name string
		want         bool
	}{
		{"Host *", "anything/at/all", true},
		{"Host work/*", "work/azure/ci-1", true},
		{"Host work/*", "work", false},
		{"Host work/*", "home/x", false},
		{"Host work/azure/ci-?", "work/azure/ci-1", true},
		{"Host work/azure/ci-?", "work/azure/ci-10", false},
		{"Host * !home/*", "home/nas", false},
		{"Host * !home/*", "work/x", true},
		{"Host a b", "b", true},
		{`Host "work/*"`, "work/x", true},
		{"Host exact", "exact", true},
		{"Host *.example.com", "web.example.com", true},
		{"Host *a*b*", "xxaxxbxx", true},
		{"Host *a*b", "ab", true},
		{"Host *a*b", "ba", false},
	}
	for _, tt := range tests {
		b := Parse([]byte(tt.header + "\n")).Blocks[0]
		if got := b.Matches(tt.name); got != tt.want {
			t.Errorf("%q matching %q = %v, want %v", tt.header, tt.name, got, tt.want)
		}
	}
	if Parse([]byte("Match all\n")).Blocks[0].Matches("x") {
		t.Error("a Match block never matches")
	}
}

func TestArgsLikeOpenSSH(t *testing.T) {
	tests := []struct {
		in      string
		want    []string
		comment int
		ok      bool
	}{
		{`web db`, []string{"web", "db"}, -1, true},
		{`web # production`, []string{"web"}, 4, true},
		{`'web'`, []string{"web"}, -1, true},
		{`"work/dev box"`, []string{"work/dev box"}, -1, true},
		{`work/dev\ box`, []string{"work/dev box"}, -1, true},
		{`a"b c"d`, []string{"ab cd"}, -1, true},
		{`"it\"s"`, []string{`it"s`}, -1, true},
		{`a#b`, []string{"a#b"}, -1, true}, // # inside an argument is not a comment
		{`"unterminated`, nil, -1, false},
		{``, nil, -1, true},
	}
	for _, tt := range tests {
		got, c, ok := Args(tt.in)
		if strings.Join(got, "|") != strings.Join(tt.want, "|") || c != tt.comment || ok != tt.ok {
			t.Errorf("Args(%q) = %q, %d, %v; want %q, %d, %v", tt.in, got, c, ok, tt.want, tt.comment, tt.ok)
		}
	}
	for _, s := range []string{"plain", "with space", `quo"te`, `back\slash`, "hash#", ""} {
		got, _, ok := Args(Quote(s))
		if !ok || len(got) != 1 || got[0] != s {
			t.Errorf("Quote(%q) = %s does not read back: %q", s, Quote(s), got)
		}
	}
}

func TestHeadersWithCommentsAndQuotes(t *testing.T) {
	f := Parse([]byte("Host web # production\n\tHostName w\n\nHost 'db'\n\tHostName d\n"))
	if f.Find("web") == nil || f.Find("db") == nil {
		t.Fatalf("names: %v %v", f.Blocks[0].Patterns(), f.Blocks[1].Patterns())
	}
	f.Find("web").Rename("work/web")
	f.Find("db").Rename("work/dev box")
	want := "Host work/web # production\n\tHostName w\n\nHost \"work/dev box\"\n\tHostName d\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if f.Find("work/dev box") == nil {
		t.Fatal("quoted rename not found")
	}
}

func TestInsertHostAfter(t *testing.T) {
	src := "# top\n\nHost a\n    HostName 1\n\nHost b\n    HostName 2\n"
	f := Parse([]byte(src))
	f.InsertHostAfter(f.Find("a"), "a-2", []DirectiveKV{{Key: "HostName", Value: "3"}})
	want := "# top\n\nHost a\n    HostName 1\n\nHost a-2\n    HostName 3\n\nHost b\n    HostName 2\n"
	if got := string(f.Bytes()); got != want {
		t.Fatalf("middle:\n%q\nwant\n%q", got, want)
	}
	f.InsertHostAfter(f.Find("b"), "b-2", []DirectiveKV{{Key: "HostName", Value: "4"}})
	if got := string(f.Bytes()); !strings.HasSuffix(got, "Host b\n    HostName 2\n\nHost b-2\n    HostName 4\n") {
		t.Fatalf("end:\n%q", got)
	}
	// A block without a trailing blank line before the next one.
	f = Parse([]byte("Host a\n  HostName 1\nHost b\n  HostName 2\n"))
	f.InsertHostAfter(f.Find("a"), "c", nil)
	if got := string(f.Bytes()); got != "Host a\n  HostName 1\n\nHost c\n\nHost b\n  HostName 2\n" {
		t.Fatalf("tight:\n%q", got)
	}
}
