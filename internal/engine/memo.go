package engine

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/ryangarber/pacemake/internal/diff"
	"github.com/ryangarber/pacemake/internal/lang"
	"github.com/ryangarber/pacemake/internal/source"
	"github.com/ryangarber/pacemake/internal/state"
)

// memo shares per-file work between the links of one Analyze call: projects
// have many links into few files. It is safe for concurrent use. Returned
// values are shared, so callers must not modify them.
type memo struct {
	upstream  onceMap[fileKey, *upstreamFile]
	baselines onceMap[fileKey, baselineFile]
	edits     onceMap[editKey, []diff.Edit]
	commits   onceMap[fileKey, commitLog]
	local     onceMap[string, localFile]
}

// fileKey identifies a file in a target; rev is empty for current content.
type fileKey struct{ target, rev, path string }

// editKey identifies the diff from a baseline file to a current path.
type editKey struct {
	old fileKey
	cur string
}

// upstreamFile is the current content of a target file.
type upstreamFile struct {
	lines   []string
	hash    string
	symbols func() []lang.Symbol // nil when the language has no symbol module
}

// baselineFile is a target file as it was at a baseline's revision.
type baselineFile struct {
	lines []string
	hash  string
	err   error
}

type commitLog struct {
	commits []source.Commit
	err     error
}

type localFile struct {
	lines []string
	err   error
}

// upstreamFile returns the derived data of a file whose content is cur.
func (m *memo) upstreamFile(target, path string, cur []byte) *upstreamFile {
	return m.upstream.get(fileKey{target: target, path: path}, func() *upstreamFile {
		f := &upstreamFile{lines: diff.SplitLines(string(cur)), hash: state.Hash(cur)}
		if sp, ok := lang.ForPath(path).(lang.SymbolProvider); ok {
			f.symbols = sync.OnceValue(func() []lang.Symbol { return sp.Symbols(cur) })
		}
		return f
	})
}

func (m *memo) baselineFile(src source.Source, k fileKey) baselineFile {
	return m.baselines.get(k, func() baselineFile {
		b, err := src.ReadFileAt(k.rev, k.path)
		if err != nil {
			return baselineFile{err: err}
		}
		return baselineFile{lines: diff.SplitLines(string(b)), hash: state.Hash(b)}
	})
}

func (m *memo) diffLines(k editKey, old, cur []string) []diff.Edit {
	return m.edits.get(k, func() []diff.Edit { return diff.Lines(old, cur) })
}

func (m *memo) commitLog(src source.Source, rev, path string, limit int) ([]source.Commit, error) {
	l := m.commits.get(fileKey{src.Name(), rev, path}, func() commitLog {
		cs, err := src.Commits(rev, path, limit)
		return commitLog{cs, err}
	})
	return l.commits, l.err
}

// localLines returns the lines of a file in the local project.
func (m *memo) localLines(root, file string) ([]string, error) {
	f := m.local.get(file, func() localFile {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			return localFile{err: err}
		}
		return localFile{lines: diff.SplitLines(string(b))}
	})
	return f.lines, f.err
}

// onceMap computes the value of each key once, even when several goroutines
// ask for it at the same time. The zero value is ready to use.
type onceMap[K comparable, V any] struct{ m sync.Map }

func (o *onceMap[K, V]) get(k K, compute func() V) V {
	f, ok := o.m.Load(k)
	if !ok {
		f, _ = o.m.LoadOrStore(k, sync.OnceValue(compute))
	}
	return f.(func() V)()
}

// parallel calls f(0) … f(n-1) from up to GOMAXPROCS goroutines and waits
// for all of them.
func parallel(n int, f func(i int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				f(i)
			}
		})
	}
	wg.Wait()
}
