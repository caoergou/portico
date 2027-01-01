package ext

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestSwapRejectsReusedSnapshots(t *testing.T) {
	p := NewPipeline()
	defer p.Close()

	reject := func(next *Snapshot) {
		t.Helper()
		before := p.cur.Load()
		refs := before.refs.Load()
		err := p.Swap(next)
		// Inspect ownership before Acquire. A current snapshot with zero
		// references would leave Acquire retrying forever.
		if p.cur.Load() != before || before.refs.Load() != refs || err == nil {
			t.Fatalf("reused snapshot: error %v, same current %v, references %d -> %d", err, p.cur.Load() == before, refs, before.refs.Load())
		}
		got, release := p.Acquire()
		defer release()
		if got != before {
			t.Fatal("lost active snapshot after rejected swap")
		}
	}

	reject(p.cur.Load())
	reject(&Snapshot{})
	m := &testModule{id: "owner"}
	s, err := NewBuilder(m).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Swap(s); err != nil {
		t.Fatal(err)
	}
	reject(s)
	held, release := p.Acquire()
	defer release()
	if err := p.Swap(nil); err != nil {
		t.Fatal(err)
	}
	if held != s || p.cur.Load() == nil || p.cur.Load() == s {
		t.Fatal("reset did not replace the active snapshot")
	}
	reject(held)
	if m.cleanup != 0 {
		t.Fatal("cleaned up an in-flight snapshot")
	}
	release()
	if m.cleanup != 1 {
		t.Fatalf("cleanup count = %d, want 1", m.cleanup)
	}
	reject(s)
	reject(p.cur.Load())
}

func TestConcurrentSwapTransfersOwnershipOnce(t *testing.T) {
	m := &testModule{id: "shared"}
	s, err := NewBuilder(m).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pipelines := []*Pipeline{NewPipeline(), NewPipeline()}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		p := pipelines[i%2]
		wg.Go(func() {
			if p.Swap(s) == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || s.refs.Load() != 1 || m.cleanup != 0 {
		t.Fatalf("swaps %d, references %d, cleanups %d, want 1, 1, 0", wins.Load(), s.refs.Load(), m.cleanup)
	}
	var owners int
	for _, p := range pipelines {
		got, release := p.Acquire()
		if got == s {
			owners++
		}
		release()
		p.Close()
	}
	if owners != 1 || m.cleanup != 1 {
		t.Fatalf("owners %d, cleanups %d, want one each", owners, m.cleanup)
	}
}
