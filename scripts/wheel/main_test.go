package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func fakeDist(t *testing.T, version, tag string, targets ...string) options {
	t.Helper()
	dir := t.TempDir()
	dist := filepath.Join(dir, "dist")
	var arts []artifact
	for _, tg := range targets {
		goos, goarch, _ := strings.Cut(tg, "/")
		p := filepath.Join(dist, "redial_"+goos+"_"+goarch, "redial")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("\x7fELF binary for "+tg), 0o755); err != nil {
			t.Fatal(err)
		}
		arts = append(arts, artifact{Name: "redial", Path: p, Goos: goos, Goarch: goarch, Type: "Binary"})
	}
	arts = append(arts, artifact{Name: "redial_1.0.0_linux_amd64.tar.gz", Path: "x", Goos: "linux", Goarch: "amd64", Type: "Archive"})
	write := func(name string, v any) {
		b, _ := json.Marshal(v)
		if err := os.WriteFile(filepath.Join(dist, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("artifacts.json", arts)
	write("metadata.json", map[string]string{"version": version, "tag": tag})
	readme := filepath.Join(dir, "README.md")
	os.WriteFile(readme, []byte("# redial\n\n![shot](docs/images/tree.png)\n[![License](https://img.shields.io/x)](LICENSE)\n[top](#install)\n"), 0o644)
	license := filepath.Join(dir, "LICENSE")
	os.WriteFile(license, []byte("GPL"), 0o644)
	return options{dist: dist, readme: readme, license: license}
}

var all = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "freebsd/amd64"}

func TestBuild(t *testing.T) {
	o := fakeDist(t, "1.0.0", "v1.0.0", all...)
	files, err := build(o)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	want := []string{
		"redial-1.0.0-py3-none-macosx_13_0_arm64.whl",
		"redial-1.0.0-py3-none-macosx_13_0_x86_64.whl",
		"redial-1.0.0-py3-none-manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_2_aarch64.whl",
		"redial-1.0.0-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_2_x86_64.whl",
	}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("wheels:\n%s", strings.Join(names, "\n"))
	}

	z, err := zip.OpenReader(files[3])
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	got := map[string]string{}
	var order []string
	for _, f := range z.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		r.Close()
		got[f.Name] = string(b)
		order = append(order, f.Name)
		if f.Name == "redial-1.0.0.data/scripts/redial" && f.Mode().Perm() != 0o755 {
			t.Errorf("script mode %v", f.Mode())
		}
	}
	// PyPI refuses an entry with a data descriptor (flag bit 3), and the
	// local headers must agree with the central directory.
	raw, _ := os.ReadFile(files[3])
	if bytes.Contains(raw, []byte("PK\x07\x08")) {
		t.Error("the wheel has a data descriptor signature")
	}
	for _, f := range z.File {
		if f.Flags&0x8 != 0 {
			t.Errorf("%s has the data descriptor flag", f.Name)
		}
		if f.ReaderVersion < 20 || f.CreatorVersion&0xff < 20 {
			t.Errorf("%s: version %d/%d, Deflate needs 2.0", f.Name, f.ReaderVersion, f.CreatorVersion&0xff)
		}
		if m := f.ModifiedDate >> 5 & 0xf; m < 1 || m > 12 || f.ModifiedDate&0x1f == 0 {
			t.Errorf("%s: invalid DOS date %#x", f.Name, f.ModifiedDate)
		}
		off, err := f.DataOffset()
		if err != nil {
			t.Fatal(err)
		}
		// The local header ends right before the data; its fixed part is
		// 30 bytes at the offset the central directory gives.
		hdr := int64(30 + len(f.Name) + len(f.Extra))
		local := raw[off-hdr:]
		if string(local[:4]) != "PK\x03\x04" || binary.LittleEndian.Uint16(local[6:]) != f.Flags ||
			binary.LittleEndian.Uint16(local[8:]) != f.Method || binary.LittleEndian.Uint32(local[14:]) != f.CRC32 {
			t.Errorf("%s: local header does not match the central directory", f.Name)
		}
	}
	if order[len(order)-1] != "redial-1.0.0.dist-info/RECORD" {
		t.Errorf("RECORD is not last: %v", order)
	}
	if got["redial-1.0.0.data/scripts/redial"] != "\x7fELF binary for linux/amd64" {
		t.Errorf("wrong binary in the linux/amd64 wheel")
	}
	wheel := got["redial-1.0.0.dist-info/WHEEL"]
	for _, s := range []string{"Root-Is-Purelib: false", "Tag: py3-none-manylinux_2_17_x86_64\n", "Tag: py3-none-musllinux_1_2_x86_64\n"} {
		if !strings.Contains(wheel, s) {
			t.Errorf("WHEEL lacks %q:\n%s", s, wheel)
		}
	}
	meta := got["redial-1.0.0.dist-info/METADATA"]
	for _, s := range []string{
		"Name: redial\nVersion: 1.0.0\n",
		"License-Expression: GPL-3.0-or-later\nLicense-File: LICENSE\n",
		"](https://raw.githubusercontent.com/taypo/redial/v1.0.0/docs/images/tree.png)",
		"](https://github.com/taypo/redial/blob/v1.0.0/LICENSE)",
		"(https://img.shields.io/x)",
		"[top](#install)",
	} {
		if !strings.Contains(meta, s) {
			t.Errorf("METADATA lacks %q", s)
		}
	}
	if got["redial-1.0.0.dist-info/licenses/LICENSE"] != "GPL" {
		t.Error("license missing")
	}

	// Every file but RECORD is listed with its hash and size.
	lines := strings.Split(strings.TrimSpace(got["redial-1.0.0.dist-info/RECORD"]), "\n")
	if len(lines) != len(order) {
		t.Fatalf("RECORD has %d lines for %d files", len(lines), len(order))
	}
	for _, l := range lines {
		parts := strings.Split(l, ",")
		if parts[0] == "redial-1.0.0.dist-info/RECORD" {
			if parts[1] != "" || parts[2] != "" {
				t.Errorf("RECORD line %q", l)
			}
			continue
		}
		data, ok := got[parts[0]]
		sum := sha256.Sum256([]byte(data))
		if !ok || parts[1] != "sha256="+base64.RawURLEncoding.EncodeToString(sum[:]) || parts[2] != strconv.Itoa(len(data)) {
			t.Errorf("RECORD line %q does not match", l)
		}
	}
}

func TestBuildNeedsEveryTarget(t *testing.T) {
	o := fakeDist(t, "1.0.0", "v1.0.0", "linux/amd64", "darwin/arm64")
	if _, err := build(o); err == nil || !strings.Contains(err.Error(), "binary in") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildVersion(t *testing.T) {
	o := fakeDist(t, "1.0.1-SNAPSHOT-abc1234", "v1.0.0", all...)
	if _, err := build(o); err == nil || !strings.Contains(err.Error(), "pass -version") {
		t.Fatalf("snapshot: err = %v", err)
	}
	o.version = "1.0.1-dev"
	if _, err := build(o); err == nil {
		t.Fatal("a non-PEP 440 -version was accepted")
	}
	o.version = "1.0.1.dev0"
	files, err := build(o)
	if err != nil || !strings.Contains(files[0], "redial-1.0.1.dev0-py3-none-") {
		t.Fatalf("files %v, err %v", files, err)
	}
}

func TestPEP440(t *testing.T) {
	for in, want := range map[string]string{"1.0.0": "1.0.0", "v2.3.4": "2.3.4", "1.0.0-rc.1": "1.0.0rc1", "1.1.0-beta.2": "1.1.0b2", "1.1.0-alpha3": "1.1.0a3"} {
		if got, err := pep440(in); err != nil || got != want {
			t.Errorf("pep440(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"1.0", "1.0.0-SNAPSHOT-abc", "1.0.0+meta", ""} {
		if _, err := pep440(in); err == nil {
			t.Errorf("pep440(%q) passed", in)
		}
	}
}
