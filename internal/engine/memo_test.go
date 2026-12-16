package engine_test

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ryangarber/pacemake/internal/config"
	"github.com/ryangarber/pacemake/internal/engine"
	"github.com/ryangarber/pacemake/internal/lang"
	"github.com/ryangarber/pacemake/internal/model"
	"github.com/ryangarber/pacemake/internal/state"
)

// counting is a language whose symbols are "sym NAME" lines. It counts how
// often a file is parsed.
type counting struct{ parses *atomic.Int64 }

var parses atomic.Int64

func init() { lang.Register(counting{&parses}) }

func (counting) ID() string           { return "counting" }
func (counting) Extensions() []string { return []string{".count"} }
func (counting) Normalize(src []byte) []byte {
	return []byte(strings.Join(strings.Fields(string(src)), " "))
}
func (c counting) Symbols(src []byte) []lang.Symbol {
	c.parses.Add(1)
	var out []lang.Symbol
	for i, l := range strings.Split(string(src), "\n") {
		if name, ok := strings.CutPrefix(l, "sym "); ok {
			out = append(out, lang.Symbol{Name: name, Kind: "symbol", Start: i + 1, End: i + 1})
		}
	}
	return out
}

func acceptAll(tb testing.TB, e *engine.Engine) {
	tb.Helper()
	if _, err := e.Accept(func(*model.Link) bool { return true }, false); err != nil {
		tb.Fatal(err)
	}
}

// countingProject has `links` blocks into each of `files` upstream files,
// and a todo referencing each file.
func countingProject(t *testing.T, files, links int) (proj, up string) {
	t.Helper()
	dir := t.TempDir()
	up, proj = filepath.Join(dir, "up"), filepath.Join(dir, "proj")
	cfg := config.Default()
	cfg.Targets["up"] = config.Target{Path: up}
	cfg.DefaultTarget = "up"
	if err := cfg.Save(proj); err != nil {
		t.Fatal(err)
	}
	for f := range files {
		var u, l strings.Builder
		for i := range links {
			fmt.Fprintf(&u, "sym s%d\n", i)
			fmt.Fprintf(&l, "// @pace:begin b%02d.%02d f%d.count#s%d\nlocal %d\n// @pace:end\n", f, i, f, i, i)
		}
		fmt.Fprintf(&l, "// @pace:todo later ref=f%d.count#s0\n", f)
		write(t, filepath.Join(up, fmt.Sprintf("f%d.count", f)), u.String())
		write(t, filepath.Join(proj, fmt.Sprintf("l%d.txt", f)), l.String())
	}
	return proj, up
}

func TestAnalyzeParsesEachUpstreamFileOnce(t *testing.T) {
	proj, _ := countingProject(t, 3, 20)
	parses.Store(0)
	_, r := analyze(t, proj)
	if len(r.Links) != 60 || len(r.Todos) != 3 {
		t.Fatalf("want 60 links and 3 todos, got %d and %d", len(r.Links), len(r.Todos))
	}
	if n := parses.Load(); n != 3 {
		t.Errorf("3 upstream files were parsed %d times", n)
	}
}

func TestAnalyzeLinkOrderIsStable(t *testing.T) {
	proj, _ := countingProject(t, 4, 25)
	order := func() string {
		_, r := analyze(t, proj)
		var ids []string
		for _, l := range r.Links {
			ids = append(ids, l.Block+" "+l.Ref)
		}
		return strings.Join(ids, "\n")
	}
	want := order()
	for range 10 {
		if got := order(); got != want {
			t.Fatalf("link order changed between runs:\n%s\n---\n%s", want, got)
		}
	}
}

func TestReanalyzeSeesLocalEdits(t *testing.T) {
	proj, _ := countingProject(t, 1, 2)
	e, _ := analyze(t, proj)
	acceptAll(t, e)

	p := filepath.Join(proj, "l0.txt")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	write(t, p, strings.Replace(string(b), "local 1", "edited 1", 1))
	r, err := e.Analyze(engine.Options{}) // same engine
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range r.Links {
		if want := l.Block == "b00.01"; l.LocalChanged != want {
			t.Errorf("%s: LocalChanged = %v, want %v", l.Block, l.LocalChanged, want)
		}
	}
}

// An unchanged link skips normalisation, so accepting it again must still
// record a norm_hash, and one from the current normaliser.
func TestReacceptRecordsNormHash(t *testing.T) {
	proj, _ := countingProject(t, 1, 1)
	e, _ := analyze(t, proj)
	acceptAll(t, e)
	const key = "up:f0.count#s0"
	want := state.Hash([]byte("sym s0"))
	if got := e.State.Get("b00.00", key).NormHash; got != want {
		t.Fatalf("first accept: norm_hash %q, want %q", got, want)
	}

	e.State.Get("b00.00", key).NormHash = "from-an-older-version"
	if err := e.State.Save(); err != nil {
		t.Fatal(err)
	}
	e, r := analyze(t, proj)
	if r.Links[0].Status != model.OK {
		t.Fatalf("want ok, got %s", r.Links[0].Status)
	}
	acceptAll(t, e)
	if got := e.State.Get("b00.00", key).NormHash; got != want {
		t.Errorf("re-accept: norm_hash %q, want %q", got, want)
	}
}

// BenchmarkAnalyze measures many links into few files, the shape of a large
// port, with the upstream unchanged and drifted since the last accept.
func BenchmarkAnalyze(b *testing.B) {
	if _, err := exec.LookPath("git"); err != nil {
		b.Skip("git not available")
	}
	const files, funcs = 40, 40
	dir := b.TempDir()
	up, proj := filepath.Join(dir, "up"), filepath.Join(dir, "proj")
	put := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", up, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	upstream := func(f int, step string) {
		var s strings.Builder
		for i := range funcs {
			fmt.Fprintf(&s, "function fn%d(a, b) {\n  // comment\n  var total = a %s b;\n  if (total > %d) { return 'big'; }\n  return total;\n}\n\n", i, step, i)
		}
		put(filepath.Join(up, fmt.Sprintf("f%d.js", f)), s.String())
	}
	for f := range files {
		upstream(f, "+")
		var l strings.Builder
		for i := range funcs {
			ref := fmt.Sprintf("f%d.js#fn%d", f, i)
			if i%3 == 0 {
				ref = fmt.Sprintf("f%d.js#L%d-L%d", f, i*7+1, i*7+6)
			}
			fmt.Fprintf(&l, "// @pace:begin b%d.%d %s\nint fn%d(int a, int b) => a + b;\n// @pace:end\n", f, i, ref, i)
		}
		put(filepath.Join(proj, fmt.Sprintf("lib/l%d.dart", f)), l.String())
	}
	run("init", "-q", "-b", "main")
	run("add", "-A")
	run("commit", "-qm", "v1")
	cfg := config.Default()
	cfg.Targets["up"] = config.Target{Path: up}
	cfg.DefaultTarget = "up"
	if err := cfg.Save(proj); err != nil {
		b.Fatal(err)
	}
	opts := engine.Options{Diffs: true, Commits: true, Coverage: true}
	open := func() (*engine.Engine, *model.Report) {
		e, err := engine.Open(proj)
		if err != nil {
			b.Fatal(err)
		}
		e.Log = io.Discard
		r, err := e.Analyze(opts)
		if err != nil {
			b.Fatal(err)
		}
		return e, r
	}
	e, _ := open()
	acceptAll(b, e)

	bench := func(name string, want model.Status, n int) {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, r := open(); r.Counts[want] != n {
					b.Fatalf("want %d %s links, got %v", n, want, r.Counts)
				}
			}
		})
	}
	bench("clean", model.OK, files*funcs)
	for f := 0; f < files; f += 4 {
		upstream(f, "-")
	}
	run("commit", "-qam", "v2")
	bench("drifted", model.Drifted, files/4*funcs)
}
