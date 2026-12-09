package state

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "state.json")
	want := State{Selected: "a/b", Collapsed: []string{"x", "y/z"}, EmptyFolders: []string{"lab"}}
	if err := Save(p, want); err != nil {
		t.Fatal(err)
	}
	if got := Load(p, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadLegacyAndMove(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "config", "state.json")
	os.MkdirAll(filepath.Dir(legacy), 0o700)
	os.WriteFile(legacy, []byte(`{"selected": [".", "home", "laptop"], "collapsed": [[".", "acme"], [".", "acme", "azure"]]}`), 0o600)
	p := filepath.Join(dir, "state", "state.json")

	got := Load(p, legacy)
	want := State{Selected: "home/laptop", Collapsed: []string{"acme", "acme/azure"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("legacy state not removed")
	}
	if again := Load(p, legacy); !reflect.DeepEqual(again, want) {
		t.Fatalf("moved state reads %+v", again)
	}
}

func TestLoadBrokenIsEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"", "{", "[]"} {
		p := filepath.Join(dir, "s.json")
		os.WriteFile(p, []byte(content), 0o600)
		if got := Load(p, ""); !reflect.DeepEqual(got, State{}) {
			t.Errorf("%q gave %+v", content, got)
		}
	}
}

func TestSetCollapsed(t *testing.T) {
	var s State
	s.SetCollapsed("a", true)
	s.SetCollapsed("b", true)
	s.SetCollapsed("a", true)
	s.SetCollapsed("b", false)
	if !reflect.DeepEqual(s.Collapsed, []string{"a"}) || !s.IsCollapsed("a") || s.IsCollapsed("b") {
		t.Fatalf("%v", s.Collapsed)
	}
}
