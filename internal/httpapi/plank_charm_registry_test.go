package httpapi

import (
	"testing"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// A charm keeps the plank family on the built-in charm file even when the
// registry describes the SKU; everything else is the registry's to decide.
func TestPlankWithCharmStaysOnTheBuiltInPath(t *testing.T) {
	charm := []production.LineProp{{Name: "STEP 4-First Name-", Value: "A"}, {Name: "Charm", Value: "Heart Huggers"}}
	noCharm := []production.LineProp{{Name: "STEP 4-First Name-", Value: "A"}, {Name: "Charm", Value: "No Charm"}}
	for _, c := range []struct {
		name  string
		sku   string
		props []production.LineProp
		want  bool
	}{
		{"plank with a charm", "DNP-BLU", charm, true},
		{"with-light plank with a charm", "DNPWL-GLD", charm, true},
		{"premium plank with a charm", "PDNP-RED", charm, true},
		{"photo frame with a charm", "DNPF-GLD", charm, true},
		{"plank, no charm", "DNP-BLU", noCharm, false},
		{"plank, charm field absent", "DNP-BLU", charm[:1], false},
		{"not a plank", "MNKC-2", charm, false},
	} {
		sku := c.sku
		job := gen.ProductionJob{Sku: &sku}
		if got := plankWithCharm(job, c.props); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
