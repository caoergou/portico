package ext

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type cleanupProbe struct {
	id           string
	calls        *[]string
	provisionErr error
	validateErr  error
	cleanupErr   error
	panicValue   error
}

func (m *cleanupProbe) ID() string                      { return m.id }
func (m *cleanupProbe) Provision(context.Context) error { return m.provisionErr }
func (m *cleanupProbe) Validate() error                 { return m.validateErr }
func (m *cleanupProbe) Cleanup() error {
	*m.calls = append(*m.calls, m.id)
	m.id = "" // a module can release the state that provided its ID
	if m.panicValue != nil {
		panic(m.panicValue)
	}
	return m.cleanupErr
}

func checkCleanupPanic(t *testing.T) {
	t.Helper()
	if recover() != nil {
		t.Error("module cleanup panic escaped")
	}
}

func TestModuleCleanupOnLastRelease(t *testing.T) {
	defer checkCleanupPanic(t)
	var calls []string
	var reported error
	first, last := errors.New("first failed"), errors.New("last failed")
	private := errors.New("private panic marker")
	s, err := NewBuilder(
		&cleanupProbe{id: "first", calls: &calls, cleanupErr: first},
		nil,
		&cleanupProbe{id: "broken", calls: &calls, panicValue: private},
		&cleanupProbe{id: "last", calls: &calls, cleanupErr: last},
	).OnCleanup(func(err error) {
		calls = append(calls, "callback")
		reported = err
	}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := NewPipeline()
	if err := p.Swap(s); err != nil {
		t.Fatal(err)
	}
	_, release := p.Acquire()
	if err := p.Swap(nil); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if len(calls) != 0 {
		t.Fatalf("cleanup before release: %v", calls)
	}
	release()
	release()
	if got := strings.Join(calls, ","); got != "last,broken,first,callback" {
		t.Errorf("cleanup order: %s", got)
	}
	if !errors.Is(reported, first) || !errors.Is(reported, last) || errors.Is(reported, private) ||
		reported.Error() != "last failed\nmodule cleanup panicked\nfirst failed" {
		t.Error("callback did not receive the original errors and a fixed panic error in order")
	}
}

func TestModuleCleanupSkipsNil(t *testing.T) {
	defer checkCleanupPanic(t)
	var calls []string
	s, err := NewBuilder(&cleanupProbe{id: "one", calls: &calls}, nil).OnCleanup(func(err error) {
		calls = append(calls, "callback")
		if err != nil {
			t.Error("nil entry caused a cleanup error")
		}
	}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := NewPipeline()
	if err := p.Swap(s); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if got := strings.Join(calls, ","); got != "one,callback" {
		t.Errorf("cleanup order: %s", got)
	}
}

func TestModuleCleanupOnBuildFailure(t *testing.T) {
	for _, stage := range []string{"provision", "validate"} {
		t.Run(stage, func(t *testing.T) {
			defer checkCleanupPanic(t)
			var calls []string
			cause := errors.New("rejected")
			bad := &cleanupProbe{id: "bad", calls: &calls}
			want := "broken,first"
			if stage == "provision" {
				bad.provisionErr = cause
			} else {
				bad.validateErr = cause
				want = "bad,broken,first"
			}
			s, err := NewBuilder(
				&cleanupProbe{id: "first", calls: &calls, cleanupErr: errors.New("rollback error")},
				nil,
				&cleanupProbe{id: "broken", calls: &calls, panicValue: errors.New("private panic marker")},
				bad,
				&cleanupProbe{id: "unreached", calls: &calls},
			).OnCleanup(func(error) {
				t.Error("rollback notified a snapshot callback")
			}).Build(t.Context())
			if s != nil || !errors.Is(err, cause) || err.Error() != "ext: "+stage+" module \"bad\": rejected" {
				t.Error("rollback changed the original build failure")
			}
			if got := strings.Join(calls, ","); got != want {
				t.Errorf("cleanup order: %s, want %s", got, want)
			}
		})
	}
}

type nilPanicModule struct{ testModule }

func (*nilPanicModule) Cleanup() error { panic(nil) }

func TestModuleCleanupReportsNilPanic(t *testing.T) {
	for _, mode := range []string{"panicnil=0", "panicnil=1"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GODEBUG", mode)
			var reported error
			s, err := NewBuilder(&nilPanicModule{}).OnCleanup(func(err error) {
				reported = err
			}).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			p := NewPipeline()
			if err := p.Swap(s); err != nil {
				t.Fatal(err)
			}
			p.Close()
			if !errors.Is(reported, errModuleCleanupPanicked) {
				t.Fatalf("cleanup callback received %v, want the fixed panic error", reported)
			}
		})
	}
}
