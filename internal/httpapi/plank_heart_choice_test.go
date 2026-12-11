package httpapi

// The Dual Name Plank on Product Creation offers one choice - 0, 1 or 2
// hearts, or a charm - and a charm builds from the charm file, as an order
// with a charm does.

import (
	"context"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

func heartField() manualFieldDTO {
	return manualFieldDTO{Key: "step 3", Variable: "side_hearts", ValueType: "count"}
}

func TestDualNamePlankHeartsAreOneChoice(t *testing.T) {
	fields := []manualFieldDTO{{Key: "step 4 first name", Variable: "name1"}, heartField()}
	plankHeartChoice("DNPWL-BLU", fields)
	got := fields[1]
	if len(got.Options) != 4 || got.Options[3].Value != charmChoice || !got.Required || got.Default != "0" {
		t.Fatalf("heart field = %+v", got)
	}
	if fields[0].Options != nil {
		t.Fatalf("a name became a choice: %+v", fields[0])
	}

	other := []manualFieldDTO{heartField()}
	plankHeartChoice("SC-PLANK", other)
	if other[0].Options != nil {
		t.Fatalf("a non-plank SKU got the heart choice")
	}
}

func TestChosenOptionIsWhatAnOrderWouldCarry(t *testing.T) {
	f := []manualFieldDTO{heartField()}
	plankHeartChoice("DNP-RED", f)
	cases := map[string]production.LineProp{
		"":      {Name: "step 3", Value: "0"},
		"2":     {Name: "step 3", Value: "2"},
		"Charm": {Name: "Charm", Value: "Charm"},
	}
	for in, want := range cases {
		got, problem := chosenOption(f[0], in)
		if problem != "" || got != want {
			t.Fatalf("%q -> %+v %q, want %+v", in, got, problem, want)
		}
	}
	if _, problem := chosenOption(f[0], "3"); problem == "" {
		t.Fatalf("3 hearts accepted")
	}
}

func TestACharmBuildsFromTheCharmFile(t *testing.T) {
	sku := "DNP-GLD"
	job := gen.ProductionJob{JobNumber: manualOrderNumber, Sku: &sku}
	props := []production.LineProp{
		{Name: "step 4 first name", Value: "VIVAAN"},
		{Name: "step 5 second name", Value: "ISHA"},
		{Name: "Charm", Value: "Charm"},
	}
	plan, err := (&Server{}).planForLine(context.Background(), job, props)
	if err != nil || plan.Template != "dnp_charm_joinery" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}

	props[0].Value = "CHANDRAKANT"
	if _, err := (&Server{}).planForLine(context.Background(), job, props); err == nil {
		t.Fatalf("an 11-letter name was accepted on a charm plank")
	}
}
