package provider

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

// fixtureDirectory stands for a supplier with its own address, budget and format.
type fixtureDirectory struct{}

func (fixtureDirectory) budget() time.Duration { return time.Minute }
func (fixtureDirectory) address(Definition, string) string {
	return "https://fixture.example/inventory"
}
func (fixtureDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < 50*time.Second {
		return ModelList{}, context.DeadlineExceeded
	}
	raw, _, err := q.fetch(ctx, q.url, q.keyHeader("x-fixture", ""))
	if err != nil {
		return ModelList{}, err
	}
	return q.onePage([]string{string(raw)}, false)
}

func TestSupplierAddsADirectoryWithoutChangingTheSharedListing(t *testing.T) {
	saved := definitions
	t.Cleanup(func() { definitions = saved })
	definitions = append(Presets(), Definition{ID: "fixture", directory: fixtureDirectory{}})
	list, err := ListModelsWithCredential(t.Context(), "fixture", "direct", "k", "https://fixture.example/v1", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://fixture.example/inventory" || r.Header.Get("x-fixture") != "k" || r.Header.Get("Authorization") != "" {
			t.Fatalf("the supplier's own address and header were not used: %s %v", r.URL, r.Header)
		}
		return catalogResponse(http.StatusOK, "fixture-model"), nil
	})
	if err != nil || len(list.Models) != 1 || list.Models[0] != "fixture-model" {
		t.Fatalf("%+v %v", list, err)
	}
}

// A supplier's rules belong in its own file.
func TestSharedListingDoesNotBranchOnASupplier(t *testing.T) {
	branch := regexp.MustCompile(`\bID\s*[!=]=|switch\s+\S*\.ID\b`)
	for _, file := range []string{"models.go", "directory.go", "credential_origin.go"} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := branch.Find(source); found != nil {
			t.Errorf("%s branches on a supplier ID (%s); declare the rule in the supplier's file", file, found)
		}
	}
}
