package importer

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/taypo/redial/internal/connect"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

// sshKnows asks the ssh on this machine whether it knows key. Without ssh,
// every key counts as known.
var sshKnows = func() func(key string) bool {
	var mu sync.Mutex
	cache := map[string]bool{}
	return func(key string) bool {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := cache[key]; ok {
			return v
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "ssh", "-G", "-F", "none", "-o", key+"=x", "redial-import-check").CombinedOutput()
		known := err == nil || !strings.Contains(strings.ToLower(string(out)), "bad configuration option")
		cache[key] = known
		return known
	}
}()

// checkWithSSH has the ssh on this machine read each host's block as it
// would be written, on its own: an option it does not know or a value it
// refuses would stop ssh for every host once the sessions file is
// included in ~/.ssh/config. Options the source tells ssh to ignore, and
// this ssh does not know, are left out instead. A block redial would not
// write anyway (control characters, block keywords) is never shown to ssh.
func checkWithSSH(cands []Candidate) {
	for i := range cands {
		c := &cands[i]
		ignore := c.Get("IgnoreUnknown")
		if ignore == "" {
			ignore = get(c.Deferred, "IgnoreUnknown")
		}
		if ignore == "" || controlValue(c.Options) {
			continue
		}
		pats := lowerAll(strings.Split(ignore, ","))
		var kept []Option
		for _, o := range c.Options {
			k := strings.ToLower(o.Key)
			if sshconfig.MatchList(pats, k) && !sshKnows(k) {
				c.Warnings = append(c.Warnings, o.Key+" left out: this ssh does not know it, and the source ignores it")
				continue
			}
			kept = append(kept, o)
		}
		c.Options = kept
	}
	var idx []int
	var blocks [][]sshconfig.DirectiveKV
	for i, c := range cands {
		if hasControl(c.Name) || controlValue(c.Options) || session.CheckDirectives(c.Directives()) != nil {
			continue
		}
		idx = append(idx, i)
		blocks = append(blocks, c.Directives())
	}
	for j, err := range sshValidate(blocks) {
		if err != "" && cands[idx[j]].Conflict == "" {
			cands[idx[j]].Conflict = "ssh refuses it: " + Printable(err)
		}
	}
}

// sshValidate returns, for each block, what the ssh on this machine says
// against it, or "". All blocks are read at once first; only when that
// fails is each one read alone. Without ssh, nothing is checked.
var sshValidate = func(blocks [][]sshconfig.DirectiveKV) []string {
	out := make([]string, len(blocks))
	if _, err := exec.LookPath("ssh"); err != nil || len(blocks) == 0 {
		return out
	}
	check := func(bs [][]sshconfig.DirectiveKV) string {
		f, err := os.CreateTemp("", "redial-import-*")
		if err != nil {
			return ""
		}
		defer os.Remove(f.Name())
		var b strings.Builder
		for i, dirs := range bs {
			fmt.Fprintf(&b, "Host redial-import-check-%d\n", i)
			for _, d := range dirs {
				fmt.Fprintf(&b, "    %s %s\n", d.Key, d.Value)
			}
		}
		_, werr := f.WriteString(b.String())
		if cerr := f.Close(); werr != nil || cerr != nil {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		msg, err := exec.CommandContext(ctx, "ssh", "-G", "-F", f.Name(), "redial-import-unrelated").CombinedOutput()
		if err == nil {
			return ""
		}
		return sshError(msg)
	}
	if check(blocks) == "" {
		return out
	}
	for i, b := range blocks {
		out[i] = check([][]sshconfig.DirectiveKV{b})
	}
	return out
}

// sshError is the first line ssh printed, without the file and line it
// names.
func sshError(msg []byte) string {
	line := strings.TrimSpace(string(msg))
	if l, _, ok := strings.Cut(line, "\n"); ok {
		line = l
	}
	if _, after, ok := strings.Cut(line, ": line "); ok {
		if _, rest, ok := strings.Cut(after, ": "); ok {
			line = rest
		}
	}
	return strings.TrimSuffix(line, ".")
}

// Verify has ssh -G show each host to be added as it connects before the
// import and as it will after, and turns one that would connect
// differently, or that ssh refuses once imported, into an invalid item
// naming why. Settings the target folder gives a host that had none
// change on purpose and are not compared. It returns the number of hosts
// it could not check (no ssh, a config ssh -G could run something from,
// or a source ssh refuses as it is). The changes are tried on a copy: s is
// left as it was.
func Verify(s *session.Sessions, items []Item) (unchecked int) {
	adds := 0
	for _, it := range items {
		if it.Action == Add {
			adds++
		}
	}
	if adds == 0 {
		return 0
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return adds
	}
	trial := s.Copy()
	if _, err := Apply(trial, items); err != nil {
		return adds // the save reports it
	}
	type job struct {
		i      int
		before []string
		after  []string
	}
	var jobs []job
	for i, it := range items {
		if it.Action != Add {
			continue
		}
		if it.noProbe != "" || it.probe == nil {
			unchecked++
			continue
		}
		args := connect.Target{Name: it.Path, Options: trial.Options(trial.FindHost(it.Path))}.SSH().Args[1:]
		jobs = append(jobs, job{i, it.probe, append([]string{"-F", it.afterConfig}, args...)})
	}
	var mu sync.Mutex
	work := make(chan job)
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), 8) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				it := items[j.i]
				a, aerr := sshG(j.before, it.folderOnly)
				b, berr := sshG(j.after, it.folderOnly)
				why := ""
				switch {
				case berr != "":
					why = "ssh refuses it as imported: " + berr
				case aerr != "":
					// ssh cannot read it as it was: nothing to compare.
					mu.Lock()
					unchecked++
					mu.Unlock()
				default:
					if d := differing(a, b); len(d) > 0 {
						why = "would connect differently (" + strings.Join(d, ", ") + ")"
					}
				}
				if why != "" {
					mu.Lock()
					items[j.i].Action, items[j.i].Reason = Invalid, Printable(why)
					mu.Unlock()
				}
			}
		}()
	}
	for _, j := range jobs {
		work <- j
	}
	close(work)
	wg.Wait()
	return unchecked
}

// PlanVerified plans the import and checks the hosts to be added with
// Verify. A host Verify turns down gives up the name and address it took,
// so the plan is made again without it and the hosts that move up are
// checked too.
func PlanVerified(s *session.Sessions, cands []Candidate, o Options) ([]Item, int) {
	cands = append([]Candidate(nil), cands...)
	for {
		items := Plan(s, cands, o)
		unchecked := Verify(s, items)
		again := false
		for _, it := range items {
			if it.Action != Invalid || it.Reason == "" {
				continue
			}
			for i := range cands {
				if cands[i].Name == it.Name && cands[i].Conflict == "" && cands[i].From == it.From {
					cands[i].Conflict = it.Reason
					again = true
				}
			}
		}
		if !again {
			return items, unchecked
		}
	}
}

// sshG returns what ssh -G prints on stdout, setting by setting, without
// the lines that name the host and those in skip; SendEnv is a set. A
// failure comes back as ssh's message.
func sshG(args, skip []string) (map[string][]string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append([]string{"-G"}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, "ssh -G did not finish"
		}
		return nil, sshError([]byte(stderr.String()))
	}
	m := map[string][]string{}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(l, " ")
		if k == "" || k == "host" || k == "originalhost" || slices.Contains(skip, k) {
			continue
		}
		m[k] = append(m[k], v)
	}
	if env := m["sendenv"]; env != nil {
		sort.Strings(env)
		m["sendenv"] = slices.Compact(env)
	}
	return m, ""
}

func differing(a, b map[string][]string) []string {
	var out []string
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
