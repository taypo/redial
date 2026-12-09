package importer

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Endpoint is a host name or address from known_hosts, with the port when
// the entry names one ([host]:port).
type Endpoint struct {
	Host string
	Port string // "" when the entry has none (port 22); "22" when it says so
	Line int
}

// KnownHosts is what a known_hosts file offers: the concrete names, and the
// lines or entries that give none, by reason.
type KnownHosts struct {
	Path      string
	Endpoints []Endpoint
	Skipped   map[string][]int // reason -> line numbers
}

// Reasons a known_hosts line or entry gives no host.
const (
	SkipHashed    = "hashed"
	SkipPattern   = "pattern"
	SkipMarker    = "@cert-authority or @revoked"
	SkipMalformed = "malformed"
)

// LoadKnownHosts reads a known_hosts file (format: sshd(8), "SSH_KNOWN_HOSTS
// FILE FORMAT").
func LoadKnownHosts(path string) (*KnownHosts, error) {
	data, err := readRegular(path)
	if err != nil {
		return nil, err
	}
	return ParseKnownHosts(path, data), nil
}

// ParseKnownHosts reads known_hosts data. Every literal name or address on a
// line is its own endpoint; the same endpoint on several lines (one per key
// type) is listed once. Hashed names cannot be read back, and patterns,
// negations and @cert-authority or @revoked lines name no single host.
func ParseKnownHosts(path string, data []byte) *KnownHosts {
	k := &KnownHosts{Path: path, Skipped: map[string][]int{}}
	seen := map[string]bool{}
	skip := func(reason string, n int) {
		lines := k.Skipped[reason]
		if len(lines) == 0 || lines[len(lines)-1] != n {
			k.Skipped[reason] = append(lines, n)
		}
	}
	for i, text := range strings.Split(string(data), "\n") {
		n := i + 1
		line := strings.TrimSpace(text)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if strings.HasPrefix(fields[0], "@") {
			// A marker line concerns a key or a CA, not one host.
			skip(SkipMarker, n)
			continue
		}
		if len(fields) < 3 {
			skip(SkipMalformed, n)
			continue
		}
		if strings.HasPrefix(fields[0], "|") {
			skip(SkipHashed, n)
			continue
		}
		for _, h := range strings.Split(fields[0], ",") {
			switch {
			case h == "":
				continue
			case strings.HasPrefix(h, "!") || strings.ContainsAny(h, "*?"):
				skip(SkipPattern, n)
				continue
			}
			host, port, ok := splitHostPort(h)
			if !ok {
				skip(SkipMalformed, n)
				continue
			}
			key := strings.ToLower(host) + " " + port // [h]:22 is its own entry, named h:22
			if seen[key] {
				continue
			}
			seen[key] = true
			k.Endpoints = append(k.Endpoints, Endpoint{Host: host, Port: port, Line: n})
		}
	}
	return k
}

// splitHostPort reads "host" or "[host]:port". A bare IPv6 address is a
// host; [IPv6]:port has a port.
func splitHostPort(h string) (host, port string, ok bool) {
	if strings.HasPrefix(h, "[") {
		end := strings.Index(h, "]:")
		if end < 0 {
			return "", "", false
		}
		host, port = h[1:end], h[end+2:]
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
			return "", "", false
		}
		return host, port, validHost(host)
	}
	return h, "", validHost(h)
}

func validHost(h string) bool {
	if h == "" || strings.ContainsAny(h, "[]/\\\"'") {
		return false
	}
	// A colon belongs to an IPv6 address (with its zone, as in fe80::1%en0);
	// host:port is not how known_hosts writes a port.
	if strings.Contains(h, ":") {
		if a, err := netip.ParseAddr(h); err != nil || !a.Is6() {
			return false
		}
	}
	for _, r := range h {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// SkippedLines is the number of lines that gave no host, each counted once.
func (k *KnownHosts) SkippedLines() int {
	lines := map[int]bool{}
	for _, l := range k.Skipped {
		for _, n := range l {
			lines[n] = true
		}
	}
	return len(lines)
}

// SkipSummary describes the skipped lines, e.g. "3 hashed (lines 4, 7, 9)".
func (k *KnownHosts) SkipSummary() []string {
	reasons := make([]string, 0, len(k.Skipped))
	for r := range k.Skipped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	var out []string
	for _, r := range reasons {
		lines := k.Skipped[r]
		var nums []string
		for i, l := range lines {
			if i == 10 {
				nums = append(nums, "…")
				break
			}
			nums = append(nums, strconv.Itoa(l))
		}
		word := "lines"
		if len(lines) == 1 {
			word = "line"
		}
		out = append(out, fmt.Sprintf("%d %s (%s %s)", len(lines), r, word, strings.Join(nums, ", ")))
	}
	return out
}
