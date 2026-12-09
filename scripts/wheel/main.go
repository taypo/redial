// Command wheel builds the Python wheels that put redial on PyPI.
//
// Each wheel holds one binary from a goreleaser build as a script, the way
// maturin packages ruff and uv: pip copies it into the bin directory as it
// is, so there is no Python launcher and nothing that looks like redial 0.x.
// Run it from the repository root after goreleaser:
//
//	go run ./scripts/wheel [-dist dist] [-out dist/wheels] [-version 1.2.3]
package main

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	name    = "redial"
	repo    = "taypo/redial"
	summary = "Terminal SSH connection manager with folders, search and sync."
)

// tags are the wheel platform tags for each goreleaser target. The binaries
// are static (CGO_ENABLED=0), so one Linux build serves glibc and musl. Go
// 1.27 needs macOS 13. FreeBSD has none: PyPI does not take FreeBSD wheels.
var tags = map[string][]string{
	"linux/amd64":  {"manylinux_2_17_x86_64", "manylinux2014_x86_64", "musllinux_1_2_x86_64"},
	"linux/arm64":  {"manylinux_2_17_aarch64", "manylinux2014_aarch64", "musllinux_1_2_aarch64"},
	"darwin/amd64": {"macosx_13_0_x86_64"},
	"darwin/arm64": {"macosx_13_0_arm64"},
}

type artifact struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Goos   string `json:"goos"`
	Goarch string `json:"goarch"`
	Type   string `json:"type"`
}

type options struct {
	dist, out, version, readme, license string
}

func main() {
	var o options
	flag.StringVar(&o.dist, "dist", "dist", "goreleaser's dist directory")
	flag.StringVar(&o.out, "out", "", "where to write the wheels (default DIST/wheels)")
	flag.StringVar(&o.version, "version", "", "PEP 440 version (default: from DIST/metadata.json)")
	flag.StringVar(&o.readme, "readme", "README.md", "long description")
	flag.StringVar(&o.license, "license", "LICENSE", "license file")
	flag.Parse()
	files, err := build(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wheel:", err)
		os.Exit(1)
	}
	for _, f := range files {
		fmt.Println(f)
	}
}

func build(o options) ([]string, error) {
	if o.out == "" {
		o.out = filepath.Join(o.dist, "wheels")
	}
	var meta struct {
		Version string `json:"version"`
		Tag     string `json:"tag"`
	}
	if err := readJSON(filepath.Join(o.dist, "metadata.json"), &meta); err != nil {
		return nil, err
	}
	version := o.version
	if version == "" {
		v, err := pep440(meta.Version)
		if err != nil {
			return nil, err
		}
		version = v
	} else if !pep440Form.MatchString(version) {
		return nil, fmt.Errorf("%q is not a PEP 440 version", version)
	}
	var arts []artifact
	if err := readJSON(filepath.Join(o.dist, "artifacts.json"), &arts); err != nil {
		return nil, err
	}
	readme, err := os.ReadFile(o.readme)
	if err != nil {
		return nil, err
	}
	license, err := os.ReadFile(o.license)
	if err != nil {
		return nil, err
	}
	ref := meta.Tag
	if ref == "" {
		ref = "master"
	}
	desc := absLinks(string(readme), ref)
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return nil, err
	}
	var files []string
	done := map[string]bool{}
	for _, a := range arts {
		key := a.Goos + "/" + a.Goarch
		plat, ok := tags[key]
		if a.Type != "Binary" || a.Name != name || !ok {
			continue
		}
		if done[key] {
			return nil, fmt.Errorf("two %s binaries in artifacts.json", key)
		}
		done[key] = true
		bin, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(a.Path)
		if err != nil {
			return nil, err
		}
		f, err := writeWheel(o.out, version, plat, bin, info.ModTime(), desc, license)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	for key := range tags {
		if !done[key] {
			return nil, fmt.Errorf("no %s binary in %s", key, filepath.Join(o.dist, "artifacts.json"))
		}
	}
	sort.Strings(files)
	return files, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

var (
	semver     = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)(?:-(alpha|beta|rc)\.?(\d+))?$`)
	pep440Form = regexp.MustCompile(`^\d+(\.\d+)*((a|b|rc)\d+)?(\.post\d+)?(\.dev\d+)?$`)
	pre        = map[string]string{"alpha": "a", "beta": "b", "rc": "rc"}
)

// pep440 turns a release version (1.2.3, 1.2.3-rc.1) into PyPI's form.
// Anything else, such as a snapshot, has no PyPI form and is refused.
func pep440(v string) (string, error) {
	m := semver.FindStringSubmatch(v)
	if m == nil {
		return "", fmt.Errorf("version %q has no PEP 440 form; pass -version", v)
	}
	return m[1] + pre[m[2]] + m[3], nil
}

var mdTarget = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// absLinks points the README's relative links and images at GitHub, since
// PyPI shows the README without the repository around it.
func absLinks(md, ref string) string {
	return mdTarget.ReplaceAllStringFunc(md, func(s string) string {
		target := mdTarget.FindStringSubmatch(s)[1]
		if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
			return s
		}
		base := "https://github.com/" + repo + "/blob/" + ref + "/"
		switch strings.ToLower(filepath.Ext(target)) {
		case ".png", ".gif", ".jpg", ".jpeg", ".svg", ".webp":
			base = "https://raw.githubusercontent.com/" + repo + "/" + ref + "/"
		}
		return "](" + base + strings.TrimPrefix(target, "./") + ")"
	})
}

func metadata(version, desc string) string {
	return "Metadata-Version: 2.4\n" +
		"Name: " + name + "\n" +
		"Version: " + version + "\n" +
		"Summary: " + summary + "\n" +
		"Keywords: ssh,ssh-config,terminal,tui,connection-manager\n" +
		"License-Expression: GPL-3.0-or-later\n" +
		"License-File: LICENSE\n" +
		"Classifier: Development Status :: 5 - Production/Stable\n" +
		"Classifier: Environment :: Console\n" +
		"Classifier: Operating System :: MacOS\n" +
		"Classifier: Operating System :: POSIX :: Linux\n" +
		"Classifier: Topic :: System :: Networking\n" +
		"Classifier: Topic :: Utilities\n" +
		"Project-URL: Homepage, https://github.com/" + repo + "\n" +
		"Project-URL: Issues, https://github.com/" + repo + "/issues\n" +
		"Project-URL: Changelog, https://github.com/" + repo + "/blob/master/CHANGELOG.md\n" +
		"Description-Content-Type: text/markdown\n" +
		"\n" + desc
}

type entry struct {
	path string
	data []byte
	mode fs.FileMode
}

func writeWheel(out, version string, plat []string, bin []byte, mtime time.Time, desc string, license []byte) (string, error) {
	info := name + "-" + version + ".dist-info"
	var wheel strings.Builder
	wheel.WriteString("Wheel-Version: 1.0\nGenerator: redial scripts/wheel\nRoot-Is-Purelib: false\n")
	for _, p := range plat {
		wheel.WriteString("Tag: py3-none-" + p + "\n")
	}
	entries := []entry{
		{name + "-" + version + ".data/scripts/" + name, bin, 0o755},
		{info + "/METADATA", []byte(metadata(version, desc)), 0o644},
		{info + "/WHEEL", []byte(wheel.String()), 0o644},
		{info + "/licenses/LICENSE", license, 0o644},
	}
	var record strings.Builder
	for _, e := range entries {
		sum := sha256.Sum256(e.data)
		fmt.Fprintf(&record, "%s,sha256=%s,%d\n", e.path, base64.RawURLEncoding.EncodeToString(sum[:]), len(e.data))
	}
	record.WriteString(info + "/RECORD,,\n")
	entries = append(entries, entry{info + "/RECORD", []byte(record.String()), 0o644})

	// Zip cannot store times before 1980.
	if min := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC); mtime.Before(min) {
		mtime = min
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, e := range entries {
		// Compressed here and written raw, with the CRC and sizes in the
		// local header: a streamed entry gets a data descriptor, and PyPI
		// refuses wheels with one.
		var comp bytes.Buffer
		fw, err := flate.NewWriter(&comp, flate.BestCompression)
		if err != nil {
			return "", err
		}
		if _, err := fw.Write(e.data); err != nil {
			return "", err
		}
		if err := fw.Close(); err != nil {
			return "", err
		}
		// CreateRaw takes the header as it is, so what CreateHeader would
		// fill in is set here: version 2.0 (Deflate) and the DOS time.
		date, clock := dosTime(mtime.UTC())
		h := &zip.FileHeader{
			Name:               e.path,
			Method:             zip.Deflate,
			ReaderVersion:      20,
			CreatorVersion:     20,
			Modified:           mtime.UTC(),
			ModifiedDate:       date,  //nolint:staticcheck // CreateRaw writes these as given; Modified alone leaves them zero
			ModifiedTime:       clock, //nolint:staticcheck // as above
			CRC32:              crc32.ChecksumIEEE(e.data),
			CompressedSize64:   uint64(comp.Len()),
			UncompressedSize64: uint64(len(e.data)),
		}
		h.SetMode(e.mode)
		w, err := z.CreateRaw(h)
		if err != nil {
			return "", err
		}
		if _, err := w.Write(comp.Bytes()); err != nil {
			return "", err
		}
	}
	if err := z.Close(); err != nil {
		return "", err
	}
	file := filepath.Join(out, name+"-"+version+"-py3-none-"+strings.Join(plat, ".")+".whl")
	return file, os.WriteFile(file, buf.Bytes(), 0o644)
}

// dosTime encodes t as a ZIP (MS-DOS) date and time, to two seconds.
func dosTime(t time.Time) (date, clock uint16) {
	date = uint16((t.Year()-1980)<<9 | int(t.Month())<<5 | t.Day())
	clock = uint16(t.Hour()<<11 | t.Minute()<<5 | t.Second()/2)
	return date, clock
}
